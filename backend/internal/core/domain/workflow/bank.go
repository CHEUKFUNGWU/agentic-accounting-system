package workflow

import (
	"strings"
	"unicode"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/money"
)

// This file ports the bank workflow of backend/app/core/monolith.py —
// reconcile (lines 132–143) and bank.exception (lines 221–234) — over value
// types, with the BL-09 fix.
//
// Store boundary (P2): the reference's reconcile mutates the workspace's
// bank and ledger-cash collections and writes the audit hash chain; the
// bank.batch loop applies it over the suggested matches. Those walks are the
// P2 store adapter's, over the decisions this file returns.

// BankItem is one bank statement movement (the reference's bankItems row).
// Amount is signed: money in is positive, money out is negative.
type BankItem struct {
	ID                string      `json:"id"`
	Date              string      `json:"date"`
	Counterparty      string      `json:"counterparty"`
	BankReference     string      `json:"bank_reference"`
	Description       string      `json:"description"`
	Amount            money.Money `json:"amount"`
	Status            string      `json:"status"` // "Unmatched" | "Matched"
	MatchedLedgerID   string      `json:"matched_ledger_id,omitempty"`
	SuggestedLedgerID string      `json:"suggested_ledger_id,omitempty"`
}

// LedgerCashItem is one book cash movement (the reference's ledgerCashItems
// row), derived from journal entries touching the cash account.
type LedgerCashItem struct {
	ID         string      `json:"id"`
	Date       string      `json:"date"`
	EntryID    string      `json:"entry_id"`
	Memo       string      `json:"memo"`
	Amount     money.Money `json:"amount"` // signed, same convention as BankItem
	Reconciled bool        `json:"reconciled"`
}

// MatchResult is reconcile's outcome: the updated bank and ledger items.
type MatchResult struct {
	Bank   BankItem
	Ledger LedgerCashItem
}

// MatchBankItem ports reconcile's pure rules: a bank or ledger item can be
// matched once (ALREADY_RECONCILED), and the amounts must match including
// direction (MATCH_AMOUNT_MISMATCH). On success the bank item is Matched with
// full confidence and the ledger item reconciled.
func MatchBankItem(bank BankItem, ledger LedgerCashItem) (MatchResult, error) {
	if bank.Status == "Matched" || ledger.Reconciled {
		return MatchResult{}, fail(ErrAlreadyReconciled,
			"ALREADY_RECONCILED: A bank or ledger item can only be matched once.")
	}
	if !bank.Amount.Equal(ledger.Amount) {
		return MatchResult{}, fail(ErrMatchAmountMismatch,
			"MATCH_AMOUNT_MISMATCH: Bank and ledger amounts must match, including direction.")
	}
	bank.Status = "Matched"
	bank.MatchedLedgerID = ledger.ID
	ledger.Reconciled = true
	return MatchResult{Bank: bank, Ledger: ledger}, nil
}

// CloseCheckReconciliation ports reconcile's close-gate tail: the bank
// reconciliation checklist item (CLS-03) completes only when every bank item
// is matched and every book cash movement reconciled.
func CloseCheckReconciliation(bankItems []BankItem, ledgerItems []LedgerCashItem) bool {
	for _, b := range bankItems {
		if b.Status != "Matched" {
			return false
		}
	}
	for _, l := range ledgerItems {
		if !l.Reconciled {
			return false
		}
	}
	return true
}

// ExceptionKind classifies a genuine bank exception (BL-09): a movement with
// no existing candidate is either an unrecorded expense (money out) or an
// unrecorded income (money in).
type ExceptionKind string

const (
	ExceptionExpense ExceptionKind = "expense"
	ExceptionIncome  ExceptionKind = "income"
)

// ResolutionKind is ClassifyBankException's decision kind.
type ResolutionKind string

const (
	// ResolveMatchLedger: an existing book cash movement matches the bank
	// item — reconcile it, post nothing (the BL-09 fix).
	ResolveMatchLedger ResolutionKind = "match_ledger"
	// ResolvePayable: the movement is the payment of an approved, unsettled
	// bill — route to the payment recording command, post no exception.
	ResolvePayable ResolutionKind = "settle_payable"
	// ResolveReceivable: the movement is the collection of an open invoice —
	// route to the receivables action, post no exception.
	ResolveReceivable ResolutionKind = "collect_receivable"
	// ResolvePostException: no candidate exists — the movement is a genuine
	// exception and posts its explicitly classified entry.
	ResolvePostException ResolutionKind = "post_exception"
)

// BankResolution is ClassifyBankException's outcome.
type BankResolution struct {
	Kind            ResolutionKind `json:"kind"`
	MatchedLedgerID string         `json:"matched_ledger_id,omitempty"`
	DocumentID      string         `json:"document_id,omitempty"`
	// ExceptionKind and Lines are set only for ResolvePostException.
	ExceptionKind ExceptionKind `json:"exception_kind,omitempty"`
	Lines         []EntryLine   `json:"lines,omitempty"`
}

