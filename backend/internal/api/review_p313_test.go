package api

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/positions"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
)

// REQ-0035 review P3-13: the close handler needs a person with review
// authority, and a missing principal is refused instead of panicking.
func TestReviewP313ClosePeriodNeedsAReviewingPerson(t *testing.T) {
	s := &Server{deps: &Dependencies{}}
	call := func(p *Principal) int {
		req := httptest.NewRequest("POST", "/api/v1/entities/AU-OPC-01/periods/2026-10/close", nil)
		if p != nil {
			req = req.WithContext(context.WithValue(req.Context(), principalKey{}, p))
		}
		w := httptest.NewRecorder()
		s.handleClosePeriod(w, req)
		return w.Code
	}
	if code := call(nil); code != 401 {
		t.Fatalf("no principal = %d, want 401", code)
	}
	agent := &Principal{Row: store.Principal{PrincipalKey: "gl-chief-01"}, Position: positions.POSITIONS["GL_ACCOUNTANT"]}
	if code := call(agent); code != 403 {
		t.Fatalf("reviewing agent = %d, want 403", code)
	}
	nonReviewer := &Principal{Row: store.Principal{PrincipalKey: "h", IsHuman: true}, Position: positions.POSITIONS["AP_CLERK"]}
	if code := call(nonReviewer); code != 403 {
		t.Fatalf("person without review authority = %d, want 403", code)
	}
}
