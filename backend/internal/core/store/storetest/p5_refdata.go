package storetest

import (
	"context"
	"testing"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/ledger"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
)

// p5At is the suite's P5 clock for ISO-stamped rows.
const p5At = "2026-10-20T12:00:00+00:00"

// testP5ReferenceData pins init_seed_data_if_needed, set_reporting_status
// with its event, and the ledger core's reference data: the chart upsert,
// tax codes, counterparties and the period auto-create.
func testP5ReferenceData(t *testing.T, newStore func(t *testing.T) store.Store) {
	ctx := context.Background()
	st, hooks := open(t, newStore)
	at := p5At

	// init_seed_data_if_needed: entities plus their legacy trial balance,
	// only when no entity exists.
	entities := []store.Entity{
		{EntityCode: "SEED-B", LegalName: "Beta Limited", EntityStructure: "SME_CORP",
			Jurisdiction: "HK", Currency: "HKD", AccountingStandard: "SME_FRS_HK", TaxID: "38910291"},
		{EntityCode: "SEED-A", LegalName: "Alpha OPC", EntityStructure: "OPC_LIMITED",
			Jurisdiction: "AU", Currency: "AUD", AccountingStandard: "AASB_TIER2", TaxID: "51824753556"},
	}
	balance := map[string][]store.TrialBalanceRow{
		"SEED-A": {
			{AccountCode: "4100", AccountName: "Revenue", AccountType: "REVENUE", FSCategory: "REVENUE",
				StatementRef: "PL-10", CashFlowActivity: "OPERATING_WC"},
			{AccountCode: "1110", AccountName: "Cash at Bank", AccountType: "ASSET", FSCategory: "CASH",
				StatementRef: "CASH", CashFlowActivity: "CASH_EQUIV", OpeningBalance: "85000.0000",
				PeriodOpDebit: "142000.0000", PeriodOpCredit: "64500.0000"},
		},
	}
	if err := st.InsertEntities(ctx, entities, balance, at); err != nil {
		t.Fatalf("insert entities: %v", err)
	}
	list, err := st.Entities(ctx)
	if err != nil {
		t.Fatalf("entities: %v", err)
	}
	if len(list) != 2 || list[0].EntityCode != "SEED-A" || list[1].EntityCode != "SEED-B" {
		t.Fatalf("entities = %+v, want SEED-A then SEED-B (ordered by code)", list)
	}
	if list[0].ReportingStatus != "READY" || list[0].Currency != "AUD" || list[1].TaxID != "38910291" {
		t.Fatalf("entity rows = %+v, want the given fields and the READY default", list)
	}
	rows, err := st.TrialBalance(ctx, "SEED-A")
	if err != nil {
		t.Fatalf("trial balance: %v", err)
	}
	if len(rows) != 2 || rows[0].AccountCode != "1110" || rows[1].AccountCode != "4100" {
		t.Fatalf("trial balance = %+v, want two rows by account code", rows)
	}
	if rows[0].OpeningBalance != "85000.0000" || rows[0].PeriodOpDebit != "142000.0000" ||
		rows[1].OpeningBalance != "0.0000" || rows[1].AdjustmentCredit != "0.0000" {
		t.Fatalf("trial balance money = %+v, want the exact strings given and the model's \"0.0000\" default", rows)
	}
	// Already seeded: nothing more is written.
	if err := st.InsertEntities(ctx, []store.Entity{
		{EntityCode: "SEED-C", LegalName: "Late", EntityStructure: "OPC_LIMITED", Jurisdiction: "AU",
			Currency: "AUD", AccountingStandard: "AASB_TIER2", TaxID: "1", ReportingStatus: "READY"},
	}, nil, at); err != nil {
		t.Fatalf("second insert: %v", err)
	}
	if list, err = st.Entities(ctx); err != nil || len(list) != 2 {
		t.Fatalf("entities after a second insert = %d (err %v), want 2 — seeding runs only on an empty ledger", len(list), err)
	}

	// set_reporting_status, with and without its event.
	event := &store.OutboxEvent{EventID: "ev-status-1", EventType: "period.reviewed_and_locked",
		EntityCode: "SEED-A", AggregateID: "SEED-A-2026-10",
		Payload: []byte(`{"signed_by":"cpa-griffin","period":"2026-10"}`), CreatedAt: at}
	if err := st.SetReportingStatus(ctx, "SEED-A", "REVIEWED_AND_LOCKED", event); err != nil {
		t.Fatalf("set reporting status: %v", err)
	}
	if e, err := st.Entity(ctx, "SEED-A"); err != nil || e.ReportingStatus != "REVIEWED_AND_LOCKED" {
		t.Fatalf("reporting status = %q err %v, want REVIEWED_AND_LOCKED", e.ReportingStatus, err)
	}
	events, err := st.RecentOutboxEvents(ctx, 10)
	if err != nil {
		t.Fatalf("outbox events: %v", err)
	}
	if len(events) != 1 || events[0].EventID != "ev-status-1" || events[0].EventType != "period.reviewed_and_locked" ||
		events[0].EntityCode != "SEED-A" || events[0].AggregateID != "SEED-A-2026-10" ||
		events[0].Status != store.OutboxPending || string(events[0].Payload) != `{"signed_by":"cpa-griffin","period":"2026-10"}` {
		t.Fatalf("status events = %+v, want the one event written with the status", events)
	}
	if err := st.SetReportingStatus(ctx, "SEED-A", "READY", nil); err != nil {
		t.Fatalf("set reporting status without event: %v", err)
	}
	if e, err := st.Entity(ctx, "SEED-A"); err != nil || e.ReportingStatus != "READY" {
		t.Fatalf("reporting status = %q err %v, want READY", e.ReportingStatus, err)
	}
	if events, err = st.RecentOutboxEvents(ctx, 10); err != nil || len(events) != 1 {
		t.Fatalf("events after a nil-event status change = %d (err %v), want still 1", len(events), err)
	}
	// An event without a timestamp is refused before anything is written.
	bare := &store.OutboxEvent{EventType: "period.reviewed_and_locked", EntityCode: "SEED-A"}
	if err := st.SetReportingStatus(ctx, "SEED-A", "REVIEWED_AND_LOCKED", bare); err == nil {
		t.Fatal("an event with no CreatedAt was accepted")
	}
	if e, err := st.Entity(ctx, "SEED-A"); err != nil || e.ReportingStatus != "READY" {
		t.Fatalf("a refused status change wrote the status: %q err %v", e.ReportingStatus, err)
	}

	// upsert_account: the pure defaults on a new row, the stored values kept
	// on an update that omits them.
	account, err := st.UpsertAccount(ctx, "SEED-A", ledger.AccountPayload{
		AccountCode: strPtr("6999"), AccountName: strPtr("Provisional")}, at, nil)
	if err != nil {
		t.Fatalf("upsert account: %v", err)
	}
	if account.AccountID != "SEED-A:6999" || account.AccountCode != "6999" || account.AccountName != "Provisional" ||
		account.AccountType != "EXPENSE" || account.NormalBalance != "DEBIT" || account.FSCategory != "OPEX" ||
		account.StatementRef != "TB" || account.CashFlowActivity != "OPERATING_WC" ||
		account.IsControlAccount || !account.AllowManualJE || !account.IsActive {
		t.Fatalf("new account = %+v, want the reference's defaults", account)
	}
	account, err = st.UpsertAccount(ctx, "SEED-A", ledger.AccountPayload{
		AccountCode: strPtr("6999"), AccountName: strPtr("Renamed"), FSCategory: strPtr("COGS")}, at, nil)
	if err != nil {
		t.Fatalf("update account: %v", err)
	}
	if account.AccountName != "Renamed" || account.FSCategory != "COGS" || account.AccountType != "EXPENSE" ||
		account.StatementRef != "TB" {
		t.Fatalf("updated account = %+v, want the given fields changed and the rest kept", account)
	}
	chart, err := st.Chart(ctx, "SEED-A", true)
	if err != nil {
		t.Fatalf("chart: %v", err)
	}
	var stored *ledger.Account
	for i := range chart {
		if chart[i].AccountCode == "6999" {
			stored = &chart[i]
		}
	}
	if stored == nil || stored.AccountName != "Renamed" || stored.FSCategory != "COGS" {
		t.Fatalf("chart row 6999 = %+v, want the upserted account", stored)
	}
	if _, err := st.UpsertAccount(ctx, "SEED-A", ledger.AccountPayload{}, at, nil); store.KindOf(err) != "ACCOUNT_CODE_REQUIRED" {
		t.Fatalf("blank account code: %v, want ACCOUNT_CODE_REQUIRED", err)
	}

	// upsert_tax_code: uppercased code, or-chain defaults, values kept.
	if err := st.UpsertTaxCode(ctx, "SEED-A", store.TaxCode{TaxCode: " au_gst_10 ", Jurisdiction: "AU",
		Rate: "0.100000", TaxAccountCode: strPtr("2210")}, at); err != nil {
		t.Fatalf("upsert tax code: %v", err)
	}
	if err := st.UpsertTaxCode(ctx, "SEED-A", store.TaxCode{TaxCode: "AU_GST_FREE", Jurisdiction: "AU",
		TaxMechanism: "EXEMPT", RecoverablePct: "0.0000"}, at); err != nil {
		t.Fatalf("upsert second tax code: %v", err)
	}
	codes, err := st.ListTaxCodes(ctx, "SEED-A")
	if err != nil {
		t.Fatalf("tax codes: %v", err)
	}
	if len(codes) != 2 || codes[0].TaxCode != "AU_GST_10" || codes[1].TaxCode != "AU_GST_FREE" {
		t.Fatalf("tax codes = %+v, want two rows by tax_code", codes)
	}
	if c := codes[0]; c.TaxCodeID != "SEED-A:AU_GST_10" || c.EntityCode != "SEED-A" || c.Jurisdiction != "AU" ||
		c.Description != "AU_GST_10" || c.TaxMechanism != "VAT_GST_CREDIT" || c.Rate != "0.100000" ||
		c.RecoverablePct != "1.0000" || c.StatutoryReturnBox != "" || c.TaxAccountCode == nil || *c.TaxAccountCode != "2210" {
		t.Fatalf("tax code AU_GST_10 = %+v, want the or-chain defaults", c)
	}
	if err := st.UpsertTaxCode(ctx, "SEED-A", store.TaxCode{TaxCode: "AU_GST_10", Jurisdiction: "ZZ",
		Description: "GST 10%"}, at); err != nil {
		t.Fatalf("update tax code: %v", err)
	}
	codes, err = st.ListTaxCodes(ctx, "SEED-A")
	if err != nil || len(codes) != 2 {
		t.Fatalf("tax codes after update = %d (err %v), want 2", len(codes), err)
	}
	if c := codes[0]; c.Description != "GST 10%" || c.Rate != "0.100000" || c.Jurisdiction != "AU" ||
		c.TaxMechanism != "VAT_GST_CREDIT" || c.TaxAccountCode == nil || *c.TaxAccountCode != "2210" {
		t.Fatalf("updated tax code = %+v, want the description changed and the rest (jurisdiction included) kept", c)
	}
	if codes, err = st.ListTaxCodes(ctx, "SEED-B"); err != nil || len(codes) != 0 {
		t.Fatalf("another entity's tax codes = %d (err %v), want none", len(codes), err)
	}

	// counterparties.
	if err := st.InsertCounterparty(ctx, ledger.Counterparty{CounterpartyID: "SEED-A:zeta-supplies",
		EntityCode: "SEED-A", CounterpartyType: "VENDOR", LegalName: "Zeta Supplies"}, at); err != nil {
		t.Fatalf("insert counterparty: %v", err)
	}
	if err := st.InsertCounterparty(ctx, ledger.Counterparty{CounterpartyID: "SEED-A:alpha-retail",
		EntityCode: "SEED-A", CounterpartyType: "CUSTOMER", LegalName: "Alpha Retail",
		CountryCode: "AU", WithholdingRule: "DIV_7"}, at); err != nil {
		t.Fatalf("insert second counterparty: %v", err)
	}
	counterparties, err := st.ListCounterparties(ctx, "SEED-A", "")
	if err != nil {
		t.Fatalf("counterparties: %v", err)
	}
	if len(counterparties) != 2 || counterparties[0].LegalName != "Alpha Retail" || counterparties[1].LegalName != "Zeta Supplies" {
		t.Fatalf("counterparties = %+v, want two rows by legal name", counterparties)
	}
	if counterparties[1].WithholdingRule != "NONE" || counterparties[0].CountryCode != "AU" || counterparties[0].WithholdingRule != "DIV_7" {
		t.Fatalf("counterparty rows = %+v, want the given fields and the NONE default", counterparties)
	}
	if vendors, err := st.ListCounterparties(ctx, "SEED-A", "VENDOR"); err != nil || len(vendors) != 1 || vendors[0].LegalName != "Zeta Supplies" {
		t.Fatalf("vendors = %+v (err %v), want only Zeta Supplies", vendors, err)
	}
	if none, err := st.ListCounterparties(ctx, "SEED-B", ""); err != nil || len(none) != 0 {
		t.Fatalf("another entity's counterparties = %d (err %v), want none", len(none), err)
	}

	// ensure_period: created OPEN with calendar bounds; an existing row —
	// a locked one included — is returned as stored, never rewritten.
	period, err := st.EnsurePeriod(ctx, "SEED-A", "2026-11", at)
	if err != nil {
		t.Fatalf("ensure period: %v", err)
	}
	if period.PeriodID != "SEED-A:2026-11" || period.EntityCode != "SEED-A" || period.PeriodCode != "2026-11" ||
		period.FiscalYear != 2026 || period.PeriodNumber != 11 || period.StartDate != "2026-11-01" ||
		period.EndDate != "2026-11-30" || period.Status != "OPEN" || period.ClosedAt != nil {
		t.Fatalf("new period = %+v, want an OPEN calendar month", period)
	}
	if period, err = st.EnsurePeriod(ctx, "SEED-A", "2026-11", at); err != nil || period.Status != "OPEN" {
		t.Fatalf("second ensure = %+v (err %v), want the stored row", period, err)
	}
	if err := hooks.SeedLockedPeriod(ctx, "SEED-A", "2026-09"); err != nil {
		t.Fatalf("seed locked period: %v", err)
	}
	if period, err = st.EnsurePeriod(ctx, "SEED-A", "2026-09", at); err != nil || period.Status != "LOCKED" {
		t.Fatalf("ensure over a locked period = %+v (err %v), want the stored LOCKED row", period, err)
	}
	if _, err = st.EnsurePeriod(ctx, "SEED-A", "2026-13", at); err == nil || store.KindOf(err) != "INVALID_PERIOD" {
		t.Fatalf("invalid period: %v, want INVALID_PERIOD", err)
	}
}
