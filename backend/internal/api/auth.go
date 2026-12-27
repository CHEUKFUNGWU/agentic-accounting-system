package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/app"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/positions"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/mcproles"
)

type principalKey struct{}

// Principal is the authenticated caller for one request.
type Principal struct {
	Row        store.Principal
	Position   positions.Position
	Credential string
	Method     string // "session" or "bearer"
	SessionID  string // digest(token) when Method == session
	CSRF       string // plaintext csrf token when Method == session
}

func (p *Principal) public() map[string]any {
	commands := append([]string{}, positions.MonolithCommands(p.Position)...)
	sort.Strings(commands)
	return map[string]any{
		"principalKey":     p.Row.PrincipalKey,
		"displayName":      p.Row.DisplayName,
		"positionId":       p.Position.PositionID,
		"positionTitle":    p.Position.TitleEn,
		"isHuman":          p.Row.IsHuman,
		"canPrepare":       p.Position.CanPrepare,
		"canReview":        p.Position.CanReview,
		"isAdmin":          p.Position.PositionID == "ADMIN",
		"canReadWorkspace": p.Position.ReadAllAccounts,
		"commands":         commands,
	}
}

func principalFromRow(ctx context.Context, st store.Store, row store.Principal, credentialID, method string) (*Principal, bool) {
	if row.Status != "ACTIVE" {
		return nil, false
	}
	pos, ok := positions.POSITIONS[row.PositionID]
	if !ok {
		return nil, false
	}
	pos.IsHuman = row.IsHuman
	return &Principal{Row: row, Position: pos, Credential: credentialID, Method: method}, true
}

func unauthorized() *apiError {
	return &apiError{status: http.StatusUnauthorized, message: "UNAUTHENTICATED",
		detail: "UNAUTHENTICATED", headers: map[string]string{"WWW-Authenticate": "Bearer"}}
}

// resolveBearer resolves an aas1. token under the same fail-closed policy as
// mcproles.ResolveToken, returning the principal row the REST layer needs.
func (s *Server) resolveBearer(ctx context.Context, token string) (*Principal, bool, error) {
	if !strings.HasPrefix(token, "aas1.") || len(token) > 200 {
		return nil, false, nil
	}
	cred, err := s.deps.Store.ResolveApiCredential(ctx, token)
	if err != nil || cred.RevokedAt != nil || cred.ExpiresAt <= s.deps.now().Unix() {
		return nil, false, nil
	}
	row, err := s.deps.Store.PrincipalByPrincipalID(ctx, cred.PrincipalID)
	if err != nil || row.IsHuman || row.Status != "ACTIVE" {
		return nil, false, nil
	}
	p, ok := principalFromRow(ctx, s.deps.Store, row, cred.CredentialID, "bearer")
	if !ok {
		return nil, false, nil
	}
	at := s.deps.now().UTC().Format("2006-01-02T15:04:05+00:00")
	if err := s.deps.Store.TouchApiCredential(ctx, cred.CredentialID, at); err != nil {
		return nil, false, err
	}
	return p, true, nil
}

func (s *Server) currentPrincipal(w http.ResponseWriter, r *http.Request) (*Principal, bool) {
	rawAuth := r.Header.Get("Authorization")
	if rawAuth != "" {
		raw := strings.TrimSpace(rawAuth)
		if len(raw) < 7 || !strings.EqualFold(raw[:7], "bearer ") {
			writeAPIError(w, unauthorized())
			return nil, false
		}
		p, ok, err := s.resolveBearer(r.Context(), strings.TrimSpace(raw[7:]))
		if err != nil {
			internalServerError(w)
			return nil, false
		}
		if !ok {
			writeAPIError(w, unauthorized())
			return nil, false
		}
		return p, true
	}
	cookie, err := r.Cookie(sessionCookie)
	if err != nil || cookie.Value == "" || len(cookie.Value) > 200 {
		writeAPIError(w, unauthorized())
		return nil, false
	}
	token := cookie.Value
	session, err := s.deps.Store.SessionByDigest(r.Context(), store.TokenDigest(token))
	if err != nil || session.RevokedAt != nil || session.ExpiresAt <= s.deps.now().Unix() {
		writeAPIError(w, unauthorized())
		return nil, false
	}
	row, err := s.deps.Store.PrincipalByPrincipalID(r.Context(), session.PrincipalID)
	if err != nil || !row.IsHuman {
		writeAPIError(w, unauthorized())
		return nil, false
	}
	p, ok := principalFromRow(r.Context(), s.deps.Store, row, session.SessionID, "session")
	if !ok {
		writeAPIError(w, unauthorized())
		return nil, false
	}
	p.SessionID = session.SessionID
	if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
		if err := s.checkOrigin(r); err != nil {
			writeAPIError(w, err)
			return nil, false
		}
		got := store.TokenDigest(r.Header.Get("X-CSRF-Token"))
		if subtle.ConstantTimeCompare([]byte(got), []byte(session.CSRFHash)) != 1 {
			writeAPIError(w, errDetail(http.StatusForbidden, "CSRF_TOKEN_REQUIRED"))
			return nil, false
		}
	}
	return p, true
}

