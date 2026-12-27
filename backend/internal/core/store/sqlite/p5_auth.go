package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
)

// This file carries the P5 auth surface on SQLite: the login throttle of
// api_auth.login (two buckets, one transaction), the human session
// lifecycle, the operator provisioning of auth_cli.py and
// provision_principal, and the admin overview. Stamps are unix seconds
// (auth.py's Integer columns). The lookups carry NO policy — password
// verification, the ACTIVE and is_human checks, session expiry and CSRF
// live in internal/core/auth and internal/api; the store returns rows as
// stored.

// The login throttle's numbers are api_auth.login's, kept literal in the SQL
// below so each appears once: a 15-minute window (900 s), a budget of 20
// failures per bucket, and a lock that starts at five failures.

// principalCols is the principals read list (booleans arrive as ints here).
var principalCols = strings.Join(store.PrincipalColumns, ", ")

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// insertAuthEventTx appends one auth_events row. An empty eventID takes the
// model's default uuid4; occurred_at is the caller's clock and must be set.
func insertAuthEventTx(tx *writeTx, ev store.AuthEvent, eventID string) error {
	if ev.OccurredAt == 0 {
		return fmt.Errorf("store: auth event %q: occurred_at is required (the store has no clock)", ev.Event)
	}
	var credentialID any
	if ev.CredentialID != "" {
		credentialID = ev.CredentialID
	}
	if _, err := tx.exec(`INSERT INTO auth_events (event_id, occurred_at, event,
		principal_key, credential_id, detail) VALUES (?, ?, ?, ?, ?, ?)`,
		eventID, ev.OccurredAt, ev.Event, ev.PrincipalKey, credentialID, ev.Detail); err != nil {
		return fmt.Errorf("sqlite: auth event insert: %w", err)
	}
	return nil
}

// authEventID is the event row's id: the caller's, or a generated uuid4.
func authEventID(ev store.AuthEvent) (string, error) {
	if ev.EventID != "" {
		return ev.EventID, nil
	}
	id, err := newUUID()
	if err != nil {
		return "", fmt.Errorf("sqlite: auth event id: %w", err)
	}
	return id, nil
}

func principalByKeyTx(tx *writeTx, principalKey string) (store.Principal, bool, error) {
	row := tx.queryRow(`SELECT `+principalCols+` FROM principals WHERE principal_key = ?`, principalKey)
	p, err := store.ScanPrincipal(row.Scan)
	if err == sql.ErrNoRows {
		return store.Principal{}, false, nil
	}
	if err != nil {
		return store.Principal{}, false, fmt.Errorf("sqlite: principal lookup: %w", err)
	}
	return p, true, nil
}

// ReserveLoginBudget is login's reservation: insert-if-absent both buckets,
// then per bucket the conditional UPDATE — a locked bucket, or one with 20
// failures inside its window, has no attempt left (result.rowcount != 1 →
// the reference's 429). BEGIN IMMEDIATE serializes concurrent first
// attempts, and the refusal rolls the whole reservation back, exactly as
// the reference's exception leaves its session uncommitted.
func (s *Store) ReserveLoginBudget(ctx context.Context, buckets [2]string, now int64) error {
	return withWrite(ctx, s, func(tx *writeTx) error {
		for _, bucket := range buckets {
			if _, err := tx.exec(`INSERT OR IGNORE INTO auth_throttles
				(bucket, failures, window_start, locked_until) VALUES (?, 0, ?, 0)`, bucket, now); err != nil {
				return fmt.Errorf("sqlite: throttle insert: %w", err)
			}
			// The reference's statement: stale := window_start <= now - 900;
			// UPDATE ... WHERE bucket = ? AND locked_until <= now
			// AND (failures < 20 OR stale) SET failures = CASE stale ...
			res, err := tx.exec(`UPDATE auth_throttles SET
				failures = CASE WHEN window_start <= ? - 900 THEN 1 ELSE failures + 1 END,
				window_start = CASE WHEN window_start <= ? - 900 THEN ? ELSE window_start END
				WHERE bucket = ? AND locked_until <= ?
				AND (failures < 20 OR window_start <= ? - 900)`,
				now, now, now, bucket, now, now)
			if err != nil {
				return fmt.Errorf("sqlite: throttle reserve: %w", err)
			}
			n, err := res.RowsAffected()
			if err != nil {
				return fmt.Errorf("sqlite: throttle reserve: %w", err)
			}
			if n != 1 {
				return store.ErrLoginThrottled
			}
		}
		return nil
	})
}

