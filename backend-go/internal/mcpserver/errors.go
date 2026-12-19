package mcpserver

import (
	"fmt"
	"strings"
)

// ToolError mirrors fastmcp.exceptions.ToolError with the reference's
// structured prefix: every refusal the tools raise is "CODE: user-facing
// text" where CODE is the stable, greppable identifier the audit row
// records (ADR-0001 D1's structured-error contract). The Codes below carry
// the reference's exact prefixes verbatim.
type ToolError struct {
	// Code is the leading UPPER_SNAKE identifier, "" when the message is
	// another layer's prefixed error carried verbatim (the ledger's
	// "PERIOD_LOCKED: ..." refusals pass through unchanged — the reference
	// raises ToolError(str(e)) there too).
	Code    string
	Message string
}

func (e *ToolError) Error() string {
	if e.Code == "" {
		return e.Message
	}
	return e.Code + ": " + e.Message
}

// toolerrf builds a coded refusal whose Error() opens with the code (the
// reference's f-string form): Code carries the identifier, Message the
// user-facing text — Error() joins them once.
func toolerrf(code, format string, args ...any) *ToolError {
	return &ToolError{Code: code, Message: fmt.Sprintf(format, args...)}
}

// refusal kinds the tools raise, in the reference's own prefixes.
const (
	CodeUnauthenticated           = "UNAUTHENTICATED"
	CodePositionMismatch          = "POSITION_MISMATCH"
	CodeVoucherNotFound           = "VOUCHER_NOT_FOUND"
	CodeAccountOutOfScope         = "ACCOUNT_OUT_OF_SCOPE"
	CodeSODRoleViolation          = "SOD_ROLE_VIOLATION"
	CodeBasisRequired             = "BASIS_REQUIRED"
	CodeUncertaintyUndeclared     = "UNCERTAINTY_UNDECLARED"
	CodeCOAMissingAccount         = "COA_MISSING_ACCOUNT"
	CodeBadAttachment             = "BAD_ATTACHMENT"
	CodeMissingDocument           = "MISSING_DOCUMENT"
	CodeEmptyDocument             = "EMPTY_DOCUMENT"
	CodeDocumentHashRequired      = "DOCUMENT_HASH_REQUIRED"
	CodeDocumentHashMismatch      = "DOCUMENT_HASH_MISMATCH"
	CodeExtractionRequired        = "EXTRACTION_REQUIRED"
	CodeVoucherImmutable          = "VOUCHER_IMMUTABLE"
	CodeEmptyFile                 = "EMPTY_FILE"
	CodeInvalidState              = "INVALID_STATE"
	CodeNotYourVoucher            = "NOT_YOUR_VOUCHER"
	CodeEvidenceRequiredViolation = "EVIDENCE_REQUIRED_VIOLATION"
	CodeReasonRequired            = "REASON_REQUIRED"
	CodeCannotVoid                = "CANNOT_VOID"
	CodeCannotReverse             = "CANNOT_REVERSE"
	CodeReversalInvalid           = "REVERSAL_INVALID"
	CodeNoteRequired              = "NOTE_REQUIRED"
	CodeExceptionNotFound         = "EXCEPTION_NOT_FOUND"
	CodeEntityNotFound            = "ENTITY_NOT_FOUND"
)

// ledgerMessage strips the Go ledger sentinel prefix ("period_locked: ")
// from a ledger refusal, leaving the reference's user-facing text (the
// prefix the reference's LedgerError itself carried) — tools raise
// ToolError(str(e)) on exactly that string.
func ledgerMessage(err error) string {
	text := err.Error()
	if i := strings.Index(text, ": "); i >= 0 {
		head := text[:i]
		if head != "" && strings.ToLower(head) == head && !strings.Contains(head, " ") {
			return text[i+2:]
		}
	}
	return text
}