// ClassifyBankException ports bank.exception with the BL-09 fix. The
// reference jumped straight to posting — paying a 4,200 bill and then
// applying the exception produced a second 4,200 cash credit (8,400 total),
// because the exception created another expense instead of matching. The
// fixed rule separates matching from posting:
//
//  1. refuse an already-recorded item and a zero movement (the reference's
//     own guards);
//  2. resolve EXISTING candidates first: an unreconciled book cash movement
//     of the same signed amount is a match (reconcile it, post nothing); a
//     negative movement matching an approved unsettled bill routes to the
//     payment command; a positive movement matching an open invoice routes
//     to the receivables action;
//  3. only with no candidate at all does the movement post as an explicitly
//     classified exception: money out is the expense pair (6800/1010), money
//     in the income pair (1010/4020) — the reference's own classification,
//     which parity keeps for the genuine-exception path.
//
// The candidate lists arrive as arguments (the store supplies them ordered).
func ClassifyBankException(item BankItem, ledgerItems []LedgerCashItem, bills []BillRecord, receivables []Receivable) (BankResolution, error) {
	if item.Status == "Matched" {
		return BankResolution{}, fail(ErrAlreadyReconciled,
			"ALREADY_RECONCILED: This bank item has been recorded.")
	}
	var zero money.Money
	if item.Amount.Cmp(zero) == 0 {
		return BankResolution{}, fail(ErrInvalidAmount,
			"INVALID_AMOUNT: Zero bank movements cannot be posted.")
	}
	// 2a. An existing unreconciled book cash movement of the same signed
	// amount: match it, post nothing.
	for _, l := range ledgerItems {
		if !l.Reconciled && l.Amount.Equal(item.Amount) {
			return BankResolution{Kind: ResolveMatchLedger, MatchedLedgerID: l.ID}, nil
		}
	}
	// 2b/2c. A document settles automatically only when the movement names
	// its party and exactly one such document has the amount (review P1-4):
	// paying vendor X must not clear vendor Y's bill of the same amount. A
	// same-amount document that the movement does not single out is left to
	// a person instead of being posted as an exception.
	if item.Amount.Cmp(zero) < 0 {
		out := item.Amount.Neg()
		var candidates, named []string
		for _, b := range bills {
			if b.Status == BillApproved && b.Amount.Equal(out) {
				candidates = append(candidates, b.ID)
				if CounterpartyMatches(item, b.Vendor, b.Reference) {
					named = append(named, b.ID)
				}
			}
		}
		if len(named) == 1 {
			return BankResolution{Kind: ResolvePayable, DocumentID: named[0]}, nil
		}
		if len(candidates) > 0 {
			return BankResolution{}, unmatchedCounterparty(item.ID, candidates)
		}
	} else {
		var candidates, named []string
		for _, r := range receivables {
			if r.Status != "Paid" && r.Outstanding().Equal(item.Amount) {
				candidates = append(candidates, r.ID)
				if CounterpartyMatches(item, r.Customer, r.ID) {
					named = append(named, r.ID)
				}
			}
		}
		if len(named) == 1 {
			return BankResolution{Kind: ResolveReceivable, DocumentID: named[0]}, nil
		}
		if len(candidates) > 0 {
			return BankResolution{}, unmatchedCounterparty(item.ID, candidates)
		}
	}
	// 3. Genuine exception: the explicit classification.
	kind := ExceptionIncome
	lines := Pair("1010", "4020", item.Amount)
	if item.Amount.Cmp(zero) < 0 {
		kind = ExceptionExpense
		lines = Pair("6800", "1010", item.Amount.Neg())
	}
	return BankResolution{Kind: ResolvePostException, ExceptionKind: kind, Lines: lines}, nil
}

func unmatchedCounterparty(itemID string, candidates []string) error {
	return fail(ErrCounterpartyUnmatched, "COUNTERPARTY_UNMATCHED: Bank item "+itemID+
		" matches "+strings.Join(candidates, ", ")+" by amount only; settle the right document by hand.")
}

// partySuffixes are legal-form words that do not identify a party.
var partySuffixes = map[string]bool{
	"INC": true, "LLC": true, "LTD": true, "LP": true, "LLP": true, "CORP": true, "CORPORATION": true,
	"CO": true, "PTY": true, "LIMITED": true, "PLC": true, "GMBH": true,
}

func partyWords(s string) []string {
	var words []string
	var cur strings.Builder
	flush := func() {
		if w := cur.String(); w != "" && !partySuffixes[w] {
			words = append(words, w)
		}
		cur.Reset()
	}
	for _, r := range strings.ToUpper(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			cur.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return words
}

func normalizeParty(s string) string { return strings.Join(partyWords(s), "") }

// CounterpartyMatches reports whether a bank movement names a document's
// party: one name's words appear as whole words, in order, in the other, or
// both start with the same distinctive word, or the movement's bank
// reference or description carries the document reference as whole words.
// Matching whole words keeps "ACE" from matching "PALACE" and "INV-1" from
// matching "INV-12".
func CounterpartyMatches(item BankItem, party, reference string) bool {
	bankWords, docWords := partyWords(item.Counterparty), partyWords(party)
	if len(strings.Join(bankWords, "")) >= 3 && len(strings.Join(docWords, "")) >= 3 &&
		(containsWords(bankWords, docWords) || containsWords(docWords, bankWords)) {
		return true
	}
	if len(bankWords) > 0 && len(docWords) > 0 && len(bankWords[0]) >= 4 && bankWords[0] == docWords[0] {
		return true
	}
	refWords := partyWords(reference)
	if len(strings.Join(refWords, "")) < 4 {
		return false
	}
	textWords := partyWords(item.BankReference + " " + item.Description)
	if containsWords(textWords, refWords) {
		return true
	}
	joined := strings.Join(refWords, "")
	for _, w := range textWords {
		if w == joined {
			return true
		}
	}
	return false
}

// containsWords reports whether needle appears in hay as a run of whole
// words.
func containsWords(hay, needle []string) bool {
	if len(needle) == 0 || len(needle) > len(hay) {
		return false
	}
	for i := 0; i+len(needle) <= len(hay); i++ {
		match := true
		for j, w := range needle {
			if hay[i+j] != w {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}
