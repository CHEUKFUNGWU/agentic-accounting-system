package mcpserver

import (
	"context"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/domain/positions"
)

// Session mirrors mcp_roles.PositionSession: the identity resolved from the
// bearer credential on the connection. Identity never arrives as a request
// argument — every tool reads its session from the context the wall (P4
// mcproles) put there.
//
// The reference's dataclass carries the token it resolved from; the Go
// session drops it (the reference always stores "" there — resolve_token
// constructs PositionSession(token="...")), keeping only the fields the
// tools and the audit row read.
type Session struct {
	// Position is the principal's position as the ROW says it
	// (auth.resolve_api_key replaces the catalog's is_human with the
	// principal row's value before the wall ever sees it).
	Position positions.Position
	// PrincipalKey is the stable identity key ("ap-clerk-01").
	PrincipalKey string
	// PrincipalID is the row's UUID string.
	PrincipalID string
	// CredentialID is the api_credentials row that carried the call.
	CredentialID string
}

// Label renders the position titles the reference surfaces
// (PositionSession.label: "出納 / Cashier").
func (s Session) Label() string {
	return s.Position.TitleZh + " / " + s.Position.TitleEn
}

// sessionKey carries the resolved session through a request's context.
type sessionKey struct{}

// WithSession returns a context carrying the resolved session (the wall
// sets it for the duration of one request — the reference's ContextVar).
func WithSession(ctx context.Context, sess Session) context.Context {
	return context.WithValue(ctx, sessionKey{}, sess)
}

// ErrNoSession is current_session's refusal: an unauthenticated call inside
// a tool. The wall refuses such connections before they reach a tool; this
// error exists so a mis-wired surface fails loudly instead of acting on no
// identity (mcp_roles.current_session: "UNAUTHENTICATED: ...").
func ErrNoSession() *ToolError {
	return &ToolError{
		Code:    "UNAUTHENTICATED",
		Message: "這個呼叫沒有可解析的身份憑證（Authorization: Bearer <token>）。",
	}
}

// CurrentSession returns the session the wall put on the context, or the
// reference's current_session refusal when none is there.
func CurrentSession(ctx context.Context) (Session, error) {
	sess, ok := ctx.Value(sessionKey{}).(Session)
	if !ok {
		return Session{}, ErrNoSession()
	}
	return sess, nil
}
