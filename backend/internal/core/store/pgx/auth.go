package pgx

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
)

// The P4 seam additions on PostgreSQL (same split as the SQLite dialect):
// the exceptions_log human queue, the legacy trial_balance_accounts read,
// and the read-only auth rows. Writes open one transaction each; the auth
// lookups carry NO policy — expiry, revocation and the human-refusal live
// in internal/mcproles. Booleans cross as int casts so the shared scans
// read them like the SQLite rows.

// exceptionSelect is the exceptions_log read list with the timestamps cast.
func exceptionSelect() string {
	cols := make([]string, 0, len(store.ExceptionColumns))
	for _, c := range store.ExceptionColumns {
		if c == "created_at" || c == "resolved_at" {
			cols = append(cols, c+"::text")
		} else {
			cols = append(cols, c)
		}
	}
	return strings.Join(cols, ", ")
}

func (s *Store) RaiseException(ctx context.Context, cmd store.RaiseExceptionCommand) (store.Exception, error) {
	created, err := toTS(cmd.At)
	if err != nil {
		return store.Exception{}, fmt.Errorf("pgx: exception created_at: %w", err)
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
			return fmt.Errorf("pgx: exception insert: %w", err)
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
	sqlStr := `SELECT ` + exceptionSelect() + ` FROM exceptions_log`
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
	rows, err := s.db.QueryContext(ctx, pgq(sqlStr), args...)
	if err != nil {
		return nil, fmt.Errorf("pgx: exceptions query: %w", err)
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
		return store.Exception{}, false, fmt.Errorf("pgx: exception resolved_at: %w", err)
	}
	var out store.Exception
	found := false
	err = withWrite(ctx, s, func(tx *writeTx) error {
		res, err := tx.exec(`UPDATE exceptions_log SET status = 'RESOLVED',
			resolved_by_principal_key = ?, resolution_note = ?, resolved_at = ?
			WHERE exception_id = ? AND status = 'OPEN'`, cmd.ResolvedByPrincipalKey, cmd.Note, resolvedAt, cmd.ExceptionID)
		if err != nil {
			return fmt.Errorf("pgx: exception resolve: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("pgx: exception resolve: %w", err)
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
		e, err := store.ScanException(tx.queryRow(`SELECT `+exceptionSelect()+`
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

func (s *Store) TrialBalance(ctx context.Context, entityCode string) ([]store.TrialBalanceRow, error) {
	rows, err := s.db.QueryContext(ctx, pgq(`SELECT `+strings.Join(store.TrialBalanceColumns, ", ")+`
		FROM trial_balance_accounts WHERE entity_code = ? ORDER BY account_code`), entityCode)
	if err != nil {
		return nil, fmt.Errorf("pgx: trial balance: %w", err)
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

// principalSelect casts the boolean so the shared scan reads it like the
// SQLite rows.
const principalSelect = `principal_id, principal_key, display_name, position_id,
	CAST(is_human AS INT) AS is_human, status, max_auto_approve_func_amount,
	min_confidence_threshold, created_at`

// ResolveApiCredential mirrors resolve_api_key's lookup: one row by the
// sha256 hex of the token, nothing else.
func (s *Store) ResolveApiCredential(ctx context.Context, token string) (store.ApiCredential, error) {
	row := s.db.QueryRowContext(ctx, pgq(`SELECT credential_id, principal_id, token_prefix,
		token_hash, issued_at, expires_at, last_used_at, revoked_at
		FROM api_credentials WHERE token_hash = ?`), store.TokenDigest(token))
	c, err := store.ScanApiCredential(row.Scan)
	if err == sql.ErrNoRows {
		return store.ApiCredential{}, store.NotFound("CREDENTIAL_NOT_FOUND", "Credential")
	}
	if err != nil {
		return store.ApiCredential{}, fmt.Errorf("pgx: credential lookup: %w", err)
	}
	return c, nil
}

func (s *Store) TouchApiCredential(ctx context.Context, credentialID string, at string) error {
	return withWrite(ctx, s, func(tx *writeTx) error {
		if _, err := tx.exec(`UPDATE api_credentials SET last_used_at = ?
			WHERE credential_id = ?`, unixSecondsOf(at), credentialID); err != nil {
			return fmt.Errorf("pgx: credential touch: %w", err)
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
	row := s.db.QueryRowContext(ctx, pgq(`SELECT `+principalSelect+`
		FROM principals WHERE principal_id = ?`), principalID)
	p, err := store.ScanPrincipal(row.Scan)
	if err == sql.ErrNoRows {
		return store.Principal{}, store.NotFound("PRINCIPAL_NOT_FOUND", "Principal")
	}
	if err != nil {
		return store.Principal{}, fmt.Errorf("pgx: principal lookup: %w", err)
	}
	return p, nil
}
