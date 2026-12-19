package api

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/api/apitest"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/app"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/store/sqlite"
)

func TestRESTGolden(t *testing.T) {
	apitest.ReplayAll(t, newTestServer)
}

func newTestServer(t testing.TB, o apitest.Options) (string, func(ctx context.Context, key, password string) error) {
	dataDir := o.DataDir
	dbPath := filepath.Join(dataDir, "ledger.db")
	evidenceRoot := filepath.Join(dataDir, "attachments")
	st, err := sqlite.New(dbPath, sqlite.Options{EvidenceDir: evidenceRoot})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	ctx := context.Background()
	if err := st.Migrate(ctx); err != nil {
		_ = st.Close()
		t.Fatalf("migrate: %v", err)
	}
	if err := app.Seed(ctx, st, o.FixedNow); err != nil {
		_ = st.Close()
		t.Fatalf("seed: %v", err)
	}
	deps := &Dependencies{
		Store: st, EvidenceRoot: evidenceRoot, DBPath: dbPath,
		Now: func() time.Time { return o.FixedNow },
	}
	srv := httptest.NewServer(New(deps).Handler())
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
