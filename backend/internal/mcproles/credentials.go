package mcproles

// The credential wall's resolution half: aas1. Bearer parsing, token
// lookup, and the fail-closed policy that turns a token into a session.
// Mirrors auth.resolve_api_key + auth.digest + mcp_roles.resolve_token.

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/positions"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/mcpserver"
)

// tokenPrefix and tokenMaxLen are resolve_api_key's two structural gates:
// the aas1. prefix and a 200-character ceiling.
const (
	tokenPrefix = "aas1."
	tokenMaxLen = 200
)

// Digest mirrors core/auth.py digest(): the sha256 hex of the UTF-8 value —
// the form the api_credentials.token_hash column stores. The store's
// lookup applies the same form; this function exists for the policy's own
// comparisons and tests (keep one form in the system).
func Digest(value string) string { return store.TokenDigest(value) }

// ParseBearer extracts the token from an Authorization header value: the
// case-insensitive "bearer " scheme, then the token. "" when the header is
// absent or malformed — an unauthenticated request, never an error.
func ParseBearer(header string) string {
	raw := strings.TrimSpace(header)
	if len(raw) < 7 || !strings.EqualFold(raw[:7], "bearer ") {
		return ""
	}
	return strings.TrimSpace(raw[7:])
}

// ValidTokenFormat applies resolve_api_key's structural gates: the aas1.
// prefix and the length ceiling.
func ValidTokenFormat(token string) bool {
	return strings.HasPrefix(token, tokenPrefix) && len(token) <= tokenMaxLen
}

// Deny is the wall's refusal: the HTTP status and the JSON body the
// reference's RequirePosition._deny writes ({"error", "detail"}).
type Deny struct {
	Status int
	Code   string
	Detail string
}

func (d *Deny) Error() string { return d.Code + ": " + d.Detail }

// denyUnauthorized is the 401 of RequirePosition and resolve_api_key —
// every resolution failure (unknown, revoked, expired, HUMAN principal,
// inactive row, unknown position) answers identically: fail closed, tell
// the caller nothing about which check failed.
func denyUnauthorized() *Deny {
	return &Deny{
		Status: http.StatusUnauthorized,
		Code:   "UNAUTHENTICATED",
		Detail: "缺少或無效的憑證。請以 Authorization: Bearer <token> 連線。",
	}
}

// denyPositionMismatch is the 403 of RequirePosition: a valid credential
// for another surface.
func denyPositionMismatch(session mcpserver.Session, positionID string) *Deny {
	return &Deny{
		Status: http.StatusForbidden,
		Code:   "POSITION_MISMATCH",
		Detail: "憑證所屬崗位為 " + session.Position.TitleZh + "，不可使用 " + positionID + " 這個介面。",
	}
}

// IsDenied reports whether err is the wall's refusal.
func IsDenied(err error) (*Deny, bool) {
	var d *Deny
	if errors.As(err, &d) {
		return d, true
	}
	return nil, false
}

// ResolveToken turns one bearer token into a session, mirroring
// auth.resolve_api_key + mcp_roles.resolve_token check for check, failing
// closed to the 401 Deny on every refusal:
//
//  1. structural gates (aas1. prefix, ≤200 chars);
//  2. the credential row by sha256 (the store returns rows AS STORED —
//     expiry and revocation are decided HERE, never in SQL);
//  3. the principal row;
//  4. **the human refusal (the O2-g control)**: the reference's
//     resolve_api_key returns None for is_human principals — human
//     principals have NO aas1. credentials, so the human-only tools are
//     structurally unreachable. This port reproduces that exactly and
//     refuses at the wall as defense in depth: a resolved principal with
//     is_human must never yield a session;
//  5. the row's status must be ACTIVE and its position must exist;
//  6. last_used_at is touched only after everything passed (the
//     reference's commit).
func ResolveToken(ctx context.Context, st store.Store, token string, now time.Time) (mcpserver.Session, error) {
	if !ValidTokenFormat(token) {
		return mcpserver.Session{}, denyUnauthorized()
	}
	credential, err := st.ResolveApiCredential(ctx, token)
	if err != nil {
		return mcpserver.Session{}, denyUnauthorized()
	}
	if credential.RevokedAt != nil {
		return mcpserver.Session{}, denyUnauthorized()
	}
	if credential.ExpiresAt <= now.Unix() {
		return mcpserver.Session{}, denyUnauthorized()
	}
	principal, err := st.PrincipalByPrincipalID(ctx, credential.PrincipalID)
	if err != nil {
		return mcpserver.Session{}, denyUnauthorized()
	}
	// The O2-g wall: humans never resolve through an API credential.
	if principal.IsHuman {
		return mcpserver.Session{}, denyUnauthorized()
	}
	if principal.Status != "ACTIVE" {
		return mcpserver.Session{}, denyUnauthorized()
	}
	position, ok := positions.POSITIONS[principal.PositionID]
	if !ok {
		return mcpserver.Session{}, denyUnauthorized()
	}
	// A position that only a person may hold (ADMIN, FOUNDER_DIRECTOR,
	// CPA_ADVISOR) never resolves through an API credential, even when an
	// agent row was given it outside the CLI's check (REQ-0035 review P2-18).
	if position.IsHuman {
		return mcpserver.Session{}, denyUnauthorized()
	}
	// principal_from replaces the catalog's is_human with the row's value;
	// past the refusal above the row's flag is false for agents.
	position.IsHuman = principal.IsHuman

	session := mcpserver.Session{
		Position:     position,
		PrincipalKey: principal.PrincipalKey,
		PrincipalID:  principal.PrincipalID,
		CredentialID: credential.CredentialID,
	}
	if err := st.TouchApiCredential(ctx, credential.CredentialID, now.UTC().Format("2006-01-02T15:04:05+00:00")); err != nil {
		return mcpserver.Session{}, err
	}
	return session, nil
}