func (s *Server) enforceAccess(p *Principal, r *http.Request) *apiError {
	path := r.URL.Path
	pos := p.Position
	if strings.HasPrefix(path, "/api/v1/auth/") || strings.HasPrefix(path, "/api/v1/admin/") {
		if strings.HasPrefix(path, "/api/v1/admin/") && pos.PositionID != "ADMIN" {
			return errDetail(http.StatusForbidden, "ADMIN_REQUIRED")
		}
		return nil
	}
	if strings.HasPrefix(path, "/api/v1/monolith/") {
		// The payables accountant records bills through the Monolith but
		// sees only the payables view of it (review P1-2).
		if !pos.ReadAllAccounts && len(positions.MonolithCommands(pos)) > 0 &&
			(path == "/api/v1/monolith/workspace" || path == "/api/v1/monolith/commands") {
			return nil
		}
		if !pos.ReadAllAccounts {
			return errDetail(http.StatusForbidden, "WORKSPACE_SCOPE_REQUIRED: Use your position-scoped MCP surface.")
		}
		return nil
	}
	if strings.HasPrefix(path, "/api/v1/audit/") || strings.HasPrefix(path, "/api/v1/desktop/") || strings.HasPrefix(path, "/api/v1/mcp/") {
		switch pos.PositionID {
		case "ADMIN", "CPA_ADVISOR", "FOUNDER_DIRECTOR", "FINANCE_MANAGER", "GL_ACCOUNTANT", "AUDITOR_READONLY":
		default:
			return errDetail(http.StatusForbidden, "GOVERNANCE_ROLE_REQUIRED")
		}
		if r.Method == http.MethodPost && pos.PositionID != "ADMIN" {
			return errDetail(http.StatusForbidden, "ADMIN_REQUIRED")
		}
		return nil
	}
	if pos.PositionID == "ADMIN" {
		return errDetail(http.StatusForbidden, "ACCOUNTING_ACCESS_DENIED")
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		if !pos.ReadAllAccounts {
			return errDetail(http.StatusForbidden, "ACCOUNT_SCOPE_REQUIRED: Use your position-scoped MCP surface.")
		}
		return nil
	}
	// Opening a fiscal period is a person's act (REQ-0035 review P2-4).
	if r.Method == http.MethodPost && strings.HasPrefix(path, "/api/v1/entities/") && strings.HasSuffix(path, "/periods") {
		if !p.Row.IsHuman {
			return errDetail(http.StatusForbidden, "HUMAN_REQUIRED: Only a person opens a fiscal period.")
		}
		return nil
	}
	// Closing an exception is a person's act (REQ-0035 review P2-22); the
	// handler refuses agents with HUMAN_REQUIRED.
	if strings.HasPrefix(path, "/api/v1/exceptions/") && strings.HasSuffix(path, "/resolve") {
		if !p.Row.IsHuman {
			return errDetail(http.StatusForbidden, "HUMAN_REQUIRED: Only a person closes an exception; agents propose a resolution.")
		}
		return nil
	}
	if strings.HasSuffix(path, "/lock") || strings.HasSuffix(path, "/close") {
		return errDetail(http.StatusForbidden, "MFA_REQUIRED: Signing and closing require the upcoming MFA enrollment flow.")
	}
	if strings.HasSuffix(path, "/review") || strings.HasSuffix(path, "/approve") || strings.HasSuffix(path, "/reject") {
		if !pos.CanReview {
			return errDetail(http.StatusForbidden, "REVIEW_PERMISSION_REQUIRED")
		}
		// Agents never approve (REQ-0035 review P2-23). The review service
		// refuses them too; this keeps the wall at the door.
		if !p.Row.IsHuman {
			return errDetail(http.StatusForbidden, app.HumanReviewerRequired)
		}
		return nil
	}
	if pos.PositionID == "AP_CLERK" && !(path == "/api/v1/webhooks/personal-expense-split" || path == "/api/v1/reporting/aje" ||
		strings.HasPrefix(path, "/api/v1/documents") || strings.HasPrefix(path, "/api/v1/vouchers")) {
		return errDetail(http.StatusForbidden, "COMMAND_NOT_AUTHORIZED")
	}
	if !pos.CanPrepare {
		return errDetail(http.StatusForbidden, "PREPARE_PERMISSION_REQUIRED")
	}
	if !containsString(pos.AccountScope, "*") && pos.PositionID != "AP_CLERK" {
		return errDetail(http.StatusForbidden, "ACCOUNT_SCOPE_REQUIRED")
	}
	return nil
}

