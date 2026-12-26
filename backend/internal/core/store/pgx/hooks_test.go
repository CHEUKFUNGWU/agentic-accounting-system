package pgx

import (
	"context"
	"fmt"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store/storetest"
)

// The storetest.SuiteHooks implementation (see that package's doc): test-only
// capabilities the behavioral suite needs. None of these are on the Store
// interface; production code never calls them.

// SeedEntity inserts the bootstrap rows the reference's
// init_seed_data_if_needed seeds: one entity and a two-account chart.
func (s *Store) SeedEntity(ctx context.Context, entityCode string) error {
	ts, err := toTS(storetest.SuiteAt)
	if err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO entities (entity_code, legal_name,
		entity_structure, jurisdiction, currency, accounting_standard, tax_id,
		reporting_status, created_at) VALUES ($1, 'Suite Entity Ltd', 'OPC_LIMITED',
		'AU', 'AUD', 'AASB_TIER2', '51824753556', 'READY', $2)`, entityCode, ts); err != nil {
		return fmt.Errorf("pgx: seed entity: %w", err)
	}
	accounts := []struct{ code, name, typ, balance, fs, activity string }{
		{"1110", "Cash", "ASSET", "DEBIT", "CASH", "CASH_EQUIV"},
		{"4100", "Revenue", "REVENUE", "CREDIT", "REVENUE", "OPERATING_WC"},
	}
	for _, a := range accounts {
		if _, err := s.db.ExecContext(ctx, `INSERT INTO chart_of_accounts (account_id,
			entity_code, account_code, account_name, account_type, normal_balance,
			fs_category, default_statement_ref, cash_flow_activity, is_control_account,
			allow_manual_je, is_active, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, 'TB', $8, false, true, true, $9)`,
			entityCode+":"+a.code, entityCode, a.code, a.name, a.typ, a.balance,
			a.fs, a.activity, ts); err != nil {
			return fmt.Errorf("pgx: seed account: %w", err)
		}
	}
	return nil
}

// SeedLockedPeriod inserts one LOCKED fiscal period (BL-04's refusal state).
func (s *Store) SeedLockedPeriod(ctx context.Context, entityCode, periodCode string) error {
	ts, err := toTS(storetest.SuiteAt)
	if err != nil {
		return err
	}
	span := periodCode + "-01"
	if _, err := s.db.ExecContext(ctx, `INSERT INTO fiscal_periods (period_id,
		entity_code, period_code, fiscal_year, period_number, start_date, end_date,
		status, created_at) VALUES ($1, $2, $3, 2026, 9, $4, $5, 'LOCKED', $6)`,
		entityCode+":"+periodCode, entityCode, periodCode, span, span[:8]+"30", ts); err != nil {
		return fmt.Errorf("pgx: seed period: %w", err)
	}
	return nil
}

// EvidenceRoot exposes the evidence directory for the suite's file setup.
func (s *Store) EvidenceRoot() string { return s.evidenceDir }

// TamperChain corrupts one persisted chain field out-of-band, simulating an
// attacker with raw database access. Test-only: no caller path reaches raw SQL.
func (s *Store) TamperChain(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE journal_entries
		SET total_debit = '101.0000' WHERE entry_hash IS NOT NULL`); err != nil {
		return fmt.Errorf("pgx: tamper: %w", err)
	}
	return nil
}

// FailLineInsert installs a trigger that aborts the insert of one posted
// journal_lines row (B04's injected failure after an earlier line of the
// same posting was written). The returned function removes it.
func (s *Store) FailLineInsert(ctx context.Context, journalID string, lineNumber int) (func() error, error) {
	if _, err := s.db.ExecContext(ctx, fmt.Sprintf(`CREATE FUNCTION b04_fail_line() RETURNS trigger AS $$
		BEGIN
			IF NEW.journal_id = '%s' AND NEW.line_number = %d THEN
				RAISE EXCEPTION 'b04 injected failure';
			END IF;
			RETURN NEW;
		END $$ LANGUAGE plpgsql`, journalID, lineNumber)); err != nil {
		return nil, fmt.Errorf("pgx: failing trigger function: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER b04_fail_line BEFORE INSERT ON journal_lines
		FOR EACH ROW EXECUTE FUNCTION b04_fail_line()`); err != nil {
		return nil, fmt.Errorf("pgx: install failing trigger: %w", err)
	}
	return func() error {
		ctx := context.Background()
		if _, err := s.db.ExecContext(ctx, `DROP TRIGGER b04_fail_line ON journal_lines`); err != nil {
			return err
		}
		_, err := s.db.ExecContext(ctx, `DROP FUNCTION b04_fail_line()`)
		return err
	}, nil
}

// SeedPrincipal inserts one principals row (the auth tables' bootstrap; the
// boolean as the PG BOOLEAN native form).
func (s *Store) SeedPrincipal(ctx context.Context, p store.Principal) error {
	if _, err := s.db.ExecContext(ctx, pgq(`INSERT INTO principals (principal_id,
		principal_key, display_name, position_id, is_human, status,
		max_auto_approve_func_amount, min_confidence_threshold, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		p.PrincipalID, p.PrincipalKey, p.DisplayName, p.PositionID, p.IsHuman,
		p.Status, p.MaxAutoApproveFuncAmount, p.MinConfidenceThreshold, p.CreatedAt); err != nil {
		return fmt.Errorf("pgx: seed principal: %w", err)
	}
	return nil
}

// SeedApiCredential inserts one api_credentials row under its already
// hashed token.
func (s *Store) SeedApiCredential(ctx context.Context, c store.ApiCredential, tokenHash string) error {
	if _, err := s.db.ExecContext(ctx, pgq(`INSERT INTO api_credentials (credential_id,
		principal_id, token_prefix, token_hash, issued_at, expires_at, last_used_at, revoked_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`),
		c.CredentialID, c.PrincipalID, c.TokenPrefix, tokenHash, c.IssuedAt,
		c.ExpiresAt, c.LastUsedAt, c.RevokedAt); err != nil {
		return fmt.Errorf("pgx: seed credential: %w", err)
	}
	return nil
}

// SetVoucherNo overwrites one journal's voucher_no (review P1-6 probe).
func (s *Store) SetVoucherNo(ctx context.Context, journalID, voucherNo string) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE journal_entries SET voucher_no = $1 WHERE journal_id = $2`, voucherNo, journalID); err != nil {
		return fmt.Errorf("pgx: set voucher_no: %w", err)
	}
	return nil
}

// PanicInWrite writes inside a write transaction and panics (review P2-11).
func (s *Store) PanicInWrite(ctx context.Context) {
	_ = withWrite(ctx, s, func(tx *writeTx) error {
		if _, err := tx.exec(`UPDATE entities SET legal_name = legal_name WHERE entity_code = $1`, "E1"); err != nil {
			return err
		}
		panic("probe")
	})
}

// SetBlockIndex overwrites one journal's block_index (review P2-15 probe).
func (s *Store) SetBlockIndex(ctx context.Context, journalID string, index int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE journal_entries SET block_index = $1 WHERE journal_id = $2`, index, journalID)
	return err
}
