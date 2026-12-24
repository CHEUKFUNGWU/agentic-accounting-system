// Package app holds the application-level composition and the stateful
// services the REST/MCP adapters share: startup seeding, reporting-pack
// assembly, voucher/document workflow commands and the Monolith workspace.
package app

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/domain/ledger"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/domain/localization"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/domain/voucher"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/money"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/store"
)

//go:embed seeddata/seed.json
var seedJSON []byte

//go:embed seeddata/monolith_seed.json
var monolithSeedJSON []byte

type SeedEntity struct {
	LegalName          string `json:"legal_name"`
	EntityStructure    string `json:"entity_structure"`
	Jurisdiction       string `json:"jurisdiction"`
	Currency           string `json:"currency"`
	AccountingStandard string `json:"accounting_standard"`
	TaxID              string `json:"tax_id"`
	ReportingStatus    string `json:"reporting_status"`
}

type SeedTaxCode struct {
	TaxCode            string  `json:"tax_code"`
	Description        string  `json:"description"`
	TaxMechanism       string  `json:"tax_mechanism"`
	Rate               string  `json:"rate"`
	RecoverablePct     string  `json:"recoverable_pct"`
	StatutoryReturnBox string  `json:"statutory_return_box"`
	TaxAccountCode     *string `json:"tax_account_code"`
}

type SeedPrincipal struct {
	PrincipalID              string `json:"principal_id"`
	PrincipalKey             string `json:"principal_key"`
	DisplayName              string `json:"display_name"`
	PositionID               string `json:"position_id"`
	IsHuman                  bool   `json:"is_human"`
	Status                   string `json:"status"`
	MaxAutoApproveFuncAmount string `json:"max_auto_approve_func_amount"`
	MinConfidenceThreshold   string `json:"min_confidence_threshold"`
	Role                     string `json:"role"`
}

type seedDoc struct {
	Entities     map[string]SeedEntity    `json:"entities"`
	TrialBalance []store.TrialBalanceRow  `json:"trial_balance"`
	TaxCodes     map[string][]SeedTaxCode `json:"tax_codes"`
	Principals   []SeedPrincipal          `json:"principals"`
}

// CatalogEntities is the static entity catalog of the frozen seed.
func CatalogEntities() map[string]SeedEntity {
	var doc seedDoc
	if err := json.Unmarshal(seedJSON, &doc); err != nil {
		panic("app: seed data: " + err.Error())
	}
	return doc.Entities
}

// CatalogPrincipals is the static seeded principal matrix (13 identities),
// in the reference's PRINCIPALS insertion order.
func CatalogPrincipals() []SeedPrincipal {
	var doc seedDoc
	if err := json.Unmarshal(seedJSON, &doc); err != nil {
		panic("app: seed data: " + err.Error())
	}
	return doc.Principals
}

// Seed initialises a fresh store exactly as the frozen Python lifespan does:
// entities + legacy trial balance, the seeded principals, the Monolith
// workspace, and the idempotent ledger core (chart, periods, tax codes,
// owner counterparty and the three migration vouchers) for every entity.
func Seed(ctx context.Context, st store.Store, now time.Time) error {
	var doc seedDoc
	if err := json.Unmarshal(seedJSON, &doc); err != nil {
		return fmt.Errorf("app: seed data: %w", err)
	}
	at := pyISO(now)

	codes := make([]string, 0, len(doc.Entities))
	for code := range doc.Entities {
		codes = append(codes, code)
	}
	sort.Strings(codes)
	entities := make([]store.Entity, 0, len(codes))
	tbByEntity := make(map[string][]store.TrialBalanceRow, len(codes))
	for _, code := range codes {
		e := doc.Entities[code]
		entities = append(entities, store.Entity{
			EntityCode: code, LegalName: e.LegalName, EntityStructure: e.EntityStructure,
			Jurisdiction: e.Jurisdiction, Currency: e.Currency,
			AccountingStandard: e.AccountingStandard, TaxID: e.TaxID,
			ReportingStatus: e.ReportingStatus,
		})
		tbByEntity[code] = append([]store.TrialBalanceRow(nil), doc.TrialBalance...)
	}
	if err := st.InsertEntities(ctx, entities, tbByEntity, at); err != nil {
		return fmt.Errorf("app: seed entities: %w", err)
	}
	principals := make([]store.Principal, 0, len(doc.Principals))
	for _, p := range doc.Principals {
		principals = append(principals, store.Principal{
			PrincipalID: p.PrincipalID, PrincipalKey: p.PrincipalKey,
			DisplayName: p.DisplayName, PositionID: p.PositionID,
			IsHuman: p.IsHuman, Status: p.Status,
			MaxAutoApproveFuncAmount: p.MaxAutoApproveFuncAmount,
			MinConfidenceThreshold:   p.MinConfidenceThreshold, CreatedAt: now.Unix(),
		})
	}
	if err := st.SeedPrincipals(ctx, principals); err != nil {
		return fmt.Errorf("app: seed principals: %w", err)
	}

	// The Monolith workspace prompt seeds 1590/6900 on first load, beyond the
	// JSON file's own account list (monolith.initial_state).
	var ws map[string]any
	dec := json.NewDecoder(strings.NewReader(string(monolithSeedJSON)))
	dec.UseNumber()
	if err := dec.Decode(&ws); err != nil {
		return fmt.Errorf("app: monolith seed: %w", err)
	}
	accounts, _ := ws["accounts"].([]any)
	ws["accounts"] = append(accounts,
		map[string]any{"code": "1590", "name": "Accumulated depreciation", "category": "Asset", "normalBalance": "credit", "openingBalance": 0},
		map[string]any{"code": "6900", "name": "Depreciation expense", "category": "Expense", "normalBalance": "debit", "openingBalance": 0},
	)
	initial, err := json.Marshal(ws)
	if err != nil {
		return fmt.Errorf("app: monolith seed encode: %w", err)
	}
	if _, _, err := st.EnsureWorkspace(ctx, initial); err != nil {
		return fmt.Errorf("app: seed workspace: %w", err)
	}

	for _, code := range codes {
		e := doc.Entities[code]
		if err := migrateEntityCore(ctx, st, code, e.Jurisdiction, e.Currency, doc.TaxCodes[e.Jurisdiction], at); err != nil {
			return fmt.Errorf("app: migrate ledger core %s: %w", code, err)
		}
	}
	return nil
}

