package api

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

// REQ-0035 review P3-11: server errors hide internal text, a rebound Host
// is not trusted as an origin, and the session cookie is cleared with the
// attributes it was set with.
func TestReviewP311ErrorsOriginsCookies(t *testing.T) {
	w := httptest.NewRecorder()
	writeAPIError(w, errDetail(500, "sqlite: open /home/user/.aas/aas.db: disk I/O error"))
	if strings.Contains(w.Body.String(), "/home/user") || !strings.Contains(w.Body.String(), "Internal Server Error") {
		t.Fatalf("500 body = %s, want the generic message", w.Body.String())
	}
	w = httptest.NewRecorder()
	writeAPIError(w, errDetail(500, "WORKSPACE_RECEIPTS_CORRUPT: The workspace's command receipts cannot be read."))
	if !strings.Contains(w.Body.String(), "WORKSPACE_RECEIPTS_CORRUPT") {
		t.Fatalf("coded 500 body = %s, want the code kept", w.Body.String())
	}

	s := &Server{deps: &Dependencies{}}
	req := httptest.NewRequest("POST", "/api/v1/auth/logout", nil)
	req.Host = "evil.example:8000"
	req.Header.Set("Origin", "http://evil.example:8000")
	if s.checkOrigin(req) == nil {
		t.Fatal("a rebound host was trusted as its own origin")
	}
	req.Host = "localhost:8000"
	req.Header.Set("Origin", "http://localhost:8000")
	if err := s.checkOrigin(req); err != nil {
		t.Fatalf("the loopback origin was refused: %v", err)
	}

	set, clear := httptest.NewRecorder(), httptest.NewRecorder()
	setLoginCookie(set, "t")
	clearSessionCookie(clear)
	attrs := func(h string) string {
		parts := strings.Split(h, "; ")
		keep := []string{}
		for _, p := range parts[1:] {
			if !strings.HasPrefix(p, "Max-Age") && !strings.HasPrefix(p, "expires") {
				keep = append(keep, p)
			}
		}
		return strings.Join(keep, "; ")
	}
	if a, b := attrs(set.Header().Get("Set-Cookie")), attrs(clear.Header().Get("Set-Cookie")); a != b {
		t.Fatalf("cleared cookie attributes %q differ from the set cookie's %q", b, a)
	}
}

// REQ-0035 review P3-5: the lock event payload stays valid JSON whatever
// the signer's name holds.
func TestReviewP35LockEventPayloadIsMarshalled(t *testing.T) {
	raw, err := lockEventPayload(`Griffin "CPA" \ Wu`, "2026-10")
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]string
	if err := json.Unmarshal(raw, &out); err != nil || out["signed_by"] != `Griffin "CPA" \ Wu` || out["period"] != "2026-10" {
		t.Fatalf("payload %s = %v (%v)", raw, out, err)
	}
	if string(raw) != `{"signed_by":"Griffin \"CPA\" \\ Wu","period":"2026-10"}` {
		t.Fatalf("payload %s, want the recorded key order", raw)
	}
}
