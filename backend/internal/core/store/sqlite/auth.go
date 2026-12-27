package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
)

// This file carries the P4 seam additions on SQLite: the exceptions_log
// human queue (the reference's repo.save_exception/get_exceptions/
// resolve_exception), the legacy trial_balance_accounts read the frozen
// MCP surface serves, and the read-only auth rows (principals,
// api_credentials) the credential wall resolves. Writes open one BEGIN
// IMMEDIATE transaction each; reads are plain queries; the auth lookups
// carry NO policy — expiry, revocation and the human-refusal live in
// internal/mcproles.

// ---------------------------------------------------------------------------
// Exceptions (exceptions_log)
// ---------------------------------------------------------------------------

func (s *Store) RaiseException(ctx context.Context, cmd store.RaiseExceptionCommand) (store.Exception, error) {
	created, err := toTS(cmd.At)
	if err != nil {
		return store.Exception{}, fmt.Errorf("sqlite: exception created_at: %w", err)
	}
	rec := cmd.Record
	if rec.Status == "" {
		rec.Status = "OPEN"
	}
	// The replay answer leaves the transaction committed, so the call's
	// audit row is kept.
	var replay *store.ReplayedCommand
	err = withWrite(ctx, s, func(tx *writeTx) error {
		if err := appendAuditTx(tx, cmd.Audit); err != nil {
			return err
		}
		if cmd.Receipt != nil {
			stored, replayed, err := putReceiptTx(tx, cmd.Receipt, cmd.At)
			if err != nil {
				return err
			}
			if replayed {
				replay = &store.ReplayedCommand{Outcome: stored}
				return nil
			}
		}
		var journalID any
		if rec.JournalID != nil {
			journalID = *rec.JournalID
		}
		_, err := tx.exec(`INSERT INTO exceptions_log (exception_id, entity_code,
			journal_id, subject, detail, raised_by_principal_key, raised_by_position,
			status, resolved_by_principal_key, resolution_note, created_at, resolved_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, NULL, NULL, ?, NULL)`,
			rec.ExceptionID, rec.EntityCode, journalID, rec.Subject, rec.Detail,
			rec.RaisedByPrincipalKey, rec.RaisedByPosition, rec.Status, created)
		if err != nil {
			return fmt.Errorf("sqlite: exception insert: %w", err)
		}
		return nil
	})
	if err != nil {
		return store.Exception{}, err
	}
	if replay != nil {
		return store.Exception{}, replay
	}
	rec.CreatedAt = cmd.At
	return rec, nil
}