func migrateEntityCore(ctx context.Context, st store.Store, entityCode, jurisdiction, currency string, taxCodes []SeedTaxCode, at string) error {
	chart, err := st.Chart(ctx, entityCode, true)
	if err != nil {
		return err
	}
	if len(chart) > 0 {
		return nil
	}
	legacy, err := st.TrialBalance(ctx, entityCode)
	if err != nil {
		return err
	}
	if len(legacy) == 0 {
		return nil
	}
	for _, r := range legacy {
		allow := true
		payload := ledger.AccountPayload{
			AccountCode:      &r.AccountCode,
			AccountName:      &r.AccountName,
			AccountType:      &r.AccountType,
			FSCategory:       &r.FSCategory,
			StatementRef:     &r.StatementRef,
			CashFlowActivity: &r.CashFlowActivity,
			AllowManualJE:    &allow,
		}
		if _, err := st.UpsertAccount(ctx, entityCode, payload, at); err != nil {
			return err
		}
	}
	const seedPeriod = "2026-10"
	prior, err := ledger.PreviousPeriodCode(seedPeriod)
	if err != nil {
		return err
	}
	next, err := ledger.NextPeriodCode(seedPeriod)
	if err != nil {
		return err
	}
	next2, err := ledger.NextPeriodCode(next)
	if err != nil {
		return err
	}
	for _, p := range []string{prior, seedPeriod, next, next2} {
		if _, err := st.EnsurePeriod(ctx, entityCode, p, at); err != nil {
			return err
		}
	}
	for _, t := range taxCodes {
		if err := st.UpsertTaxCode(ctx, entityCode, store.TaxCode{
			Jurisdiction: jurisdiction, TaxCode: t.TaxCode, Description: t.Description,
			TaxMechanism: t.TaxMechanism, Rate: t.Rate, RecoverablePct: t.RecoverablePct,
			StatutoryReturnBox: t.StatutoryReturnBox, TaxAccountCode: t.TaxAccountCode,
		}, at); err != nil {
			return err
		}
	}

	ownerID := entityCode + ":owner-director"
	if err := st.InsertCounterparty(ctx, ledger.Counterparty{
		CounterpartyID: ownerID, EntityCode: entityCode,
		CounterpartyType: "OWNER_DIRECTOR", LegalName: "Owner / Director",
	}, at); err != nil {
		return err
	}

	opening, err := ledger.PeriodBounds(prior)
	if err != nil {
		return err
	}
	seedBounds, err := ledger.PeriodBounds(seedPeriod)
	if err != nil {
		return err
	}
	opDate := opening.End
	opDateSeed := seedBounds.Start[:7] + "-15"
	ajeDate := seedBounds.Start[:7] + "-28"

	type amount struct {
		code   string
		signed money.Money
	}
	zero, _ := money.Parse("0")
	collect := func(pairs ...struct {
		code string
		val  string
		neg  bool
	}) ([]amount, error) {
		out := make([]amount, 0, len(pairs))
		for _, p := range pairs {
			m, err := money.Parse(p.val)
			if err != nil {
				return nil, err
			}
			if p.neg {
				m = m.Neg()
			}
			if m.Equal(zero) {
				continue
			}
			out = append(out, amount{p.code, m})
		}
		return out, nil
	}
	openingAmt, err := collect(func() []struct {
		code string
		val  string
		neg  bool
	} {
		a := make([]struct {
			code string
			val  string
			neg  bool
		}, 0)
		for _, r := range legacy {
			a = append(a, struct {
				code string
				val  string
				neg  bool
			}{r.AccountCode, r.OpeningBalance, false})
		}
		return a
	}()...)
	if err != nil {
		return err
	}
	operationalAmt, err := collect(func() []struct {
		code string
		val  string
		neg  bool
	} {
		a := make([]struct {
			code string
			val  string
			neg  bool
		}, 0)
		for _, r := range legacy {
			if r.PeriodOpDebit != "" {
				a = append(a, struct {
					code string
					val  string
					neg  bool
				}{r.AccountCode, r.PeriodOpDebit, false})
			}
			if r.PeriodOpCredit != "" {
				a = append(a, struct {
					code string
					val  string
					neg  bool
				}{r.AccountCode, r.PeriodOpCredit, true})
			}
		}
		return a
	}()...)
	if err != nil {
		return err
	}
	ajeAmt, err := collect(func() []struct {
		code string
		val  string
		neg  bool
	} {
		a := make([]struct {
			code string
			val  string
			neg  bool
		}, 0)
		for _, r := range legacy {
			if r.AdjustmentDebit != "" {
				a = append(a, struct {
					code string
					val  string
					neg  bool
				}{r.AccountCode, r.AdjustmentDebit, false})
			}
			if r.AdjustmentCredit != "" {
				a = append(a, struct {
					code string
					val  string
					neg  bool
				}{r.AccountCode, r.AdjustmentCredit, true})
			}
		}
		return a
	}()...)
	if err != nil {
		return err
	}

	write := func(layer, period, date, voucherNo, label string, amounts []amount) error {
		if len(amounts) == 0 {
			return nil
		}
		lines := make([]any, 0, len(amounts))
		totalDR, totalCR := zero, zero
		for i, a := range amounts {
			abs := a.signed
			isDebit := abs.Cmp(zero) > 0
			if !isDebit {
				abs = abs.Neg()
			}
			q, err := localization.Q4(abs)
			if err != nil {
				return err
			}
			if isDebit {
				totalDR = totalDR.Add(q)
			} else {
				totalCR = totalCR.Add(q)
			}
			debit, credit := "0.0000", "0.0000"
			if isDebit {
				debit = q.String()
			} else {
				credit = q.String()
			}
			var cpID any
			if a.code == "2190" {
				cpID = ownerID
			}
			acctName := ""
			for _, r := range legacy {
				if r.AccountCode == a.code {
					acctName = r.AccountName
					break
				}
			}
			lines = append(lines, map[string]any{
				"line_number": i + 1, "account_code": a.code, "account_name": acctName,
				"debit": debit, "credit": credit, "memo": "系統遷移：" + label,
				"counterparty": "", "counterparty_id": cpID, "tax_code": "",
				"business_use_pct": "1.0000",
			})
		}
		if !totalDR.Equal(totalCR) {
			return fmt.Errorf("MIGRATION_UNBALANCED: %s 借貸不平（借 %s，貸 %s），遷移中止。", label, totalDR, totalCR)
		}
		entry := voucher.Snapshot{
			"journal_id":                rawJSON(fmt.Sprintf("MIGRATION-%s-%s", entityCode, layer)),
			"entity_code":               rawJSON(entityCode),
			"period":                    rawJSON(period),
			"voucher_no":                rawJSON(voucherNo),
			"accounting_date":           rawJSON(date),
			"currency":                  rawJSON(currency),
			"status":                    rawJSON("POSTED"),
			"source_module":             rawJSON("MIGRATION"),
			"entry_layer":               rawJSON(layer),
			"basis":                     rawJSON("MANUAL"),
			"memo":                      rawJSON("系統遷移憑證：由舊試算表種子產生（" + label + "）"),
			"total_debit":               rawJSON(totalDR.String()),
			"total_credit":              rawJSON(totalCR.String()),
			"lines":                     rawJSON(lines),
			"evidence_uris":             rawJSON([]any{}),
			"created_by_principal_key":  rawJSON("system-migration"),
			"created_by_principal_id":   rawJSON("00000000-0000-0000-0000-000000000000"),
			"approved_by_principal_key": rawJSON("system-migration"),
			"approved_by_principal_id":  rawJSON("00000000-0000-0000-0000-000000000000"),
			"ai_confidence_score":       rawJSON("1.0000"),
			"ai_reasoning_summary":      rawJSON("遷移：非業務分錄，無複核人。"),
		}
		return st.SeedMigrationJournal(ctx, entry, at)
	}
	if err := write("OPENING", prior, opDate, "MIG-OPEN", "期初餘額", openingAmt); err != nil {
		return err
	}
	if err := write("OPERATIONAL", seedPeriod, opDateSeed, "MIG-OPS", "本期發生額", operationalAmt); err != nil {
		return err
	}
	return write("AJE_MONTH_END", seedPeriod, ajeDate, "MIG-AJE", "期末調整分錄", ajeAmt)
}

func rawJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic("app: encode snapshot value: " + err.Error())
	}
	return b
}

func pyISO(t time.Time) string {
	t = t.UTC()
	base := t.Format("2006-01-02T15:04:05")
	if t.Nanosecond() != 0 {
		base += fmt.Sprintf(".%06d", t.Nanosecond()/1000)
	}
	return base + "+00:00"
}
