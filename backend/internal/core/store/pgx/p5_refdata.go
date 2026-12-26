package pgx

import (
	"encoding/json"
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/ledger"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
)

// The reference-data surface of core/ledger.py and the seed of
// repository.init_seed_data_if_needed on PostgreSQL (same flows as the
// SQLite dialect): the chart upsert, tax codes, counterparties, the period
// auto-create, and the entities plus legacy trial balance the lifespan
// seeds. Booleans cross natively; trial_balance_accounts.id is SERIAL. The
// field normalisation is the pure ledger package's (ledger.UpsertAccount) or
// the shared or-chains (store.TaxCodeRow); this file is the session read and
// write.

// taxCodeCols is the tax_codes read list.
var taxCodeCols = strings.Join(store.TaxCodeColumns, ", ")

func accountByIDTx(tx *writeTx, accountID string) (*ledger.Account, error) {
	row := tx.queryRow(`SELECT `+chartSelect+` FROM chart_of_accounts WHERE account_id = ?`, accountID)
	a, err := store.ScanAccount(row.Scan)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("pgx: account read: %w", err)
	}
	return &a, nil
}

// UpsertAccount is lg.upsert_account: the stored row (or none) and the
// payload go through the pure normalisation, then the row is inserted or
// updated. `at` stamps created_at when the account is new.
func (s *Store) UpsertAccount(ctx context.Context, entityCode string, payload ledger.AccountPayload, at string, audit *store.AuditRecord) (ledger.Account, error) {
	// A first pass over no row yields the row's identity (and the pure
	// refusals: ACCOUNT_CODE_REQUIRED, INVALID_ACCOUNT_TYPE).
	probe, err := ledger.UpsertAccount(nil, entityCode, payload)
	if err != nil {
		return ledger.Account{}, err
	}
	var out ledger.Account
	err = withWrite(ctx, s, func(tx *writeTx) error {
		existing, err := accountByIDTx(tx, probe.AccountID)
		if err != nil {
			return err
		}
		account, err := ledger.UpsertAccount(existing, entityCode, payload)
		if err != nil {
			return err
		}
		if existing != nil {
			var posted int
			if err := tx.queryRow(`SELECT COUNT(*) FROM journal_lines l
				JOIN journal_entries j ON j.journal_id = l.journal_id
				WHERE j.entity_code = ? AND l.account_code = ? AND j.status IN ('POSTED', 'REVERSED')`,
				entityCode, account.AccountCode).Scan(&posted); err != nil {
				return fmt.Errorf("pgx: account posted lines: %w", err)
			}
			if posted > 0 {
				if err := ledger.GuardPostedAccountChange(*existing, account); err != nil {
					return err
				}
			}
		}
		if audit != nil {
			rec := *audit
			params, err := json.Marshal(map[string]any{"account_code": account.AccountCode, "before": existing, "after": account})
			if err != nil {
				return err
			}
			rec.ParamsJSON = string(params)
			if err := appendAuditTx(tx, &rec); err != nil {
				return err
			}
		}
		if existing == nil {
			ts, err := toTS(at)
			if err != nil {
				return fmt.Errorf("pgx: account created_at: %w", err)
			}
			if _, err := tx.exec(`INSERT INTO chart_of_accounts (account_id, entity_code,
				parent_account_id, account_code, account_name, account_type, normal_balance,
				fs_category, default_statement_ref, cash_flow_activity, is_control_account,
				allow_manual_je, tax_code_default, is_active, created_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				account.AccountID, entityCode, account.ParentAccountID, account.AccountCode,
				account.AccountName, account.AccountType, account.NormalBalance, account.FSCategory,
				account.StatementRef, account.CashFlowActivity, account.IsControlAccount,
				account.AllowManualJE, account.TaxCodeDefault, account.IsActive, ts); err != nil {
				return fmt.Errorf("pgx: account insert: %w", err)
			}
		} else if _, err := tx.exec(`UPDATE chart_of_accounts SET parent_account_id = ?,
			account_name = ?, account_type = ?, normal_balance = ?, fs_category = ?,
			default_statement_ref = ?, cash_flow_activity = ?, is_control_account = ?,
			allow_manual_je = ?, tax_code_default = ?, is_active = ?
			WHERE account_id = ?`,
			account.ParentAccountID, account.AccountName, account.AccountType, account.NormalBalance,
			account.FSCategory, account.StatementRef, account.CashFlowActivity,
			account.IsControlAccount, account.AllowManualJE, account.TaxCodeDefault,
			account.IsActive, account.AccountID); err != nil {
			return fmt.Errorf("pgx: account update: %w", err)
		}
		out = account
		return nil
	})
	if err != nil {
		return ledger.Account{}, err
	}
	return out, nil
}

func (s *Store) ListTaxCodes(ctx context.Context, entityCode string) ([]store.TaxCode, error) {
	rows, err := s.db.QueryContext(ctx, pgq(`SELECT `+taxCodeCols+`
		FROM tax_codes WHERE entity_code = ? ORDER BY tax_code`), entityCode)
	if err != nil {
		return nil, fmt.Errorf("pgx: tax codes: %w", err)
	}
	defer rows.Close()
	out := []store.TaxCode{}
	for rows.Next() {
		t, err := store.ScanTaxCode(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func taxCodeByIDTx(tx *writeTx, taxCodeID string) (*store.TaxCode, error) {
	row := tx.queryRow(`SELECT `+taxCodeCols+` FROM tax_codes WHERE tax_code_id = ?`, taxCodeID)
	t, err := store.ScanTaxCode(row.Scan)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("pgx: tax code read: %w", err)
	}
	return &t, nil
}

// UpsertTaxCode is lg.upsert_tax_code: the stored row (or none) and the
// incoming code go through the or-chains (store.TaxCodeRow), then the row is
// inserted or updated. `at` stamps created_at when the code is new.
func (s *Store) UpsertTaxCode(ctx context.Context, entityCode string, code store.TaxCode, at string) error {
	return withWrite(ctx, s, func(tx *writeTx) error {
		probe := store.TaxCodeRow(nil, entityCode, code)
		existing, err := taxCodeByIDTx(tx, probe.TaxCodeID)
		if err != nil {
			return err
		}
		row := store.TaxCodeRow(existing, entityCode, code)
		if existing == nil {
			ts, err := toTS(at)
			if err != nil {
				return fmt.Errorf("pgx: tax code created_at: %w", err)
			}
			if _, err := tx.exec(`INSERT INTO tax_codes (tax_code_id, entity_code, jurisdiction,
				tax_code, description, tax_mechanism, rate, recoverable_pct, statutory_return_box,
				tax_account_code, is_active, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, true, ?)`,
				row.TaxCodeID, row.EntityCode, row.Jurisdiction, row.TaxCode, row.Description,
				row.TaxMechanism, row.Rate, row.RecoverablePct, row.StatutoryReturnBox,
				row.TaxAccountCode, ts); err != nil {
				return fmt.Errorf("pgx: tax code insert: %w", err)
			}
			return nil
		}
		if _, err := tx.exec(`UPDATE tax_codes SET description = ?, tax_mechanism = ?, rate = ?,
			recoverable_pct = ?, statutory_return_box = ?, tax_account_code = ?, is_active = true
			WHERE tax_code_id = ?`,
			row.Description, row.TaxMechanism, row.Rate, row.RecoverablePct,
			row.StatutoryReturnBox, row.TaxAccountCode, row.TaxCodeID); err != nil {
			return fmt.Errorf("pgx: tax code update: %w", err)
		}
		return nil
	})
}

func (s *Store) ListCounterparties(ctx context.Context, entityCode, counterpartyType string) ([]ledger.Counterparty, error) {
	sqlStr := `SELECT counterparty_id, entity_code, counterparty_type, legal_name,
		country_code, tax_id_number, withholding_rule FROM counterparties WHERE entity_code = ?`
	args := []any{entityCode}
	if counterpartyType != "" {
		sqlStr += ` AND counterparty_type = ?`
		args = append(args, counterpartyType)
	}
	// list_counterparties orders by legal_name.
	sqlStr += ` ORDER BY legal_name`
	rows, err := s.db.QueryContext(ctx, pgq(sqlStr), args...)
	if err != nil {
		return nil, fmt.Errorf("pgx: counterparties: %w", err)
	}
	defer rows.Close()
	out := []ledger.Counterparty{}
	for rows.Next() {
		var c ledger.Counterparty
		if err := rows.Scan(&c.CounterpartyID, &c.EntityCode, &c.CounterpartyType, &c.LegalName,
			&c.CountryCode, &c.TaxIDNumber, &c.WithholdingRule); err != nil {
			return nil, fmt.Errorf("pgx: counterparties: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// InsertCounterparty is the explicit master-data creation BL-30 made of
// the reference's resolve_counterparty: one row, active, with the model's
// defaults for an empty withholding rule. `at` stamps created_at.
func (s *Store) InsertCounterparty(ctx context.Context, c ledger.Counterparty, at string) error {
	ts, err := toTS(at)
	if err != nil {
		return fmt.Errorf("pgx: counterparty created_at: %w", err)
	}
	withholding := c.WithholdingRule
	if withholding == "" {
		withholding = "NONE" // CounterpartyModel.withholding_rule default
	}
	return withWrite(ctx, s, func(tx *writeTx) error {
		if _, err := tx.exec(`INSERT INTO counterparties (counterparty_id, entity_code,
			counterparty_type, legal_name, country_code, tax_id_number, withholding_rule,
			is_active, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, true, ?)`,
			c.CounterpartyID, c.EntityCode, c.CounterpartyType, c.LegalName, c.CountryCode,
			c.TaxIDNumber, withholding, ts); err != nil {
			return fmt.Errorf("pgx: counterparty insert: %w", err)
		}
		return nil
	})
}

// EnsurePeriod is lg.ensure_period: the period's bounds are validated first
// (INVALID_PERIOD as the reference raises it), the row is created OPEN when
// absent, and the STORED row is returned either way. `at` stamps created_at
// when the row is new.
func (s *Store) EnsurePeriod(ctx context.Context, entityCode, periodCode, at string) (ledger.Period, error) {
	span, err := ledger.PeriodBounds(periodCode)
	if err != nil {
		return ledger.Period{}, err
	}
	var out ledger.Period
	err = withWrite(ctx, s, func(tx *writeTx) error {
		ts, err := toTS(at)
		if err != nil {
			return fmt.Errorf("pgx: period created_at: %w", err)
		}
		if _, err := tx.exec(`INSERT INTO fiscal_periods (period_id, entity_code,
			period_code, fiscal_year, period_number, start_date, end_date, status, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, 'OPEN', ?)
			ON CONFLICT (period_id) DO NOTHING`,
			entityCode+":"+periodCode, entityCode, periodCode, span.FiscalYear,
			span.PeriodNumber, span.Start, span.End, ts); err != nil {
			return fmt.Errorf("pgx: period insert: %w", err)
		}
		p, err := store.ScanPeriod(tx.queryRow(`SELECT period_id, entity_code, period_code,
			fiscal_year, period_number, start_date, end_date, status,
			closed_by_principal_key, closed_at::text, created_at::text
			FROM fiscal_periods WHERE period_id = ?`, entityCode+":"+periodCode).Scan, renderTS)
		if err != nil {
			return fmt.Errorf("pgx: period read: %w", err)
		}
		out = p
		return nil
	})
	if err != nil {
		return ledger.Period{}, err
	}
	return out, nil
}

// seedMoney is a seeded balance the seed omitted: the trial-balance model's
// default ("0.0000" — four places, the stored money form), NOT a bare "0".
func seedMoney(v string) string {
	if v == "" {
		return "0.0000"
	}
	return v
}

// InsertEntities is init_seed_data_if_needed: when any entity row exists
// nothing is written; otherwise every entity and its legacy trial-balance
// rows are inserted together. `at` stamps the entities' created_at.
func (s *Store) InsertEntities(ctx context.Context, entities []store.Entity, trialBalance map[string][]store.TrialBalanceRow, at string) error {
	return withWrite(ctx, s, func(tx *writeTx) error {
		var one int
		err := tx.queryRow(`SELECT 1 FROM entities LIMIT 1`).Scan(&one)
		if err == nil {
			return nil // Already seeded
		}
		if err != sql.ErrNoRows {
			return fmt.Errorf("pgx: seed probe: %w", err)
		}
		ts, err := toTS(at)
		if err != nil {
			return fmt.Errorf("pgx: entity created_at: %w", err)
		}
		for _, e := range entities {
			status := e.ReportingStatus
			if status == "" {
				status = "READY" // EntityModel.reporting_status default
			}
			if _, err := tx.exec(`INSERT INTO entities (entity_code, legal_name, entity_structure,
				jurisdiction, currency, accounting_standard, tax_id, reporting_status, created_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				e.EntityCode, e.LegalName, e.EntityStructure, e.Jurisdiction, e.Currency,
				e.AccountingStandard, e.TaxID, status, ts); err != nil {
				return fmt.Errorf("pgx: seed entity %q: %w", e.EntityCode, err)
			}
			for _, r := range trialBalance[e.EntityCode] {
				if _, err := tx.exec(`INSERT INTO trial_balance_accounts (entity_code, account_code,
					account_name, account_type, fs_category, statement_ref, cash_flow_activity,
					opening_balance, period_op_debit, period_op_credit, adjustment_debit, adjustment_credit)
					VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
					e.EntityCode, r.AccountCode, r.AccountName, r.AccountType, r.FSCategory,
					r.StatementRef, r.CashFlowActivity, seedMoney(r.OpeningBalance), seedMoney(r.PeriodOpDebit),
					seedMoney(r.PeriodOpCredit), seedMoney(r.AdjustmentDebit), seedMoney(r.AdjustmentCredit)); err != nil {
					return fmt.Errorf("pgx: seed trial balance %s/%s: %w", e.EntityCode, r.AccountCode, err)
				}
			}
		}
		return nil
	})
}
