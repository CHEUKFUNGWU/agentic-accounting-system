package app

import (
	"context"
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/domain/positions"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/store"
)

// This file is the Go half of the reference's backend/app/auth_cli.py
// password paths: local, trusted-operator enrollment of a human login
// (create-user) and its reset (reset-password). A fresh install seeds its
// human principals without a secret, so create-user is how the first
// password is issued. Passwords never travel on the command line; the
// cmd/aasd "auth" subcommand reads them from the terminal.

// ErrOperatorInput is the class of every refusal below: the operator typed
// something the reference's auth_cli also refuses. Callers print the message.
var ErrOperatorInput = errors.New("operator input refused")

func refuse(msg string) error { return fmt.Errorf("%w: %s", ErrOperatorInput, msg) }

// validPassword is provision_principal's 12–256 character rule (Python len
// counts code points, so runes here).
func validPassword(password string) error {
	if n := utf8.RuneCountInString(password); n < 12 || n > 256 {
		return refuse("Passwords must contain 12–256 characters.")
	}
	return nil
}

// CreateUser is auth_cli create-user: it gives a human principal its first
// password. A seeded human with no secret keeps its id and position; a new
// key creates the human. An identity that already has a password, or whose
// position or kind differs, is refused by the store (PROVISION_CONFLICT).
// name "" defaults to the key, as `args.name or args.key` does.
func CreateUser(ctx context.Context, st store.Store, key, name, positionID, password string, now int64) (string, error) {
	if name == "" {
		name = key
	}
	if _, ok := positions.POSITIONS[positionID]; !ok || key == "" ||
		utf8.RuneCountInString(key) > 80 || utf8.RuneCountInString(name) > 160 {
		return "", refuse("Use a valid principal key and position.")
	}
	if err := validPassword(password); err != nil {
		return "", err
	}
	id, err := ProvisionPrincipal(ctx, st, key, name, positionID, password, now)
	if store.KindOf(err) == store.KindProvisionConflict {
		var se *store.Error
		if errors.As(err, &se) {
			return "", refuse(se.Message)
		}
	}
	return id, err
}

// ResetPassword is auth_cli reset-password: a human with an existing password
// gets a new one, every session of the principal is revoked, and a
// PASSWORD_RESET auth event carries the operator's reason.
func ResetPassword(ctx context.Context, st store.Store, key, reason, password string, now int64) error {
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
	if !p.IsHuman {
		return refuse("Only human accounts have passwords.")
	}
	if err := validPassword(password); err != nil {
		return err
	}
	hash, err := HashPassword(password)
	if err != nil {
		return err
	}
	err = st.ResetPrincipalSecret(ctx, p.PrincipalID, hash)
	if store.KindOf(err) == store.KindPrincipalSecretNotFound {
		return refuse("Account has no password; use create-user for initial enrollment.")
	}
	if err != nil {
		return err
	}
	if err := st.TerminateSessions(ctx, p.PrincipalID, now); err != nil {
		return fmt.Errorf("password changed, but revoking sessions failed (rerun terminate after fixing the store): %w", err)
	}
	if err := st.AppendAuthEvent(ctx, store.AuthEvent{
		Event: "PASSWORD_RESET", PrincipalKey: key, Detail: reason, OccurredAt: now,
	}); err != nil {
		return fmt.Errorf("password changed and sessions revoked, but the audit event failed: %w", err)
	}
	return nil
}