func (s *Store) PrincipalByKey(ctx context.Context, principalKey string) (store.Principal, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+principalCols+` FROM principals WHERE principal_key = ?`, principalKey)
	p, err := store.ScanPrincipal(row.Scan)
	if err == sql.ErrNoRows {
		return store.Principal{}, store.NotFound(store.KindPrincipalNotFound, "Principal '"+principalKey+"'")
	}
	if err != nil {
		return store.Principal{}, fmt.Errorf("sqlite: principal lookup: %w", err)
	}
	return p, nil
}

func (s *Store) PrincipalSecret(ctx context.Context, principalID string) (string, error) {
	var hash string
	err := s.db.QueryRowContext(ctx, `SELECT password_hash FROM principal_secrets
		WHERE principal_id = ?`, principalID).Scan(&hash)
	if err == sql.ErrNoRows {
		return "", store.NotFound(store.KindPrincipalSecretNotFound, "Principal secret '"+principalID+"'")
	}
	if err != nil {
		return "", fmt.Errorf("sqlite: principal secret lookup: %w", err)
	}
	return hash, nil
}

// RecordLoginFailure is login's failure path: once a bucket carries five
// failures its lock escalates — locked_until = now + min(900, 30 *
// 2**min(failures - 5, 5)) — then the LOGIN_FAIL event is appended.
func (s *Store) RecordLoginFailure(ctx context.Context, buckets [2]string, username string, now int64) error {
	eventID, err := authEventID(store.AuthEvent{})
	if err != nil {
		return err
	}
	return withWrite(ctx, s, func(tx *writeTx) error {
		for _, bucket := range buckets {
			if _, err := tx.exec(`UPDATE auth_throttles SET
				locked_until = ? + min(900, 30 * (1 << min(failures - 5, 5)))
				WHERE bucket = ? AND failures >= 5`, now, bucket); err != nil {
				return fmt.Errorf("sqlite: throttle lock: %w", err)
			}
		}
		return insertAuthEventTx(tx, store.AuthEvent{
			Event: "LOGIN_FAIL", PrincipalKey: username, OccurredAt: now}, eventID)
	})
}

// CompleteLogin is login's success path in one transaction: the peer budget
// gets one attempt back (never below zero), this account's bucket resets
// to 0/0, an optional rehash is stored, the presented session is revoked,
// and the new session is written with its LOGIN_OK event.
func (s *Store) CompleteLogin(ctx context.Context, cmd store.CompleteLoginCommand) (store.AuthSession, error) {
	session := cmd.Session
	ev := cmd.Event
	if ev.Event == "" {
		ev.Event = "LOGIN_OK"
	}
	if ev.CredentialID == "" {
		ev.CredentialID = session.SessionID
	}
	if ev.OccurredAt == 0 {
		ev.OccurredAt = session.CreatedAt
	}
	eventID, err := authEventID(ev)
	if err != nil {
		return store.AuthSession{}, err
	}
	err = withWrite(ctx, s, func(tx *writeTx) error {
		if _, err := tx.exec(`UPDATE auth_throttles SET
			failures = CASE WHEN failures > 0 THEN failures - 1 ELSE 0 END
			WHERE bucket = ?`, cmd.PeerBucket); err != nil {
			return fmt.Errorf("sqlite: throttle release: %w", err)
		}
		// Reset only this account's bucket: an attacker cannot reset a
		// shared IP budget by interleaving successful logins to another
		// account.
		if _, err := tx.exec(`UPDATE auth_throttles SET failures = 0, locked_until = 0
			WHERE bucket = ?`, cmd.UserBucket); err != nil {
			return fmt.Errorf("sqlite: throttle reset: %w", err)
		}
		if cmd.NewSecretHash != "" {
			if _, err := tx.exec(`UPDATE principal_secrets SET password_hash = ?
				WHERE principal_id = ?`, cmd.NewSecretHash, session.PrincipalID); err != nil {
				return fmt.Errorf("sqlite: secret rehash: %w", err)
			}
		}
		if cmd.OldTokenDigest != "" {
			if _, err := tx.exec(`UPDATE auth_sessions SET revoked_at = ?
				WHERE session_id = ?`, session.CreatedAt, cmd.OldTokenDigest); err != nil {
				return fmt.Errorf("sqlite: old session revoke: %w", err)
			}
		}
		var revokedAt any
		if session.RevokedAt != nil {
			revokedAt = *session.RevokedAt
		}
		if _, err := tx.exec(`INSERT INTO auth_sessions (session_id, principal_id, csrf_hash,
			created_at, expires_at, revoked_at) VALUES (?, ?, ?, ?, ?, ?)`,
			session.SessionID, session.PrincipalID, session.CSRFHash, session.CreatedAt,
			session.ExpiresAt, revokedAt); err != nil {
			return fmt.Errorf("sqlite: session insert: %w", err)
		}
		return insertAuthEventTx(tx, ev, eventID)
	})
	return session, err
}

