package sqlite

import (
	"errors"
	"testing"
)

// REQ-0035 review P3-7: only the receipts table's own error matches.
func TestReviewP37ReceiptsMissingIsExact(t *testing.T) {
	if !receiptsMissing(errors.New("SQL logic error: no such table: command_receipts (1)")) {
		t.Fatal("the receipts table's own error was not recognised")
	}
	if receiptsMissing(errors.New("SQL logic error: no such table: outbox_events (1)")) {
		t.Fatal("another missing table read as the receipts table")
	}
}