func containsString(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Auth routes
// ---------------------------------------------------------------------------

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	body, raw, ae := decodeJSONObject(w, r)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	if ae := validateLoginBody(body, raw); ae != nil {
		writeAPIError(w, ae)
		return
	}
	if err := s.checkOrigin(r); err != nil {
		writeAPIError(w, err)
		return
	}
	username := body["username"].(string)
	password := body["password"].(string)
	now := s.deps.now().Unix()
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || host == "" {
		host = "unknown"
	}
	// The account's bucket is keyed by account and address together
	// (REQ-0035 review P3-10): failures from one address no longer lock the
	// account for everyone else; the address bucket still caps that address.
	buckets := loginBuckets(host, username)
	if err := s.deps.Store.ReserveLoginBudget(r.Context(), buckets, now); err != nil {
		if store.KindOf(err) == store.KindLoginThrottled {
			writeAPIError(w, &apiError{status: http.StatusTooManyRequests,
				message: "Too many login attempts. Please try again later.",
				detail:  "Too many login attempts. Please try again later.",
				headers: map[string]string{"Retry-After": "900"}})
			return
		}
		writeAPIError(w, errDetail(http.StatusInternalServerError, err.Error()))
		return
	}
	row, err := s.deps.Store.PrincipalByKey(r.Context(), username)
	valid := false
	verified := false
	var secret string
	if err == nil && row.IsHuman && row.Status == "ACTIVE" {
		if secret, err = s.deps.Store.PrincipalSecret(r.Context(), row.PrincipalID); err == nil {
			valid = mcproles.VerifyPHC(password, secret) == nil
			verified = true
		}
	}
	// An unknown, inactive or passwordless account still pays for one hash
	// check, so the answer's timing does not tell which accounts exist
	// (REQ-0035 review P3-10).
	if !verified {
		_ = mcproles.VerifyPHC(password, dummyPasswordHash())
	}
	if !valid || err != nil {
		_ = s.deps.Store.RecordLoginFailure(r.Context(), buckets, username, now)
		writeAPIError(w, errDetail(http.StatusUnauthorized, "Invalid username or password."))
		return
	}
	token := randomToken(40)
	csrf := store.TokenDigest("csrf:" + token)
	oldDigest := ""
	if old, err := r.Cookie(sessionCookie); err == nil && old.Value != "" {
		oldDigest = store.TokenDigest(old.Value)
	}
	session := store.AuthSession{
		SessionID: store.TokenDigest(token), PrincipalID: row.PrincipalID,
		CSRFHash: store.TokenDigest(csrf), CreatedAt: now, ExpiresAt: now + sessionSeconds,
	}
	if _, err := s.deps.Store.CompleteLogin(r.Context(), store.CompleteLoginCommand{
		PeerBucket: buckets[0], UserBucket: buckets[1], OldTokenDigest: oldDigest,
		Session: session, Event: store.AuthEvent{Event: "LOGIN_OK", PrincipalKey: row.PrincipalKey},
	}); err != nil {
		writeAPIError(w, errDetail(http.StatusInternalServerError, err.Error()))
		return
	}
	p, ok := principalFromRow(r.Context(), s.deps.Store, row, session.SessionID, "session")
	if !ok {
		writeAPIError(w, unauthorized())
		return
	}
	setLoginCookie(w, token)
	writeJSON(w, http.StatusOK, map[string]any{"principal": p.public(), "csrfToken": csrf})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	p := principalFromContext(r.Context())
	var csrf any
	if p.Method == "session" {
		if c, err := r.Cookie(sessionCookie); err == nil {
			csrf = store.TokenDigest("csrf:" + c.Value)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"principal": p.public(), "csrfToken": csrf})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	p := principalFromContext(r.Context())
	now := s.deps.now().Unix()
	if err := s.deps.Store.Logout(r.Context(), store.LogoutCommand{
		SessionDigest: p.SessionID, PrincipalKey: p.Row.PrincipalKey,
		CredentialID: p.Credential, IsSession: p.Method == "session", At: now,
	}); err != nil {
		writeAPIError(w, errDetail(http.StatusInternalServerError, err.Error()))
		return
	}
	clearSessionCookie(w)
	writeJSON(w, http.StatusOK, map[string]any{"status": "SIGNED_OUT"})
}

