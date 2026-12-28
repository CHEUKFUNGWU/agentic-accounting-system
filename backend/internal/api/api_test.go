package api

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/api/apitest"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/app"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
	pgxstore "github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store/pgx"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store/sqlite"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/orchestrator"
)

// openGoldenStore opens the SQLite store the REST golden fixtures were
// recorded against (the frozen Python reference runs SQLite). The
// PostgreSQL adapter is exercised by TestPostgresAPIFlow below and by the
// shared store suite.
func openGoldenStore(t testing.TB, dataDir, evidenceRoot string) (store.Store, string) {
	t.Helper()
	dbPath := filepath.Join(dataDir, "ledger.db")
	st, err := sqlite.New(dbPath, sqlite.Options{EvidenceDir: evidenceRoot})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	return st, dbPath
}

// openPGStore opens one case-scoped PostgreSQL schema (derived from the
// case's data directory so restart segments and the sibling smoke test
// reopen the same state) and drops it when the test ends.
func openPGStore(t testing.TB, dataDir, evidenceRoot string) store.Store {
	t.Helper()
	dsn := os.Getenv("AAS_TEST_PG_DSN")
	sum := sha256.Sum256([]byte(dataDir))
	schema := "api_case_" + hex.EncodeToString(sum[:8])
	bootstrap, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open pgx bootstrap: %v", err)
	}
	if _, err := bootstrap.Exec(fmt.Sprintf("CREATE SCHEMA IF NOT EXISTS %s", schema)); err != nil {
		_ = bootstrap.Close()
		t.Fatalf("create api schema: %v", err)
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		_ = bootstrap.Close()
		t.Fatalf("parse pg dsn: %v", err)
	}
	cfg.RuntimeParams["search_path"] = schema
	st, err := pgxstore.New(stdlib.RegisterConnConfig(cfg), pgxstore.Options{EvidenceDir: evidenceRoot})
	if err != nil {
		_ = bootstrap.Close()
		t.Fatalf("open pgx: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, _ = bootstrap.ExecContext(ctx, fmt.Sprintf("DROP SCHEMA IF EXISTS %s CASCADE", schema))
		_ = bootstrap.Close()
	})
	return st
}

func TestRESTGolden(t *testing.T) {
	apitest.ReplayAll(t, newTestServer)
}

func newTestServer(t testing.TB, o apitest.Options) (string, func(ctx context.Context, key, password string) error) {
	return newServerWith(t, o, false, nil)
}

func newPGTestServer(t testing.TB, o apitest.Options) (string, func(ctx context.Context, key, password string) error) {
	return newServerWith(t, o, true, nil)
}

// newServerWith starts a test server over a fresh store. wrap, when set,
// wraps the store the server reads and writes through (a test's view of a
// state no command can reach yet); the orchestrator and the hooks keep the
// unwrapped store.
func newServerWith(t testing.TB, o apitest.Options, postgres bool, wrap func(store.Store) store.Store) (string, func(ctx context.Context, key, password string) error) {
	dataDir := o.DataDir
	evidenceRoot := filepath.Join(dataDir, "attachments")
	var st store.Store
	var dbPath string
	if postgres {
		st = openPGStore(t, dataDir, evidenceRoot)
	} else {
		st, dbPath = openGoldenStore(t, dataDir, evidenceRoot)
	}
	ctx := context.Background()
	if err := st.Migrate(ctx); err != nil {
		_ = st.Close()
		t.Fatalf("migrate: %v", err)
	}
	served := st
	if wrap != nil {
		served = wrap(st)
	}
	deps := &Dependencies{
		Store: served, EvidenceRoot: evidenceRoot, DBPath: dbPath,
		Now:          func() time.Time { return o.FixedNow },
		Orchestrator: orchestrator.New(st, orchestrator.Options{Now: func() time.Time { return o.FixedNow }}),
	}
	apiServer := New(deps)
	// The reference syncs journals before migrate_entity_core writes the
	// seed's migration vouchers: a fresh process sees an empty cache, a
	// restart sees the persisted journals.
	if err := apiServer.HydrateJournals(ctx); err != nil {
		_ = st.Close()
		t.Fatalf("hydrate journals: %v", err)
	}
	if err := app.Seed(ctx, st, o.FixedNow); err != nil {
		_ = st.Close()
		t.Fatalf("seed: %v", err)
	}
	srv := httptest.NewServer(apiServer.Handler())
	var closed bool
	closeAll := func(ctx context.Context) error {
		if closed {
			return nil
		}
		closed = true
		srv.Close()
		return st.Close()
	}
	o.Hooks.Close = closeAll
	o.Hooks.Settle = func(ctx context.Context) error { return nil }
	o.Hooks.Store = st
	t.Cleanup(func() {
		if !closed {
			_ = closeAll(context.Background())
		}
	})
	provision := func(ctx context.Context, key, password string) error {
		var display, positionID string
		for _, p := range o.Principals {
			if p.PrincipalKey == key {
				display, positionID = p.DisplayName, p.PositionID
				break
			}
		}
		if _, err := app.ProvisionPrincipal(ctx, st, key, display, positionID, password, o.FixedNow.Unix()); err != nil {
			return err
		}
		if password == "" {
			if _, err := app.IssueCredential(ctx, st, key, apitest.Token(key), o.FixedNow.Unix(), 90, nil); err != nil {
				return err
			}
		}
		return nil
	}
	return srv.URL, provision
}