func (s *Store) ListExceptions(ctx context.Context, q store.ExceptionsQuery) ([]store.Exception, error) {
	sqlStr := `SELECT ` + strings.Join(store.ExceptionColumns, ", ") + ` FROM exceptions_log`
	var conds []string
	var args []any
	if q.EntityCode != "" {
		conds = append(conds, "entity_code = ?")
		args = append(args, q.EntityCode)
	}
	if q.Status != "" {
		conds = append(conds, "status = ?")
		args = append(args, q.Status)
	}
	if len(conds) > 0 {
		sqlStr += " WHERE " + strings.Join(conds, " AND ")
	}
	// get_exceptions orders newest first.
	sqlStr += " ORDER BY created_at DESC"
	rows, err := s.db.QueryContext(ctx, sqlStr, args...)
	if err != nil {
		return nil, fmt.Errorf("sqlite: exceptions query: %w", err)
	}
	defer rows.Close()
	out := []store.Exception{}
	for rows.Next() {
		e, err := store.ScanException(rows.Scan, renderTS)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) ResolveException(ctx context.Context, cmd store.ResolveExceptionCommand) (store.Exception, bool, error) {
	resolvedAt, err := toTS(cmd.At)
	if err != nil {
		return store.Exception{}, false, fmt.Errorf("sqlite: exception resolved_at: %w", err)
	}
	var out store.Exception
	found := false
	err = withWrite(ctx, s, func(tx *writeTx) error {
		res, err := tx.exec(`UPDATE exceptions_log SET status = 'RESOLVED',
			resolved_by_principal_key = ?, resolution_note = ?, resolved_at = ?
			WHERE exception_id = ? AND status = 'OPEN'`, cmd.ResolvedByPrincipalKey, cmd.Note, resolvedAt, cmd.ExceptionID)
		if err != nil {
			return fmt.Errorf("sqlite: exception resolve: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("sqlite: exception resolve: %w", err)
		}
		if n == 0 {
			return nil // the reference's resolve_exception returns False
		}
		// The audit row commits only with a resolve that happened, so a miss
		// leaves the REFUSED row alone.
		if err := appendAuditTx(tx, cmd.Audit); err != nil {
			return err
		}
		found = true
		e, err := store.ScanException(tx.queryRow(`SELECT `+strings.Join(store.ExceptionColumns, ", ")+`
			FROM exceptions_log WHERE exception_id = ?`, cmd.ExceptionID).Scan, renderTS)
		if err != nil {
			return err
		}
		out = e
		return nil
	})
	if err != nil {
		return store.Exception{}, false, err
	}
	return out, found, nil
}

// ---------------------------------------------------------------------------
// Trial balance rows (trial_balance_accounts)
// ---------------------------------------------------------------------------

func (s *Store) TrialBalance(ctx context.Context, entityCode string) ([]store.TrialBalanceRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+strings.Join(store.TrialBalanceColumns, ", ")+`
		FROM trial_balance_accounts WHERE entity_code = ? ORDER BY account_code`, entityCode)
	if err != nil {
		return nil, fmt.Errorf("sqlite: trial balance: %w", err)
	}
	defer rows.Close()
	out := []store.TrialBalanceRow{}
	for rows.Next() {
		r, err := store.ScanTrialBalance(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------
// Auth surface (principals, api_credentials) — read-only for the wall
// ---------------------------------------------------------------------------

// ResolveApiCredential mirrors resolve_api_key's lookup: one row by the
// sha256 hex of the token, nothing else (the reference's SELECT ... WHERE
// token_hash == digest(token)). Unknown tokens are the seam's not-found
// form; every accept/refuse decision downstream is policy.
func (s *Store) ResolveApiCredential(ctx context.Context, token string) (store.ApiCredential, error) {
	row := s.db.QueryRowContext(ctx, `SELECT credential_id, principal_id, token_prefix,
		token_hash, issued_at, expires_at, last_used_at, revoked_at
		FROM api_credentials WHERE token_hash = ?`, store.TokenDigest(token))
	c, err := store.ScanApiCredential(row.Scan)
	if err == sql.ErrNoRows {
		return store.ApiCredential{}, store.NotFound("CREDENTIAL_NOT_FOUND", "Credential")
	}
	if err != nil {
		return store.ApiCredential{}, fmt.Errorf("sqlite: credential lookup: %w", err)
	}
	return c, nil
}

// TouchApiCredential records last_used_at after the policy accepts (the
// reference sets credential.last_used_at = now and commits only on a
// resolved, non-human principal). A credential that vanished in the
// meantime is not an error — the lookup refused already.
func (s *Store) TouchApiCredential(ctx context.Context, credentialID string, at string) error {
	return withWrite(ctx, s, func(tx *writeTx) error {
		if _, err := tx.exec(`UPDATE api_credentials SET last_used_at = ?
			WHERE credential_id = ?`, unixSecondsOf(at), credentialID); err != nil {
			return fmt.Errorf("sqlite: credential touch: %w", err)
		}
		return nil
	})
}

// unixSecondsOf renders an ISO timestamp as the auth tables' unix-second
// stamp (auth.py's int(time.time()) form).
func unixSecondsOf(iso string) int64 {
	t, err := store.ParseISOTime(iso)
	if err != nil {
		return 0
	}
	return t.Unix()
}

func (s *Store) PrincipalByPrincipalID(ctx context.Context, principalID string) (store.Principal, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+strings.Join(store.PrincipalColumns, ", ")+`
		FROM principals WHERE principal_id = ?`, principalID)
	p, err := store.ScanPrincipal(row.Scan)
	if err == sql.ErrNoRows {
		return store.Principal{}, store.NotFound("PRINCIPAL_NOT_FOUND", "Principal")
	}
	if err != nil {
		return store.Principal{}, fmt.Errorf("sqlite: principal lookup: %w", err)
	}
	return p, nil
}