func (s *Server) handleAdminOverview(w http.ResponseWriter, r *http.Request) {
	p := principalFromContext(r.Context())
	if p.Position.PositionID != "ADMIN" {
		writeAPIError(w, errDetail(http.StatusForbidden, "ADMIN_REQUIRED"))
		return
	}
	ov, err := s.deps.Store.AdminOverview(r.Context(), s.deps.now().Unix())
	if err != nil {
		writeAPIError(w, errDetail(http.StatusInternalServerError, err.Error()))
		return
	}
	writeJSON(w, http.StatusOK, ov)
}

func principalFromContext(ctx context.Context) *Principal {
	p, _ := ctx.Value(principalKey{}).(*Principal)
	return p
}

func validateLoginBody(body map[string]any, raw map[string]json.RawMessage) *apiError {
	var details []any
	for _, key := range []string{"username", "password"} {
		val, present := body[key]
		if !present {
			details = append(details, validationEntry([]any{"body", key}, "Field required", "missing", body, nil))
			continue
		}
		str, ok := val.(string)
		if !ok {
			details = append(details, validationEntry([]any{"body", key}, "Input should be a valid string", "string_type", val, nil))
			continue
		}
		min, max := 1, 256
		if key == "username" {
			max = 80
		}
		if len([]rune(str)) < min {
			details = append(details, validationEntry([]any{"body", key}, "String should have at least 1 character", "string_too_short", str, map[string]any{"min_length": min}))
		} else if len([]rune(str)) > max {
			details = append(details, validationEntry([]any{"body", key}, "String should have at most "+itoa(max)+" characters", "string_too_long", str, map[string]any{"max_length": max}))
		}
	}
	for key := range raw {
		if key != "username" && key != "password" {
			details = append(details, validationEntry([]any{"body", key}, "Extra inputs are not permitted", "extra_forbidden", body[key], nil))
		}
	}
	if len(details) > 0 {
		return errValidation(details)
	}
	return nil
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

var (
	dummyHashOnce sync.Once
	dummyHash     string
)

// dummyPasswordHash is a real hash of a random value, verified when the
// account has none, so a failed login costs the same either way.
func dummyPasswordHash() string {
	dummyHashOnce.Do(func() {
		h, err := app.HashPassword(randomToken(24))
		if err == nil {
			dummyHash = h
		}
	})
	return dummyHash
}

// loginBuckets are the throttle buckets of one login attempt: the address,
// and the account at that address.
func loginBuckets(host, username string) [2]string {
	return [2]string{store.TokenDigest("ip:" + host), store.TokenDigest("user:" + username + "\x00ip:" + host)}
}
