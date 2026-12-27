package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
)

// ProposeExceptionResolution records an agent's proposed resolution of an
// OPEN exception (REQ-0035 review P2-22). The exception itself is not
// changed: only a person closes it, through ResolveException.
func (s *Store) ProposeExceptionResolution(ctx context.Context, cmd store.ProposeExceptionResolutionCommand) (store.ExceptionProposal, bool, error) {
	at, err := toTS(cmd.At)
	if err != nil {
		return store.ExceptionProposal{}, false, fmt.Errorf("sqlite: proposal proposed_at: %w", err)
	}
	p := cmd.Proposal
	found := false
	err = withWrite(ctx, s, func(tx *writeTx) error {
		var status string
		err := tx.queryRow(`SELECT status FROM exceptions_log WHERE exception_id = ?`, p.ExceptionID).Scan(&status)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && status != "OPEN") {
			return nil
		}
		if err != nil {
			return fmt.Errorf("sqlite: proposal exception read: %w", err)
		}
		if err := appendAuditTx(tx, cmd.Audit); err != nil {
			return err
		}
		if _, err := tx.exec(`INSERT INTO exception_proposals (exception_id, proposed_by_principal_key, proposed_by_position, note, proposed_at)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (exception_id) DO UPDATE SET proposed_by_principal_key = excluded.proposed_by_principal_key,
			proposed_by_position = excluded.proposed_by_position, note = excluded.note, proposed_at = excluded.proposed_at`,
			p.ExceptionID, p.ProposedByPrincipalKey, p.ProposedByPosition, p.Note, at); err != nil {
			return fmt.Errorf("sqlite: proposal insert: %w", err)
		}
		found = true
		return nil
	})
	if err != nil {
		return store.ExceptionProposal{}, false, err
	}
	if !found {
		return store.ExceptionProposal{}, false, nil
	}
	p.ProposedAt = cmd.At
	return p, true, nil
}

// ExceptionProposals lists the proposals on an entity's exceptions; an
// empty entity code lists every entity's.
func (s *Store) ExceptionProposals(ctx context.Context, entityCode string) ([]store.ExceptionProposal, error) {
	sqlStr := `SELECT p.exception_id, p.proposed_by_principal_key, p.proposed_by_position, p.note, p.proposed_at
		FROM exception_proposals p JOIN exceptions_log e ON e.exception_id = p.exception_id
		WHERE (? = '' OR e.entity_code = ?) ORDER BY p.exception_id`
	rows, err := s.db.QueryContext(ctx, sqlStr, entityCode, entityCode)
	if err != nil {
		return nil, fmt.Errorf("sqlite: proposals: %w", err)
	}
	defer rows.Close()
	out := []store.ExceptionProposal{}
	for rows.Next() {
		var p store.ExceptionProposal
		var at string
		if err := rows.Scan(&p.ExceptionID, &p.ProposedByPrincipalKey, &p.ProposedByPosition, &p.Note, &at); err != nil {
			return nil, fmt.Errorf("sqlite: proposals scan: %w", err)
		}
		if p.ProposedAt, err = renderTS(at); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