func (s *Store) SessionByDigest(ctx context.Context, sessionDigest string) (store.AuthSession, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+strings.Join(store.AuthSessionColumns, ", ")+`
		FROM auth_sessions WHERE session_id = ?`, sessionDigest)
	sess, err := store.ScanAuthSession(row.Scan)
	if err == sql.ErrNoRows {
		return store.AuthSession{}, store.NotFound(store.KindSessionNotFound, "Session '"+sessionDigest+"'")
	}
	if err != nil {
		return store.AuthSession{}, fmt.Errorf("sqlite: session lookup: %w", err)
	}
	return sess, nil
}

func (s *Store) Logout(ctx context.Context, cmd store.LogoutCommand) error {
	eventID, err := authEventID(store.AuthEvent{})
	if err != nil {
		return err
	}
	return withWrite(ctx, s, func(tx *writeTx) error {
		if cmd.IsSession {
			if _, err := tx.exec(`UPDATE auth_sessions SET revoked_at = ? WHERE session_id = ?`,
				cmd.At, cmd.SessionDigest); err != nil {
				return fmt.Errorf("sqlite: logout revoke: %w", err)
			}
		}
		return insertAuthEventTx(tx, store.AuthEvent{
			Event: "LOGOUT", PrincipalKey: cmd.PrincipalKey, CredentialID: cmd.CredentialID,
			OccurredAt: cmd.At}, eventID)
	})
}

func (s *Store) AppendAuthEvent(ctx context.Context, ev store.AuthEvent) error {
	eventID, err := authEventID(ev)
	if err != nil {
		return err
	}
	return withWrite(ctx, s, func(tx *writeTx) error {
		return insertAuthEventTx(tx, ev, eventID)
	})
}

