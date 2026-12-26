package pgx

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
)

// The Monolith workspace row (core/monolith.py's load_workspace and
// execute_command's guarded write), the entity list and set_reporting_status
// on PostgreSQL (same flows as the SQLite dialect). The workspace is the
// single "monolith" row of monolith_workspaces; its payload and receipts
// cross verbatim.

// workspaceID is the reference's single workspace key.
const workspaceID = "monolith"

// EnsureWorkspace is load_workspace: the row is created with revision 0 and
// the reference's empty receipts ("{}") when absent, and the STORED row is
// returned either way — ON CONFLICT DO NOTHING makes a concurrent creator's
// uncommitted row win, as the reference's IntegrityError fallback does.
func (s *Store) EnsureWorkspace(ctx context.Context, initialPayload []byte) ([]byte, int64, error) {
	var payload []byte
	var revision int64
	err := withWrite(ctx, s, func(tx *writeTx) error {
		if _, err := tx.exec(`INSERT INTO monolith_workspaces
			(workspace_id, revision, payload_json, receipts_json) VALUES (?, 0, ?, '{}')
			ON CONFLICT (workspace_id) DO NOTHING`, workspaceID, string(initialPayload)); err != nil {
			return fmt.Errorf("pgx: workspace insert: %w", err)
		}
		if err := tx.queryRow(`SELECT payload_json, revision FROM monolith_workspaces
			WHERE workspace_id = ?`, workspaceID).Scan(&payload, &revision); err != nil {
			return fmt.Errorf("pgx: workspace read: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	return payload, revision, nil
}

func (s *Store) LoadWorkspace(ctx context.Context) ([]byte, []byte, int64, error) {
	var payload, receipts []byte
	var revision int64
	err := s.db.QueryRowContext(ctx, pgq(`SELECT payload_json, receipts_json, revision
		FROM monolith_workspaces WHERE workspace_id = ?`), workspaceID).Scan(&payload, &receipts, &revision)
	if err == sql.ErrNoRows {
		return nil, nil, 0, store.NotFound(store.KindWorkspaceNotFound, "Workspace '"+workspaceID+"'")
	}
	if err != nil {
		return nil, nil, 0, fmt.Errorf("pgx: workspace read: %w", err)
	}
	return payload, receipts, revision, nil
}

// SaveWorkspace is execute_command's compare-and-set: one UPDATE over the
// expected revision (revision = expected + 1). A stale writer — another
// session committed first — touches no row and gets ok=false.
func (s *Store) SaveWorkspace(ctx context.Context, cmd store.SaveWorkspaceCommand) (bool, error) {
	ok := false
	err := withWrite(ctx, s, func(tx *writeTx) error {
		res, err := tx.exec(`UPDATE monolith_workspaces SET payload_json = ?, receipts_json = ?,
			revision = ? WHERE workspace_id = ? AND revision = ?`,
			string(cmd.Payload), string(cmd.Receipts), cmd.ExpectedRevision+1, workspaceID, cmd.ExpectedRevision)
		if err != nil {
			return fmt.Errorf("pgx: workspace save: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("pgx: workspace save: %w", err)
		}
		ok = n == 1
		return nil
	})
	return ok, err
}

func (s *Store) Entities(ctx context.Context) ([]store.Entity, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT entity_code, legal_name, entity_structure,
		jurisdiction, currency, accounting_standard, tax_id, reporting_status
		FROM entities ORDER BY entity_code`)
	if err != nil {
		return nil, fmt.Errorf("pgx: entities: %w", err)
	}
	defer rows.Close()
	out := []store.Entity{}
	for rows.Next() {
		var e store.Entity
		if err := rows.Scan(&e.EntityCode, &e.LegalName, &e.EntityStructure, &e.Jurisdiction,
			&e.Currency, &e.AccountingStandard, &e.TaxID, &e.ReportingStatus); err != nil {
			return nil, fmt.Errorf("pgx: entities: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// SetReportingStatus is set_reporting_status and, when ev is non-nil, the
// period.reviewed_and_locked event the reference published right after it —
// one transaction. An unknown entity updates nothing, as the reference's
// UPDATE does.
func (s *Store) SetReportingStatus(ctx context.Context, entityCode, status string, ev *store.OutboxEvent) error {
	if ev != nil && ev.CreatedAt == "" {
		return fmt.Errorf("store: SetReportingStatus: the event's CreatedAt is required (the store has no clock)")
	}
	return withWrite(ctx, s, func(tx *writeTx) error {
		res, err := tx.exec(`UPDATE entities SET reporting_status = ? WHERE entity_code = ?`,
			status, entityCode)
		if err != nil {
			return fmt.Errorf("pgx: reporting status: %w", err)
		}
		// A missing entity raises no lock event (REQ-0035 review P3-5).
		if n, err := res.RowsAffected(); err != nil {
			return fmt.Errorf("pgx: reporting status: %w", err)
		} else if n == 0 {
			return &store.Error{Kind: store.KindEntityNotFound,
				Message: fmt.Sprintf("ENTITY_NOT_FOUND: '%s'", entityCode)}
		}
		if ev != nil {
			return insertOutboxEventsTx(tx, []store.OutboxEvent{*ev}, "")
		}
		return nil
	})
}
