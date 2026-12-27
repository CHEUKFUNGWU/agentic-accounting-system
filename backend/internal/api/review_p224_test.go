package api

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
)

// failingReads is a store whose trial-balance and entity reads fail.
type failingReads struct{ store.Store }

func (failingReads) TrialBalance(context.Context, string) ([]store.TrialBalanceRow, error) {
	return nil, errors.New("database unavailable")
}

func (failingReads) Entity(context.Context, string) (store.Entity, error) {
	return store.Entity{}, errors.New("database unavailable")
}

// REQ-0035 review P2-24: a failed read is an error, never an empty control
// set or an unlocked entity.
func TestReviewP224FailedReadsFailClosed(t *testing.T) {
	s := &Server{deps: &Dependencies{Store: failingReads{}}}
	if got, err := s.controlAccounts(context.Background(), "AU-OPC-01"); err == nil {
		t.Fatalf("controlAccounts on a failed read = %v, nil; want an error", got)
	}
	w := httptest.NewRecorder()
	entityReadFailed(w, errors.New("database unavailable"), "AU-OPC-01")
	if w.Code != 500 {
		t.Fatalf("failed entity read answered %d, want 500", w.Code)
	}
	w = httptest.NewRecorder()
	entityReadFailed(w, &store.Error{Kind: store.KindEntityNotFound}, "XX")
	if w.Code != 404 {
		t.Fatalf("unknown entity answered %d, want 404", w.Code)
	}
}