func (s *Store) AdminOverview(ctx context.Context, now int64) (store.AdminOverview, error) {
	out := store.AdminOverview{
		Principals:  []store.AdminPrincipal{},
		Events:      []store.AdminEvent{},
		Credentials: []store.AdminCredential{},
		Sessions:    []store.AdminSession{},
	}
	rows, err := s.db.QueryContext(ctx, `SELECT principal_key, display_name, position_id,
		is_human, status FROM principals ORDER BY principal_key`)
	if err != nil {
		return store.AdminOverview{}, fmt.Errorf("sqlite: overview principals: %w", err)
	}
	for rows.Next() {
		var p store.AdminPrincipal
		var isHuman int
		if err := rows.Scan(&p.PrincipalKey, &p.DisplayName, &p.PositionID, &isHuman, &p.Status); err != nil {
			rows.Close()
			return store.AdminOverview{}, fmt.Errorf("sqlite: overview principals: %w", err)
		}
		p.IsHuman = isHuman != 0
		out.Principals = append(out.Principals, p)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return store.AdminOverview{}, fmt.Errorf("sqlite: overview principals: %w", err)
	}
	rows.Close()

	// The reference orders by occurred_at only; ties keep the database's
	// order, exactly as the reference's query does.
	rows, err = s.db.QueryContext(ctx, `SELECT `+strings.Join(store.AuthEventColumns, ", ")+`
		FROM auth_events ORDER BY occurred_at DESC, rowid DESC LIMIT 100`)
	if err != nil {
		return store.AdminOverview{}, fmt.Errorf("sqlite: overview events: %w", err)
	}
	for rows.Next() {
		e, err := store.ScanAuthEvent(rows.Scan)
		if err != nil {
			rows.Close()
			return store.AdminOverview{}, err
		}
		out.Events = append(out.Events, store.AdminEvent{
			EventID: e.EventID, Timestamp: e.OccurredAt, Event: e.Event,
			PrincipalKey: e.PrincipalKey, Detail: e.Detail})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return store.AdminOverview{}, fmt.Errorf("sqlite: overview events: %w", err)
	}
	rows.Close()

	rows, err = s.db.QueryContext(ctx, `SELECT credential_id, principal_id, token_prefix, token_hash,
		issued_at, expires_at, last_used_at, revoked_at FROM api_credentials`)
	if err != nil {
		return store.AdminOverview{}, fmt.Errorf("sqlite: overview credentials: %w", err)
	}
	for rows.Next() {
		c, err := store.ScanApiCredential(rows.Scan)
		if err != nil {
			rows.Close()
			return store.AdminOverview{}, err
		}
		out.Credentials = append(out.Credentials, store.AdminCredential{
			CredentialID: c.CredentialID, PrincipalID: c.PrincipalID, Prefix: c.TokenPrefix,
			ExpiresAt: c.ExpiresAt, RevokedAt: c.RevokedAt, LastUsedAt: c.LastUsedAt})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return store.AdminOverview{}, fmt.Errorf("sqlite: overview credentials: %w", err)
	}
	rows.Close()

	rows, err = s.db.QueryContext(ctx, `SELECT session_id, principal_id, expires_at
		FROM auth_sessions WHERE revoked_at IS NULL AND expires_at > ?`, now)
	if err != nil {
		return store.AdminOverview{}, fmt.Errorf("sqlite: overview sessions: %w", err)
	}
	for rows.Next() {
		var sess store.AdminSession
		if err := rows.Scan(&sess.SessionID, &sess.PrincipalID, &sess.ExpiresAt); err != nil {
			rows.Close()
			return store.AdminOverview{}, fmt.Errorf("sqlite: overview sessions: %w", err)
		}
		out.Sessions = append(out.Sessions, sess)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return store.AdminOverview{}, fmt.Errorf("sqlite: overview sessions: %w", err)
	}
	return out, rows.Close()
}

