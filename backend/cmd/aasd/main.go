// Command aasd is the composition root of the Go backend: configuration,
// wiring and lifespan (design rule 4). It serves the frozen REST/SSE contract
// on /api/v1, the per-position MCP surfaces on /mcp/<role>, and runs the
// durable outbox dispatcher.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/api"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/app"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store/pgx"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store/sqlite"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/mcproles"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/orchestrator"
)

func defaultDataDir() string {
	if v := os.Getenv("AGENTIC_ACCOUNTING_DATA_DIR"); v != "" {
		return v
	}
	switch runtime.GOOS {
	case "darwin":
		home, _ := os.UserHomeDir()
		return filepath.Join(home, "Library", "Application Support", "AgenticAccounting")
	case "windows":
		if appdata := os.Getenv("APPDATA"); appdata != "" {
			return filepath.Join(appdata, "AgenticAccounting")
		}
		home, _ := os.UserHomeDir()
		return filepath.Join(home, ".agentic_accounting")
	default:
		home, _ := os.UserHomeDir()
		return filepath.Join(home, ".local", "share", "AgenticAccounting")
	}
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "auth" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := runAuth(ctx, os.Args[2:], terminalPasswords(os.Stdin, os.Stderr), os.Stdout, time.Now()); err != nil {
			fmt.Fprintln(os.Stderr, "aasd auth:", strings.TrimPrefix(err.Error(), app.ErrOperatorInput.Error()+": "))
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "periods" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := runPeriods(ctx, os.Args[2:], os.Stdout, time.Now()); err != nil {
			fmt.Fprintln(os.Stderr, "aasd periods:", strings.TrimPrefix(err.Error(), app.ErrOperatorInput.Error()+": "))
			os.Exit(1)
		}
		return
	}
	if err := run(); err != nil {
		log.Fatalf("aasd: %v", err)
	}
}

// storeConfig is the store selection shared by the server and the auth
// subcommand.
type storeConfig struct {
	dataDir, dbPath, databaseURL, evidenceDir *string
}

func storeFlags(fs *flag.FlagSet) storeConfig {
	return storeConfig{
		dataDir:     fs.String("data-dir", defaultDataDir(), "local data directory (SQLite ledger and evidence attachments)"),
		dbPath:      fs.String("db", envOr("AAS_DB_PATH", ""), "SQLite database path (default <data-dir>/ledger.db)"),
		databaseURL: fs.String("database-url", os.Getenv("DATABASE_URL"), "PostgreSQL DSN (postgres://...); SQLite when empty"),
		evidenceDir: fs.String("evidence-dir", "", "attachments root (default <data-dir>/attachments)"),
	}
}

type openedStore struct {
	store    store.Store
	sqliteDB string
	evidence string
	dataDir  string
}

// openStore creates the data directories, opens SQLite or PostgreSQL and
// applies the migrations.
func openStore(ctx context.Context, cfg storeConfig) (openedStore, error) {
	if err := os.MkdirAll(*cfg.dataDir, 0o700); err != nil {
		return openedStore{}, fmt.Errorf("data dir: %w", err)
	}
	evidence := *cfg.evidenceDir
	if evidence == "" {
		evidence = filepath.Join(*cfg.dataDir, "attachments")
	}
	if err := os.MkdirAll(evidence, 0o700); err != nil {
		return openedStore{}, fmt.Errorf("evidence dir: %w", err)
	}
	var (
		st       store.Store
		sqliteDB string
		err      error
	)
	if strings.HasPrefix(*cfg.databaseURL, "postgres://") || strings.HasPrefix(*cfg.databaseURL, "postgresql://") {
		st, err = pgx.New(*cfg.databaseURL, pgx.Options{EvidenceDir: evidence})
	} else {
		sqliteDB = *cfg.dbPath
		if sqliteDB == "" {
			sqliteDB = filepath.Join(*cfg.dataDir, "ledger.db")
		}
		st, err = sqlite.New(sqliteDB, sqlite.Options{EvidenceDir: evidence})
	}
	if err != nil {
		return openedStore{}, fmt.Errorf("open store: %w", err)
	}
	if err := st.Migrate(ctx); err != nil {
		st.Close()
		return openedStore{}, fmt.Errorf("migrate: %w", err)
	}
	return openedStore{store: st, sqliteDB: sqliteDB, evidence: evidence, dataDir: *cfg.dataDir}, nil
}

// ensureSeeded seeds a fresh install (no AU-OPC-01 entity yet).
func ensureSeeded(ctx context.Context, st store.Store, now time.Time) error {
	if _, err := st.Entity(ctx, "AU-OPC-01"); err != nil {
		if store.KindOf(err) != store.KindEntityNotFound {
			return fmt.Errorf("probe seed: %w", err)
		}
		if err := app.Seed(ctx, st, now); err != nil {
			return fmt.Errorf("seed: %w", err)
		}
	}
	return nil
}

func run() error {
	addr := flag.String("addr", envOr("AASD_ADDR", "127.0.0.1:8000"), "listen address")
	cfg := storeFlags(flag.CommandLine)
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	opened, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	st, sqliteDB, evidence := opened.store, opened.sqliteDB, opened.evidence
	defer st.Close()

	orch := orchestrator.New(st, orchestrator.Options{Now: func() time.Time { return time.Now().UTC() }})
	nudge, stopWorker := startDeliveryWorker(orch, time.Second)
	// The worker stops, and its in-flight dispatch finishes, before the
	// store closes: this deferred stop runs before the deferred Close.
	defer stopWorker()
	apiDeps := &api.Dependencies{
		Store: st, EvidenceRoot: evidence, DBPath: sqliteDB, Orchestrator: orch,
		DispatchNudge: nudge,
	}
	apiServer := api.New(apiDeps)
	// Sync persisted journals before a fresh seed writes migration vouchers,
	// matching the reference lifespan's sync -> seed/migrate order.
	if err := apiServer.HydrateJournals(ctx); err != nil {
		return fmt.Errorf("hydrate journals: %w", err)
	}
	if err := ensureSeeded(ctx, st, time.Now().UTC()); err != nil {
		return err
	}
	apiHandler := apiServer.Handler()

	mcpMux := http.NewServeMux()
	if err := mcproles.Mount(mcpMux, &mcproles.Dependencies{
		Store: st, EvidenceRoot: evidence,
	}); err != nil {
		return fmt.Errorf("mount MCP: %w", err)
	}

	root := http.NewServeMux()
	root.Handle("/api/", apiHandler)
	root.Handle("/mcp/", mcpMux)

	// Read and idle limits (REQ-0035 review P3-12). No WriteTimeout: event
	// streams stay open for as long as the client listens.
	srv := &http.Server{
		Addr:              *addr,
		Handler:           root,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       2 * time.Minute,
		IdleTimeout:       2 * time.Minute,
	}
	if msg := plainHTTPWarning(*addr); msg != "" {
		log.Print(msg)
	}
	// Open event streams end at shutdown instead of holding it for its
	// whole timeout (REQ-0035 review P2-26).
	srv.RegisterOnShutdown(apiServer.CloseStreams)
	errCh := make(chan error, 1)
	go func() {
		log.Printf("aasd listening on http://%s (data=%s)", *addr, opened.dataDir)
		errCh <- srv.ListenAndServe()
	}()
	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}
