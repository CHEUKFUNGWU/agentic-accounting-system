package workflow

import (
	"errors"
	"testing"
)

// REQ-0035 review P1-4: a bank movement settles a document only when it names
// that document's party; a same-amount document it does not single out is left
// to a person, and money in reaches an open invoice instead of new revenue.
func TestReviewP14BankExceptionNeedsTheCounterparty(t *testing.T) {
	amt := mustMoneyT(t, "4200.0000")
	x := BillRecord{ID: "BILL-X", Vendor: "Acme Hosting Ltd", Reference: "AH-77", Amount: amt, Status: BillApproved}
	y := BillRecord{ID: "BILL-Y", Vendor: "Delaware Secretary of State", Reference: "DE-Q4", Amount: amt, Status: BillApproved}
	out := BankItem{ID: "BF-906", Counterparty: "DELAWARE SECRETARY OF STATE", BankReference: "ACH-1102940",
		Amount: amt.Neg(), Status: "Unmatched"}

	res, err := ClassifyBankException(out, nil, []BillRecord{x, y}, nil)
	if err != nil || res.Kind != ResolvePayable || res.DocumentID != "BILL-Y" {
		t.Fatalf("named vendor = %+v, %v; want settle BILL-Y", res, err)
	}
	_, err = ClassifyBankException(out, nil, []BillRecord{x}, nil)
	if !errors.Is(err, ErrCounterpartyUnmatched) {
		t.Fatalf("other vendor's bill: err = %v, want counterparty_unmatched (no settlement, no exception posting)", err)
	}
	twin := y
	twin.ID = "BILL-Y2"
	_, err = ClassifyBankException(out, nil, []BillRecord{y, twin}, nil)
	if !errors.Is(err, ErrCounterpartyUnmatched) {
		t.Fatalf("two named bills: err = %v, want counterparty_unmatched", err)
	}
	byRef := BankItem{ID: "BF-907", Counterparty: "ACH DEBIT", Description: "PAYMENT AH-77", Amount: amt.Neg(), Status: "Unmatched"}
	res, err = ClassifyBankException(byRef, nil, []BillRecord{x, y}, nil)
	if err != nil || res.DocumentID != "BILL-X" {
		t.Fatalf("reference in description = %+v, %v; want settle BILL-X", res, err)
	}

	in := BankItem{ID: "BF-910", Counterparty: "POINT72 ASSET MGMT", Amount: mustMoneyT(t, "70000.0000"), Status: "Unmatched"}
	inv := Receivable{ID: "INV-9018", Customer: "Point72 Asset Management", Amount: mustMoneyT(t, "70000.0000"), Status: "Open"}
	res, err = ClassifyBankException(in, nil, nil, []Receivable{inv})
	if err != nil || res.Kind != ResolveReceivable || res.DocumentID != "INV-9018" {
		t.Fatalf("collection = %+v, %v; want collect INV-9018", res, err)
	}
}

// The counterparty match works on whole words: a short vendor name inside a
// longer word, or a reference that is the prefix of another, is no match.
func TestReviewP14CounterpartyMatchesWholeWords(t *testing.T) {
	for _, tc := range []struct {
		item             BankItem
		party, reference string
		want             bool
	}{
		{BankItem{Counterparty: "PALACE CATERING"}, "Ace Pty Ltd", "", false},
		{BankItem{Counterparty: "ACE PTY LTD SYDNEY"}, "Ace Pty Ltd", "", true},
		{BankItem{Counterparty: "Payment", Description: "INV-12"}, "Other", "INV-1", false},
		{BankItem{Counterparty: "Payment", Description: "paid INV-1 thanks"}, "Other", "INV-1", true},
		{BankItem{Counterparty: "Payment", BankReference: "INV1"}, "Other", "INV-1", true},
		{BankItem{Counterparty: "Northwind Traders"}, "Northwind Pty Ltd", "", true},
	} {
		if got := CounterpartyMatches(tc.item, tc.party, tc.reference); got != tc.want {
			t.Errorf("CounterpartyMatches(%+v, %q, %q) = %v, want %v", tc.item, tc.party, tc.reference, got, tc.want)
		}
	}
}