// ProvisionPrincipal mirrors provision_principal: an existing identity keeps
// its id and row (a position or kind change, or a second password, is
// PROVISION_CONFLICT — "provisioning cannot silently change a seed's
// position or kind"); a new one is created ACTIVE with is_human derived from
// the password's presence, exactly as the reference derives it.
func (s *Store) ProvisionPrincipal(ctx context.Context, cmd store.ProvisionPrincipalCommand) (string, error) {
	p := cmd.Principal
	hasPassword := cmd.PasswordHash != ""
	var id string
	err := withWrite(ctx, s, func(tx *writeTx) error {
		existing, ok, err := principalByKeyTx(tx, p.PrincipalKey)
		if err != nil {
			return err
		}
		if ok {
			if existing.PositionID != p.PositionID || existing.IsHuman != hasPassword {
				return &store.Error{Kind: store.KindProvisionConflict,
					Message: "Existing identity has a different position or kind. Use a new key."}
			}
			var one int
			err := tx.queryRow(`SELECT 1 FROM principal_secrets WHERE principal_id = ?`, existing.PrincipalID).Scan(&one)
			if err == nil {
				return &store.Error{Kind: store.KindProvisionConflict,
					Message: "Identity already has a password; use reset-password."}
			}
			if err != sql.ErrNoRows {
				return fmt.Errorf("sqlite: principal secret lookup: %w", err)
			}
			id = existing.PrincipalID
		} else {
			if p.CreatedAt == 0 {
				return fmt.Errorf("store: ProvisionPrincipal: Principal.CreatedAt is required for a new identity (the store has no clock)")
			}
			id = p.PrincipalID
			if id == "" {
				generated, err := newUUID()
				if err != nil {
					return fmt.Errorf("sqlite: principal id: %w", err)
				}
				id = generated
			}
			status := p.Status
			if status == "" {
				status = "ACTIVE"
			}
			maxAuto := p.MaxAutoApproveFuncAmount
			if maxAuto == "" {
				maxAuto = "0.0000"
			}
			threshold := p.MinConfidenceThreshold
			if threshold == "" {
				threshold = "0.9000"
			}
			if _, err := tx.exec(`INSERT INTO principals (principal_id, principal_key, display_name,
				position_id, is_human, status, max_auto_approve_func_amount,
				min_confidence_threshold, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				id, p.PrincipalKey, p.DisplayName, p.PositionID, boolInt(hasPassword),
				status, maxAuto, threshold, p.CreatedAt); err != nil {
				return fmt.Errorf("sqlite: principal insert: %w", err)
			}
		}
		if hasPassword {
			if _, err := tx.exec(`INSERT INTO principal_secrets (principal_id, password_hash)
				VALUES (?, ?)`, id, cmd.PasswordHash); err != nil {
				return fmt.Errorf("sqlite: principal secret insert: %w", err)
			}
		}
		// The event's id is a generated uuid4 (the reference's model default),
		// as for every auth event: a fixed one would collide on the second
		// provisioning.
		eventID, err := authEventID(store.AuthEvent{})
		if err != nil {
			return err
		}
		return insertAuthEventTx(tx, store.AuthEvent{
			Event: "PRINCIPAL_PROVISIONED", PrincipalKey: p.PrincipalKey, Detail: cmd.EventDetail,
			OccurredAt: p.CreatedAt}, eventID)
	})
	return id, err
}

func (s *Store) InsertCredential(ctx context.Context, cred store.ApiCredential, ev store.AuthEvent) error {
	eventID, err := authEventID(ev)
	if err != nil {
		return err
	}
	return withWrite(ctx, s, func(tx *writeTx) error {
		if _, err := tx.exec(`INSERT INTO api_credentials (credential_id, principal_id,
			token_prefix, token_hash, issued_at, expires_at, last_used_at, revoked_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			cred.CredentialID, cred.PrincipalID, cred.TokenPrefix, cred.TokenHash,
			cred.IssuedAt, cred.ExpiresAt, cred.LastUsedAt, cred.RevokedAt); err != nil {
			return fmt.Errorf("sqlite: credential insert: %w", err)
		}
		return insertAuthEventTx(tx, ev, eventID)
	})
}

func (s *Store) RevokeCredential(ctx context.Context, credentialID string, ev store.AuthEvent) error {
	eventID, err := authEventID(ev)
	if err != nil {
		return err
	}
	return withWrite(ctx, s, func(tx *writeTx) error {
		res, err := tx.exec(`UPDATE api_credentials SET revoked_at = ? WHERE credential_id = ?`,
			ev.OccurredAt, credentialID)
		if err != nil {
			return fmt.Errorf("sqlite: credential revoke: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("sqlite: credential revoke: %w", err)
		}
		if n != 1 {
			return store.NotFound(store.KindCredentialNotFound, "Credential '"+credentialID+"'")
		}
		return insertAuthEventTx(tx, ev, eventID)
	})
}

func (s *Store) SetPrincipalStatus(ctx context.Context, principalID, status string) error {
	return withWrite(ctx, s, func(tx *writeTx) error {
		res, err := tx.exec(`UPDATE principals SET status = ? WHERE principal_id = ?`, status, principalID)
		if err != nil {
			return fmt.Errorf("sqlite: principal status: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("sqlite: principal status: %w", err)
		}
		if n != 1 {
			return store.NotFound(store.KindPrincipalNotFound, "Principal '"+principalID+"'")
		}
		return nil
	})
}

func (s *Store) ResetPrincipalSecret(ctx context.Context, principalID, newHash string) error {
	return withWrite(ctx, s, func(tx *writeTx) error { return resetSecretTx(tx, principalID, newHash) })
}

func resetSecretTx(tx *writeTx, principalID, newHash string) error {
	res, err := tx.exec(`UPDATE principal_secrets SET password_hash = ? WHERE principal_id = ?`,
		newHash, principalID)
	if err != nil {
		return fmt.Errorf("sqlite: secret reset: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("sqlite: secret reset: %w", err)
	}
	if n != 1 {
		// The reference looks the principal up first ("Unknown principal
		// key."), then its secret ("Account has no password; use
		// create-user for initial enrollment.").
		var one int
		if err := tx.queryRow(`SELECT 1 FROM principals WHERE principal_id = ?`, principalID).Scan(&one); err != nil {
			if err == sql.ErrNoRows {
				return store.NotFound(store.KindPrincipalNotFound, "Principal '"+principalID+"'")
			}
			return fmt.Errorf("sqlite: principal lookup: %w", err)
		}
		return store.NotFound(store.KindPrincipalSecretNotFound, "Principal secret '"+principalID+"'")
	}
	return nil
}

// TerminateSessions is auth_cli's session revocation: every session of the
// principal is stamped, exactly as the reference's unconditional UPDATE.
func (s *Store) TerminateSessions(ctx context.Context, principalID string, now int64) error {
	return withWrite(ctx, s, func(tx *writeTx) error { return terminateSessionsTx(tx, principalID, now) })
}

func terminateSessionsTx(tx *writeTx, principalID string, now int64) error {
	if _, err := tx.exec(`UPDATE auth_sessions SET revoked_at = ? WHERE principal_id = ?`,
		now, principalID); err != nil {
		return fmt.Errorf("sqlite: terminate sessions: %w", err)
	}
	return nil
}

// SeedPrincipals is seed_principals: insert-if-absent by principal_key, one
// transaction for the whole set. The conflict target is principal_key only —
// a duplicate principal_id still raises, as the reference's flush would.
func (s *Store) SeedPrincipals(ctx context.Context, rows []store.Principal) error {
	return withWrite(ctx, s, func(tx *writeTx) error {
		for _, p := range rows {
			if p.CreatedAt == 0 {
				return fmt.Errorf("store: SeedPrincipals: principal %q: CreatedAt is required (the store has no clock)", p.PrincipalKey)
			}
			if _, err := tx.exec(`INSERT INTO principals (principal_id, principal_key, display_name,
				position_id, is_human, status, max_auto_approve_func_amount,
				min_confidence_threshold, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT (principal_key) DO NOTHING`,
				p.PrincipalID, p.PrincipalKey, p.DisplayName, p.PositionID, boolInt(p.IsHuman),
				p.Status, p.MaxAutoApproveFuncAmount, p.MinConfidenceThreshold, p.CreatedAt); err != nil {
				return fmt.Errorf("sqlite: seed principal %q: %w", p.PrincipalKey, err)
			}
		}
		return nil
	})
}

func (s *Store) Principals(ctx context.Context) ([]store.Principal, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+principalCols+` FROM principals ORDER BY principal_key`)
	if err != nil {
		return nil, fmt.Errorf("sqlite: principals: %w", err)
	}
	defer rows.Close()
	out := []store.Principal{}
	for rows.Next() {
		p, err := store.ScanPrincipal(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ResetPassword changes a password, revokes the principal's sessions and
// records the audit event in one transaction (REQ-0035 review P2-28): the
// three writes commit or roll back together.
func (s *Store) ResetPassword(ctx context.Context, cmd store.ResetPasswordCommand) error {
	eventID, err := authEventID(cmd.Event)
	if err != nil {
		return err
	}
	return withWrite(ctx, s, func(tx *writeTx) error {
		if err := resetSecretTx(tx, cmd.PrincipalID, cmd.PasswordHash); err != nil {
			return err
		}
		if err := terminateSessionsTx(tx, cmd.PrincipalID, cmd.At); err != nil {
			return err
		}
		return insertAuthEventTx(tx, cmd.Event, eventID)
	})
}
