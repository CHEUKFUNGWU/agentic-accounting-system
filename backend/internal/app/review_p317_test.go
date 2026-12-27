package app

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store/sqlite"
)

// REQ-0035 review P3-17: provisioning checks the position. An unknown
// position is refused, and a position only a person may hold takes a
// password.
func TestReviewP317ProvisionChecksThePosition(t *testing.T) {
	st, err := sqlite.New(filepath.Join(t.TempDir(), "p.db"), sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := ProvisionPrincipal(ctx, st, "x", "X", "NO_SUCH_POSITION", "", 1); !errors.Is(err, ErrOperatorInput) {
		t.Fatalf("unknown position = %v, want an operator refusal", err)
	}
	if _, err := ProvisionPrincipal(ctx, st, "cpa-bot", "CPA bot", "CPA_ADVISOR", "", 1); !errors.Is(err, ErrOperatorInput) {
		t.Fatalf("agent in a human-only position = %v, want an operator refusal", err)
	}
	if _, err := ProvisionPrincipal(ctx, st, "ap-bot", "AP bot", "AP_CLERK", "", 1); err != nil {
		t.Fatalf("agent in AP_CLERK: %v", err)
	}
}
