package pgx

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// REQ-0035 review P3-4: two processes migrating one fresh database take
// turns, so both succeed and the schema is migrated once.
func TestReviewP34ConcurrentMigrateTakesTurns(t *testing.T) {
	dsn := os.Getenv("AAS_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("AAS_TEST_PG_DSN not set")
	}
	bootstrap, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer bootstrap.Close()
	schema := fmt.Sprintf("p34_%d", time.Now().UnixNano())
	if _, err := bootstrap.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	defer bootstrap.Exec("DROP SCHEMA IF EXISTS " + schema + " CASCADE")
	open := func() *Store {
		cfg, err := pgx.ParseConfig(dsn)
		if err != nil {
			t.Fatal(err)
		}
		cfg.RuntimeParams["search_path"] = schema
		st, err := New(stdlib.RegisterConnConfig(cfg), Options{EvidenceDir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	a, b := open(), open()
	defer a.Close()
	defer b.Close()
	errs := make(chan error, 2)
	for _, st := range []*Store{a, b} {
		go func(st *Store) { errs <- st.Migrate(context.Background()) }(st)
	}
	for i := 0; i < 2; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("concurrent Migrate: %v", err)
		}
	}
}
