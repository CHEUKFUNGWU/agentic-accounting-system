package api

import (
	"strings"
	"testing"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/mcproles"
)

// REQ-0035 review P3-10: failures from one address lock the account at
// that address only, and a login for an account with no password still
// runs a real hash check.
func TestReviewP310LoginThrottleAndTiming(t *testing.T) {
	a := loginBuckets("203.0.113.5", "cpa-griffin")
	b := loginBuckets("198.51.100.7", "cpa-griffin")
	if a[1] == b[1] {
		t.Fatal("two addresses share the account's throttle bucket")
	}
	if a[0] == b[0] {
		t.Fatal("two addresses share an address bucket")
	}
	h := dummyPasswordHash()
	if !strings.HasPrefix(h, "$argon2id$") {
		t.Fatalf("dummy hash = %q, want a real argon2id hash", h)
	}
	if mcproles.VerifyPHC("anything", h) == nil {
		t.Fatal("the dummy hash accepted a guess")
	}
}
