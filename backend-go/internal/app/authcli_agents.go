package app

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"unicode/utf8"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/domain/positions"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/store"
)

// The rest of the reference's backend/app/auth_cli.py, ported at the P6
// cutover so a Go-only install can connect and govern agents: create-agent,
// issue-key, revoke-key, suspend and terminate-sessions. The refusal texts
// are the reference's.

// humanOnlyPositions mirrors provision_principal's "This position requires a
// human login" set.
var humanOnlyPositions = map[string]bool{"ADMIN": true, "FOUNDER_DIRECTOR": true, "CPA_ADVISOR": true}

// CreateAgent is auth_cli create-agent: an agent principal with no password
// and no key yet.
func CreateAgent(ctx context.Context, st store.Store, key, name, positionID string, now int64) (string, error) {
	if name == "" {
		name = key
	}
	if _, ok := positions.POSITIONS[positionID]; !ok || key == "" ||
		utf8.RuneCountInString(key) > 80 || utf8.RuneCountInString(name) > 160 {
		return "", refuse("Use a valid principal key and position.")
	}
	if humanOnlyPositions[positionID] {
		return "", refuse("This position requires a human login.")
	}
	id, err := ProvisionPrincipal(ctx, st, key, name, positionID, "", now)
	if store.KindOf(err) == store.KindProvisionConflict {
		return "", refuse("Existing identity has a different position or kind. Use a new key.")
	}
	return id, err
}

// NewAgentToken is issue_key's token: "aas1." + secrets.token_urlsafe(40).
func NewAgentToken() (string, error) {
	b := make([]byte, 40)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "aas1." + base64.RawURLEncoding.EncodeToString(b), nil
}

// IssueKey is auth_cli issue-key: a new aas1. key for an active agent,
// valid 1–90 days. Only its hash and display prefix are stored; the caller
// shows the token once.
func IssueKey(ctx context.Context, st store.Store, key string, days int, now int64) (credentialID, token string, err error) {
	if days < 1 || days > 90 {
		return "", "", refuse("Credential lifetime must be 1–90 days.")
	}
	p, err := st.PrincipalByKey(ctx, key)
	if store.KindOf(err) == store.KindPrincipalNotFound || (err == nil && (p.IsHuman || p.Status != "ACTIVE")) {
		return "", "", refuse("An active agent principal is required.")
	}
	if err != nil {
		return "", "", err
	}
	token, err = NewAgentToken()
	if err != nil {
		return "", "", err
	}
	credentialID, err = IssueCredential(ctx, st, key, token, now, days, nil)
	if err != nil {
		return "", "", err
	}
	return credentialID, token, nil
}

// RevokeKey is auth_cli revoke-key: by credential ID, never by raw key.
func RevokeKey(ctx context.Context, st store.Store, credentialID, reason string, now int64) error {
	if reason == "" {
		return refuse("A reason is required.")
	}
	err := st.RevokeCredential(ctx, credentialID, store.AuthEvent{
		Event: "TOKEN_REVOKED", PrincipalKey: "local-operator", CredentialID: credentialID,
		Detail: reason, OccurredAt: now,
	})
	if store.KindOf(err) == "CREDENTIAL_NOT_FOUND" {
		return refuse("Unknown credential ID.")
	}
	return err
}

// Suspend is auth_cli suspend: the principal's status becomes SUSPENDED,
// which refuses its sessions and keys on the next request; its sessions are
// revoked too, as the reference does.
func Suspend(ctx context.Context, st store.Store, key, reason string, now int64) error {
	return principalAction(ctx, st, key, reason, now, "PRINCIPAL_SUSPENDED", func(p store.Principal) error {
		return st.SetPrincipalStatus(ctx, p.PrincipalID, "SUSPENDED")
	})
}

// TerminateSessions is auth_cli terminate-sessions: every session of the
// principal is revoked; the account stays active.
func TerminateSessions(ctx context.Context, st store.Store, key, reason string, now int64) error {
	return principalAction(ctx, st, key, reason, now, "SESSIONS_TERMINATED", nil)
}

func principalAction(ctx context.Context, st store.Store, key, reason string, now int64, event string, change func(store.Principal) error) error {
	if reason == "" {
		return refuse("A reason is required.")
	}
	p, err := st.PrincipalByKey(ctx, key)
	if store.KindOf(err) == store.KindPrincipalNotFound {
		return refuse("Unknown principal key.")
	}
	if err != nil {
		return err
	}
	if change != nil {
		if err := change(p); err != nil {
			return err
		}
	}
	if err := st.TerminateSessions(ctx, p.PrincipalID, now); err != nil {
		return err
	}
	return st.AppendAuthEvent(ctx, store.AuthEvent{
		Event: event, PrincipalKey: key, Detail: reason, OccurredAt: now,
	})
}
