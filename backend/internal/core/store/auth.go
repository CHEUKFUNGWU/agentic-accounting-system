package store

import (
	"crypto/sha256"
	"encoding/hex"
)

// This file carries the P4 additions to the seam's value types: the human
// exception queue (exceptions_log), the legacy trial-balance rows the
// frozen MCP surface serves, and the read-only auth rows (principals,
// api_credentials) the credential wall resolves. Wire forms mirror the
// reference's dict shapes (repository.get_exceptions, vouchers
// chart_of_accounts, auth.resolve_api_key); money and policy thresholds
// cross as exact decimal strings, never float64.

// TokenDigest is the token hash form of core/auth.py digest(): the sha256
// hex of the UTF-8 value. The adapters resolve credentials with it; the
// mcproles policy reuses the same form for its own comparisons.
func TokenDigest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// ---------------------------------------------------------------------------
// Exceptions (exceptions_log) — the human queue
// ---------------------------------------------------------------------------

// Exception mirrors one exceptions_log row as get_exceptions returns it.
// Timestamps are ISO strings; the nullable columns are pointers.
type Exception struct {
	ExceptionID            string  `json:"exception_id"`
	EntityCode             string  `json:"entity_code"`
	JournalID              *string `json:"journal_id"`
	Subject                string  `json:"subject"`
	Detail                 string  `json:"detail"`
	RaisedByPrincipalKey   string  `json:"raised_by_principal_key"`
	RaisedByPosition       string  `json:"raised_by_position"`
	Status                 string  `json:"status"`
	ResolvedByPrincipalKey *string `json:"resolved_by_principal_key"`
	ResolutionNote         *string `json:"resolution_note"`
	CreatedAt              string  `json:"created_at"`
	ResolvedAt             *string `json:"resolved_at"`
}

// RaiseExceptionCommand is _raise_exception's store half. Record carries
// the tool-built fields (ID, entity, subject, detail, raiser, OPEN status);
// At is the row's created_at (the store has no clock — the reference's
// save_exception defaults datetime.now when the record omits it).
type RaiseExceptionCommand struct {
	Record Exception
	At     string
	// Audit is the tool call's audit row, written in the same transaction.
	Audit *AuditRecord
	// Receipt, when set, makes the raise idempotent (REQ-0035 review
	// P2-19): a present receipt writes no exception and the call returns a
	// *ReplayedCommand carrying the first outcome. The audit row is still
	// written.
	Receipt *SaveReceipt
}

// ReplayedCommand is the answer of a command whose receipt already existed:
// nothing was written and Outcome is the first execution's stored outcome.
type ReplayedCommand struct {
	Outcome []byte
}

func (e *ReplayedCommand) Error() string { return "store: command replayed from its receipt" }

// ExceptionsQuery filters get_exceptions. Empty strings mean "no filter".
type ExceptionsQuery struct {
	EntityCode string
	Status     string
}

// ResolveExceptionCommand is repo.resolve_exception: a note is required
// upstream (the tool refuses NOTE_REQUIRED first), the resolver is the
// authenticated principal key, and the timestamp is the command's clock.
type ResolveExceptionCommand struct {
	ExceptionID            string
	ResolvedByPrincipalKey string
	Note                   string
	At                     string
	// Audit is the tool call's audit row, written in the same transaction.
	Audit *AuditRecord
}

// ExceptionProposal is an agent's proposed resolution of an OPEN exception
// (REQ-0035 review P2-22, SRC-0033): only a person closes an exception, so
// an agent's resolve records its note here for a person to confirm.
type ExceptionProposal struct {
	ExceptionID            string `json:"exception_id"`
	ProposedByPrincipalKey string `json:"proposed_by_principal_key"`
	ProposedByPosition     string `json:"proposed_by_position"`
	Note                   string `json:"note"`
	ProposedAt             string `json:"proposed_at"`
}

// ProposeExceptionResolutionCommand records one proposal. found is false
// when the exception does not exist or is no longer OPEN.
type ProposeExceptionResolutionCommand struct {
	Proposal ExceptionProposal
	At       string
	// Audit is the tool call's audit row, written in the same transaction.
	Audit *AuditRecord
}

// ---------------------------------------------------------------------------
// Trial balance rows (trial_balance_accounts) — the legacy read the frozen
// MCP surface serves
// ---------------------------------------------------------------------------

// TrialBalanceRow mirrors one trial_balance_accounts row as
// repo.get_trial_balance_accounts returns it (the statement engine's
// TrialBalanceAccountRow fields). Money crosses as the stored strings.
type TrialBalanceRow struct {
	AccountCode      string `json:"account_code"`
	AccountName      string `json:"account_name"`
	AccountType      string `json:"account_type"`
	FSCategory       string `json:"fs_category"`
	StatementRef     string `json:"statement_ref"`
	CashFlowActivity string `json:"cash_flow_activity"`
	OpeningBalance   string `json:"opening_balance"`
	PeriodOpDebit    string `json:"period_op_debit"`
	PeriodOpCredit   string `json:"period_op_credit"`
	AdjustmentDebit  string `json:"adjustment_debit"`
	AdjustmentCredit string `json:"adjustment_credit"`
}

// ---------------------------------------------------------------------------
// Auth surface (principals, api_credentials) — read-only rows for the wall
// ---------------------------------------------------------------------------

// Principal mirrors one principals row as auth.resolve_api_key reads it.
// The policy thresholds are exact decimal strings (migration 0008's
// DEVIATION); created_at is the row's unix-second stamp. IsHuman and
// Status are carried raw — refusing human principals and inactive rows is
// the mcproles policy's decision, never a WHERE clause.
type Principal struct {
	PrincipalID              string `json:"principal_id"`
	PrincipalKey             string `json:"principal_key"`
	DisplayName              string `json:"display_name"`
	PositionID               string `json:"position_id"`
	IsHuman                  bool   `json:"is_human"`
	Status                   string `json:"status"`
	MaxAutoApproveFuncAmount string `json:"max_auto_approve_func_amount"`
	MinConfidenceThreshold   string `json:"min_confidence_threshold"`
	CreatedAt                int64  `json:"created_at"`
}

// ApiCredential mirrors one api_credentials row. RevokedAt/ExpiresAt/LastUsedAt
// are unix-second stamps, nil when null; the policy reads them — the lookup
// itself never filters (fail-closed belongs to policy code, where it can be
// tested and never silently weakened by an index choice).
type ApiCredential struct {
	CredentialID string `json:"credential_id"`
	PrincipalID  string `json:"principal_id"`
	TokenPrefix  string `json:"token_prefix"`
	TokenHash    string `json:"token_hash"`
	IssuedAt     int64  `json:"issued_at"`
	ExpiresAt    int64  `json:"expires_at"`
	LastUsedAt   *int64 `json:"last_used_at"`
	RevokedAt    *int64 `json:"revoked_at"`
}
