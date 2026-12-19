// Command aasd is the composition root of the Go backend: configuration,
// wiring and lifespan (design rule 4). It serves the frozen REST/SSE contract
// on /api/v1, the per-position MCP surfaces on /mcp/<role>, and runs the
// durable outbox dispatcher.
package main

import (
	"context"
	"encoding/json"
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

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/api"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/app"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/store"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/store/pgx"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/store/sqlite"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/mcproles"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/orchestrator"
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
	if err := run(); err != nil {
		log.Fatalf("aasd: %v", err)
	}
}

func run() error {
	addr := flag.String("addr", envOr("AASD_ADDR", "127.0.0.1:8000"), "listen address")
	dataDir := flag.String("data-dir", defaultDataDir(), "local data directory (SQLite ledger and evidence attachments)")
	dbPath := flag.String("db", envOr("AAS_DB_PATH", ""), "SQLite database path (default <data-dir>/ledger.db)")
	databaseURL := flag.String("database-url", os.Getenv("DATABASE_URL"), "PostgreSQL DSN (postgres://...); SQLite when empty")
	evidenceDir := flag.String("evidence-dir", "", "attachments root (default <data-dir>/attachments)")
	flag.Parse()

	if err := os.MkdirAll(*dataDir, 0o755); err != nil {
		return fmt.Errorf("data dir: %w", err)
	}
	evidence := *evidenceDir
	if evidence == "" {
		evidence = filepath.Join(*dataDir, "attachments")
	}
	if err := os.MkdirAll(evidence, 0o755); err != nil {
		return fmt.Errorf("evidence dir: %w", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var (
		st       store.Store
		sqliteDB string
		err      error
	)
	if strings.HasPrefix(*databaseURL, "postgres://") || strings.HasPrefix(*databaseURL, "postgresql://") {
		st, err = pgx.New(*databaseURL, pgx.Options{EvidenceDir: evidence})
	} else {
		sqliteDB = *dbPath
		if sqliteDB == "" {
			sqliteDB = filepath.Join(*dataDir, "ledger.db")
		}
		st, err = sqlite.New(sqliteDB, sqlite.Options{EvidenceDir: evidence})
	}
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer st.Close()

	if err := st.Migrate(ctx); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	now := time.Now().UTC()
	if _, err := st.Entity(ctx, "AU-OPC-01"); err != nil {
		if store.KindOf(err) != store.KindEntityNotFound {
			return fmt.Errorf("probe seed: %w", err)
		}
		if err := app.Seed(ctx, st, now); err != nil {
			return fmt.Errorf("seed: %w", err)
		}
	}

	orch := orchestrator.New(st, orchestrator.Options{Now: func() time.Time { return time.Now().UTC() }})
	apiDeps := &api.Dependencies{
		Store: st, EvidenceRoot: evidence, DBPath: sqliteDB, Orchestrator: orch,
		Settle: func(c context.Context) error { _, err := orch.DispatchOnce(c); return err },
		Close:  func(context.Context) error { return nil },
	}
	apiHandler := api.New(apiDeps).Handler()

	mcpMux := http.NewServeMux()
	if err := mcproles.Mount(mcpMux, &mcproles.Dependencies{
		Store: st, EvidenceRoot: evidence,
	}); err != nil {
		return fmt.Errorf("mount MCP: %w", err)
	}

	root := http.NewServeMux()
	root.Handle("/api/", apiHandler)
	root.Handle("/mcp/", mcpMux)
	root.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok"})
	})

	// Retry worker: period dispatch picks up due deliveries after failures.
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_, _ = orch.DispatchOnce(ctx)
			}
		}
	}()

	srv := &http.Server{
		Addr:              *addr,
		Handler:           root,
		ReadHeaderTimeout: 5 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		log.Printf("aasd listening on http://%s (data=%s)", *addr, *dataDir)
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
