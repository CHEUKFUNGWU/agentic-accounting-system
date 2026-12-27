package pgx

import (
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// REQ-0035 review P3-7: only command_receipts' own undefined_table error
// reads as the missing receipts table.
func TestReviewP37ReceiptsMissingIsExact(t *testing.T) {
	missing := &pgconn.PgError{Code: "42P01", Message: `relation "command_receipts" does not exist`}
	if !receiptsMissing(fmt.Errorf("wrapped: %w", missing)) {
		t.Fatal("the receipts table's own error was not recognised")
	}
	for _, err := range []error{
		&pgconn.PgError{Code: "42P01", Message: `relation "outbox_events" does not exist`},
		&pgconn.PgError{Code: "42703", Message: `column "command_receipts.x" does not exist`},
		errors.New("role does not exist"),
	} {
		if receiptsMissing(err) {
			t.Errorf("%v read as the missing receipts table", err)
		}
	}
}
