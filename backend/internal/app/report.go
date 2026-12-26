package app

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/ledger"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/reporting"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/voucher"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/money"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
)

// ReportResult is the REST reporting endpoint's outcome: either a pack or the
// reference's {"status":"ERROR","reason":...} result for an unknown entity.
type ReportResult struct {
	Pack   *reporting.Pack
	Status string
	Reason string
}

// GenerateReport assembles the standalone working-paper pack from persisted
// rows, mirroring mcp_server.generate_three_statements_reporting.
func GenerateReport(ctx context.Context, st store.Store, entityCode, period string) (*ReportResult, error) {
	entity, err := st.Entity(ctx, entityCode)
	if err != nil {
		if store.KindOf(err) == store.KindEntityNotFound {
			return &ReportResult{Status: "ERROR", Reason: "Unknown entity_code: " + entityCode}, nil
		}
		return nil, err
	}
	bounds, err := ledger.PeriodBounds(period)
	if err != nil {
		return nil, err
	}
	structure, err := reporting.ParseLegalStructure(entity.EntityStructure)
	if err != nil {
		return nil, err
	}
	chart, lines, err := reportLedger(ctx, st, entityCode)
	if err != nil {
		return nil, err
	}
	rows, err := ledger.TrialBalanceReportRows(chart, lines, entityCode, period)
	if err != nil {
		return nil, err
	}
	splitsRaw, err := st.PersonalSplits(ctx, entityCode)
	if err != nil {
		return nil, err
	}
	postedSplits := make([]reporting.PackSplit, 0, len(splitsRaw))
	for _, raw := range splitsRaw {
		var p reporting.PackSplit
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		var journalID string
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err == nil {
			journalID, _ = obj["journal_id"].(string)
		}
		if journalID != "" {
			if snap, err := st.Journal(ctx, journalID); err == nil {
				var status string
				_ = json.Unmarshal(snap["status"], &status)
				if status != "POSTED" {
					continue
				}
			} else {
				continue
			}
		}
		postedSplits = append(postedSplits, p)
	}
	ajesRaw, err := st.CustomAJEs(ctx, entityCode)
	if err != nil {
		return nil, err
	}
	ajes := make([]reporting.CustomAJE, len(ajesRaw))
	pack, err := reporting.GeneratePack(reporting.PackInput{
		EntityCode:      entityCode,
		LegalName:       entity.LegalName,
		Structure:       structure,
		Jurisdiction:    entity.Jurisdiction,
		Standard:        entity.AccountingStandard,
		Currency:        entity.Currency,
		Period:          period,
		ReportingStatus: entity.ReportingStatus,
		Rows:            rows,
		PersonalSplits:  postedSplits,
		CustomAJEs:      ajes,
		CashFlow:        &reporting.PackCashFlowSource{Chart: chart, Lines: lines, Start: bounds.Start, End: bounds.End},
	})
	if err != nil {
		return nil, err
	}
	return &ReportResult{Pack: pack}, nil
}

func trialBalanceReportRows(ctx context.Context, st store.Store, entityCode, period string) ([]ledger.TrialBalanceReportRow, error) {
	chart, lines, err := reportLedger(ctx, st, entityCode)
	if err != nil {
		return nil, err
	}
	return ledger.TrialBalanceReportRows(chart, lines, entityCode, period)
}

// reportLedger loads the chart and the posted lines a report reads.
func reportLedger(ctx context.Context, st store.Store, entityCode string) ([]ledger.Account, []ledger.Line, error) {
	chart, err := st.Chart(ctx, entityCode, true)
	if err != nil {
		return nil, nil, err
	}
	rows, err := st.LedgerLines(ctx, store.LedgerLinesQuery{EntityCode: entityCode})
	if err != nil {
		return nil, nil, err
	}
	lines := make([]ledger.Line, 0, len(rows))
	for _, r := range rows {
		l, err := LedgerLineOf(r)
		if err != nil {
			return nil, nil, err
		}
		lines = append(lines, l)
	}
	return chart, lines, nil
}

// LedgerLineOf converts a persisted ledger row to the pure ledger value.
func LedgerLineOf(r voucher.LedgerLine) (ledger.Line, error) {
	var err error
	line := ledger.Line{
		LineID: r.LineID, JournalID: r.JournalID, EntityCode: r.EntityCode,
		LineNumber: int(r.LineNumber), AccountCode: r.AccountCode,
		AccountName: r.AccountName, PeriodCode: r.PeriodCode,
		EntryLayer: r.EntryLayer, AccountingDate: r.AccountingDate,
		TxCurrency: r.TxCurrency, ExchangeRate: r.ExchangeRate,
		CounterpartyID: r.CounterpartyID, CounterpartyName: r.CounterpartyName,
		TaxCodeID: r.TaxCodeID, BusinessUsePct: r.BusinessUsePct,
		StatementRef: r.StatementRef, Memo: r.Memo,
	}
	if line.TxDebit, err = money.Parse(r.TxDebit); err != nil {
		return ledger.Line{}, fmt.Errorf("app: line tx_debit: %w", err)
	}
	if line.TxCredit, err = money.Parse(r.TxCredit); err != nil {
		return ledger.Line{}, fmt.Errorf("app: line tx_credit: %w", err)
	}
	if line.FuncDebit, err = money.Parse(r.FuncDebit); err != nil {
		return ledger.Line{}, fmt.Errorf("app: line func_debit: %w", err)
	}
	if line.FuncCredit, err = money.Parse(r.FuncCredit); err != nil {
		return ledger.Line{}, fmt.Errorf("app: line func_credit: %w", err)
	}
	return line, nil
}
