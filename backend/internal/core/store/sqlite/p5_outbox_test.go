package sqlite

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/pressly/goose/v3"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store/storetest"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/migrations"
)

// TestP5OutboxFailsClosedOnPre0009Database opens a ledger whose last
// migration was 0008 — it predates the outbox tables — and that was never
// migrated on, then runs the shared fail-closed assertions
// (storetest.AssertOutboxFailsClosed): an event is never dropped silently,
// a command that would enlist one is refused and writes nothing, and the
// store's own Migrate brings 0009 up.
func TestP5OutboxFailsClosedOnPre0009Database(t *testing.T) {
	ctx := context.Background()
	st, err := New(filepath.Join(t.TempDir(), "pre0009.db"), Options{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	sqlFS, err := migrations.SQLiteFS()
	if err != nil {
		t.Fatalf("SQLiteFS: %v", err)
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, st.db, sqlFS)
	if err != nil {
		t.Fatalf("goose provider: %v", err)
	}
	if _, err := provider.UpTo(ctx, 8); err != nil {
		t.Fatalf("UpTo(8): %v", err)
	}
	storetest.AssertOutboxFailsClosed(t, st, func() error {
		if err := st.SeedEntity(ctx, "E1"); err != nil {
			return err
		}
		// Posting needs a stored period (REQ-0035 review P2-4).
		_, err := st.EnsurePeriod(ctx, "E1", "2026-10", storetest.SuiteAt)
		return err
	})
}
