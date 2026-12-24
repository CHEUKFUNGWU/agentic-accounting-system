package pgx

import (
	"context"
	"fmt"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/domain/posting"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/domain/voucher"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/store"
)

// The legacy logs of repository.py (the personal split and custom AJE
// records the reporting pack reads) and the two legacy ingress proposals of
// BL-28 on PostgreSQL (same flows as the SQLite dialect). Log rows cross as
// JSON in the reference's dict shapes; the proposals are ONE transaction
// each: the receipt decides replay, and the first execution writes journal,
// log row, event and receipt together or not at all.

func savePersonalSplitTx(tx *writeTx, split []byte, at string) error {
	s, err := store.DecodePersonalSplit(split)
	if err != nil {
		return err
	}
	ts, err := toTS(at)
	if err != nil {
		return fmt.Errorf("pgx: personal split created_at: %w", err)
	}
	if _, err := tx.exec(`INSERT INTO personal_splits_log (journal_id, entity_code, description,
		gross_amount, business_use_pct, business_expense_debit, recoverable_tax_debit,
		personal_amount, evidence_uri, created_by, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		s.JournalID, s.EntityCode, s.Description, s.GrossAmount, s.BusinessUsePct,
		s.BusinessExpenseDebit, s.RecoverableTaxDebit, s.PersonalAmount, s.EvidenceURI,
		s.CreatedBy, ts); err != nil {
		return fmt.Errorf("pgx: personal split insert: %w", err)
	}
	return nil
}

// saveCustomAJETx is save_custom_aje's session.merge: insert, or update every
// stored column, by aje_id. The table keeps seven of the record's keys —
// created_by, maker_principal_key and owner_position have no column.
func saveCustomAJETx(tx *writeTx, aje []byte, at string) error {
	a, err := store.DecodeCustomAJE(aje, at)
	if err != nil {
		return err
	}
	if _, err := tx.exec(`INSERT INTO custom_aje_log (aje_id, entity_code, debit_account_code,
		credit_account_code, amount, statement_ref, memo, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (aje_id) DO UPDATE SET entity_code = excluded.entity_code,
			debit_account_code = excluded.debit_account_code,
			credit_account_code = excluded.credit_account_code, amount = excluded.amount,
			statement_ref = excluded.statement_ref, memo = excluded.memo,
			created_at = excluded.created_at`,
		a.AJEID, a.EntityCode, a.DebitAccountCode, a.CreditAccountCode, a.Amount,
		a.StatementRef, a.Memo, a.CreatedAt); err != nil {
		return fmt.Errorf("pgx: custom AJE save: %w", err)
	}
	return nil
}

func (s *Store) SavePersonalSplit(ctx context.Context, split []byte, at string) error {
	return withWrite(ctx, s, func(tx *writeTx) error {
		return savePersonalSplitTx(tx, split, at)
	})
}

func (s *Store) PersonalSplits(ctx context.Context, entityCode string) ([][]byte, error) {
	// get_personal_splits orders newest first.
	rows, err := s.db.QueryContext(ctx, pgq(`SELECT journal_id, entity_code, description, gross_amount,
		business_use_pct, business_expense_debit, recoverable_tax_debit, personal_amount,
		evidence_uri, created_by FROM personal_splits_log
		WHERE entity_code = ? ORDER BY id DESC`), entityCode)
	if err != nil {
		return nil, fmt.Errorf("pgx: personal splits: %w", err)
	}
	defer rows.Close()
	out := [][]byte{}
	for rows.Next() {
		var p store.PersonalSplit
		if err := rows.Scan(&p.JournalID, &p.EntityCode, &p.Description, &p.GrossAmount,
			&p.BusinessUsePct, &p.BusinessExpenseDebit, &p.RecoverableTaxDebit, &p.PersonalAmount,
			&p.EvidenceURI, &p.CreatedBy); err != nil {
			return nil, fmt.Errorf("pgx: personal splits: %w", err)
		}
		raw, err := store.MarshalCompact(&p)
		if err != nil {
			return nil, err
		}
		out = append(out, raw)
	}
	return out, rows.Err()
}

func (s *Store) SaveCustomAJE(ctx context.Context, aje []byte, at string) error {
	return withWrite(ctx, s, func(tx *writeTx) error {
		return saveCustomAJETx(tx, aje, at)
	})
}

func (s *Store) CustomAJEs(ctx context.Context, entityCode string) ([][]byte, error) {
	// get_custom_ajes orders by the stored created_at string, newest first.
	rows, err := s.db.QueryContext(ctx, pgq(`SELECT aje_id, entity_code, debit_account_code,
		credit_account_code, amount, statement_ref, memo, created_at FROM custom_aje_log
		WHERE entity_code = ? ORDER BY created_at DESC`), entityCode)
	if err != nil {
		return nil, fmt.Errorf("pgx: custom AJEs: %w", err)
	}
	defer rows.Close()
	out := [][]byte{}
	for rows.Next() {
		var a store.CustomAJE
		if err := rows.Scan(&a.AJEID, &a.EntityCode, &a.DebitAccountCode, &a.CreditAccountCode,
			&a.Amount, &a.StatementRef, &a.Memo, &a.CreatedAt); err != nil {
			return nil, fmt.Errorf("pgx: custom AJEs: %w", err)
		}
		raw, err := store.MarshalCompact(&a)
		if err != nil {
			return nil, err
		}
		out = append(out, raw)
	}
	return out, rows.Err()
}

// proposalLogWriter writes a proposal's log row inside the transaction.
type proposalLogWriter func(tx *writeTx, logRow []byte, at string) error

// propose is the shared body of the two legacy ingress proposals (BL-28).
func (s *Store) propose(ctx context.Context, key store.ReceiptKey, entry voucher.Snapshot,
	logRow []byte, event *store.OutboxEvent, outcome []byte, at string, writeLog proposalLogWriter) (store.ProposeResult, error) {
	var result store.ProposeResult
	err := withWrite(ctx, s, func(tx *writeTx) error {
		ts, err := toTS(at)
		if err != nil {
			return fmt.Errorf("pgx: proposal created_at: %w", err)
		}
		// 1. The receipt decides replay: insert-if-absent, command_id
		// carrying the payload hash. A present key means this exact request
		// already executed — its first outcome comes back, nothing else is
		// written. A concurrent same-key transaction makes this one wait,
		// then DO NOTHING resolves as the replay.
		res, err := tx.exec(`INSERT INTO command_receipts
			(receipt_key, principal_key, entity_code, payload_hash, command_id, outcome_json, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (receipt_key) DO NOTHING`,
			key.String(), key.PrincipalKey, key.EntityCode, key.PayloadHash,
			key.PayloadHash, string(outcome), ts)
		if err != nil {
			if receiptsMissing(err) {
				return store.ErrReceiptsTableMissing
			}
			return fmt.Errorf("pgx: proposal receipt put: %w", err)
		}
		inserted, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("pgx: proposal receipt put: %w", err)
		}
		if inserted == 0 {
			var stored string
			if err := tx.queryRow(`SELECT outcome_json FROM command_receipts
				WHERE receipt_key = ?`, key.String()).Scan(&stored); err != nil {
				return fmt.Errorf("pgx: proposal receipt read: %w", err)
			}
			result = store.ProposeResult{Outcome: []byte(stored), Replayed: true}
			return nil
		}
		// 2. The journal, through save_journal's own guards and insert
		// (get_journal's FOR UPDATE included).
		journalID, err := journalIDOf(entry)
		if err != nil {
			return err
		}
		current, ok, err := loadJournalTx(tx, journalID)
		if err != nil {
			return err
		}
		if err := revisionPrecheck(current, ok, entry); err != nil {
			return err
		}
		doc, err := store.JournalDocFromSnapshot(entry)
		if err != nil {
			return err
		}
		var currentSnap voucher.Snapshot
		if ok {
			if currentSnap, err = store.SnapshotFromJournalDoc(current, renderTS); err != nil {
				return err
			}
		}
		plan, err := posting.PlanSave(currentSnap, entry)
		if err != nil {
			return err
		}
		// A proposal inserts a new voucher. A journal that already exists
		// under this id is never updated in place (a wrong ledger is worse
		// than a refused proposal).
		if !plan.Insert {
			return &store.Error{Kind: store.KindVoucherCreateConflict,
				Message: "Journal ID already exists or is invalid."}
		}
		if err := insertJournal(tx, doc, at); err != nil {
			return err
		}
		// 3. The log row, 4. the optional event.
		if err := writeLog(tx, logRow, at); err != nil {
			return err
		}
		if event != nil {
			if err := insertOutboxEventsTx(tx, []store.OutboxEvent{*event}, at); err != nil {
				return err
			}
		}
		result = store.ProposeResult{Outcome: outcome, JournalID: journalID}
		return nil
	})
	if err != nil {
		return store.ProposeResult{}, err
	}
	return result, nil
}

func (s *Store) ProposeAJE(ctx context.Context, cmd store.ProposeAJECommand) (store.ProposeResult, error) {
	return s.propose(ctx, cmd.ReceiptKey, cmd.Entry, cmd.LogRow, cmd.Event, cmd.Outcome, cmd.At, saveCustomAJETx)
}

func (s *Store) ProposePersonalSplit(ctx context.Context, cmd store.ProposePersonalSplitCommand) (store.ProposeResult, error) {
	return s.propose(ctx, cmd.ReceiptKey, cmd.Entry, cmd.LogRow, cmd.Event, cmd.Outcome, cmd.At, savePersonalSplitTx)
}
