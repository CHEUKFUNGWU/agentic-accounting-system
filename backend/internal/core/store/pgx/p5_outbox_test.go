package pgx

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store/storetest"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/migrations"
)

// suiteP5SchemaSeq disambiguates same-nanosecond schema names across the
// fail-closed test's runs.
var suiteP5SchemaSeq uint64

// TestP5OutboxFailsClosedOnPre0009Database is the SQLite adapter's
// TestP5OutboxFailsClosedOnPre0009Database on PostgreSQL: a dedicated temp
// schema whose last migration was 0008 — it predates the outbox tables —
// and that was never migrated on, running the shared fail-closed assertions
// (storetest.AssertOutboxFailsClosed). Gated on AAS_TEST_PG_DSN like the
// rest of the PostgreSQL half of the matrix.
func TestP5OutboxFailsClosedOnPre0009Database(t *testing.T) {
	dsn := os.Getenv("AAS_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("AAS_TEST_PG_DSN not set; PostgreSQL half of the dual-DB matrix skipped")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	bootstrap, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open bootstrap pool: %v", err)
	}
	t.Cleanup(func() {
		if err := bootstrap.Close(); err != nil {
			t.Errorf("close bootstrap pool: %v", err)
		}
	})
	schema := fmt.Sprintf("store_p5_pre0009_%d_%d", time.Now().UnixNano(), atomic.AddUint64(&suiteP5SchemaSeq, 1))
	if _, err := bootstrap.ExecContext(ctx, fmt.Sprintf("CREATE SCHEMA %s", schema)); err != nil {
		t.Fatalf("CREATE SCHEMA: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		if _, err := bootstrap.ExecContext(cleanupCtx, fmt.Sprintf("DROP SCHEMA IF EXISTS %s CASCADE", schema)); err != nil {
			t.Errorf("DROP SCHEMA %s: %v", schema, err)
		}
	})
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("pgx.ParseConfig: %v", err)
	}
	cfg.RuntimeParams["search_path"] = schema
	st, err := New(stdlib.RegisterConnConfig(cfg), Options{EvidenceDir: t.TempDir() + "/attachments"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	pgFS, err := migrations.PostgresFS()
	if err != nil {
		t.Fatalf("PostgresFS: %v", err)
	}
	provider, err := goose.NewProvider(goose.DialectPostgres, st.db, pgFS)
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
