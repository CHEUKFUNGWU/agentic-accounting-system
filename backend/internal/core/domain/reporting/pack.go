package reporting

import (
	"fmt"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/ledger"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/money"
)

// The full standalone working-paper pack (ADR-0002 §3 P3): the port of
// StandaloneWorkingPaperEngine.generate_reporting_pack — the trial-balance
// serialization, the three statements, the statutory tax schedule, the
// drill-down detail schedules, the close-readiness checklist, the OPC/SME
// compliance checks, the consistency proofs and the KPI summary, assembled
// exactly as the reference assembles them.
//
// Parity conditions (the same exclusions the P1 statement slices carry,
// documented in tools/gen_reporting.py and statements.go):
//   - BL-14: the P&L bands are the window's activity; the reference's pack
//     reads all-time adjusted endings. Both agree when every P&L row's
//     opening is zero — the fixture condition. Where the reference keeps a
//     cumulative figure (the balance-sheet equity, the consistency proof,
//     the KPI net profit), the assembly uses the cumulative chain
//     (AllTimeProfit) exactly as the reference names it. The margin
//     percentages stay window-based (marginPcts) — under the parity
//     condition the two bases coincide, and the window base is the decided
//     SRC-0027 semantics the statements carry.
//   - BL-20: the pack's statutory tax schedule keeps the reference's
//     output-side boxes but reports zero input-tax credits and no AU
//     fallback. The fixtures seed a zero prepayment balance, which makes
//     the reference's fabricated credit boxes render "0.0000" — equal to
//     the corrected schedule — so the full pack stays byte-identical by
//     construction. The defect scenarios live only in the TestBL20_*
//     regressions.
//   - BL-12/18: the pack's cash flow is the reference's own trial-balance
//     delta derivation (section 4), NOT the transaction-level classified
//     cash flow of cashflow.go — two different derivations of the same
//     statement; the pack parity surface is the reference's.

// PackSplit is one personal/business apportionment record. The reference
// reads only `personal_amount` off each entry (and the list's length): a
// MISSING key reads as "0", but a present null/empty/garbage value raises —
// the pointer keeps the two apart, so a silently-zero split is impossible.
type PackSplit struct {
	PersonalAmount *string `json:"personal_amount"`
}

// CustomAJE is one opaque custom adjusting-entry record; the pack counts
// them and never reads fields. The operating-expense figure comes from the
// posted ledger, so the note says that the AJEs are logged, not that the
// figure includes them (REQ-0035 review P3-14: an AJE counts in the figure
// only once its journal posts).
type CustomAJE struct{}

// PackInput is everything generate_reporting_pack reads.
type PackInput struct {
	EntityCode      string
	LegalName       string
	Structure       LegalStructure
	Jurisdiction    string
	Standard        string // accounting_standard
	Currency        string
	Period          string
	ReportingStatus string // "READY" or "REVIEWED_AND_LOCKED"
	Rows            []ledger.TrialBalanceReportRow
	PersonalSplits  []PackSplit
	CustomAJEs      []CustomAJE
	// CashFlow, when set, builds the pack's cash flow statement on actual
	// cash legs (CashFlowStatement, the BL-12/BL-18 fix) instead of the
	// trial-balance deltas (REQ-0035 review P1-11). Every production caller
	// sets it; the delta derivation remains for row-only callers.
	CashFlow *PackCashFlowSource
}

// PackCashFlowSource is the ledger a pack's cash flow statement reads: the
// chart, the posted lines and the statement window.
type PackCashFlowSource struct {
	Chart      []ledger.Account
	Lines      []ledger.Line
	Start, End string
}

// DetailScheduleItem is one row of a drill-down schedule.
type DetailScheduleItem struct {
	Item   string      `json:"item"`
	Amount money.Money `json:"amount"`
	Note   string      `json:"note"`
}

// DetailSchedule is one drill-down schedule (the reference's
// detail_schedules entries). reconciliation_status exists only on the
// schedules the reference gives it to (CASH/AR/AP) — omitempty keeps the
// others' JSON free of the key; the nullable balances cross as null.
type DetailSchedule struct {
	StatementRef         string               `json:"statement_ref"`
	Title                string               `json:"title"`
	GLBalance            money.Money          `json:"gl_balance"`
	SubledgerBalance     *money.Money         `json:"subledger_balance"`
	ReconciliationStatus string               `json:"reconciliation_status,omitempty"`
	Variance             money.Money          `json:"variance"`
	PreparedBy           string               `json:"prepared_by"`
	ReviewedBy           string               `json:"reviewed_by"`
	Note                 string               `json:"note"`
	EvidenceSHA256       *string              `json:"evidence_sha256"`
	AgentReasoning       string               `json:"agent_reasoning"`
	Items                []DetailScheduleItem `json:"items"`
}

// CloseChecklistStep is one month-end close-readiness step. note exists
// only on step 1 in the reference.
type CloseChecklistStep struct {
	Step         int    `json:"step"`
	Code         string `json:"code"`
	Title        string `json:"title"`
	StatementRef string `json:"statement_ref"`
	Agent        string `json:"agent"`
	Status       string `json:"status"`
	Note         string `json:"note,omitempty"`
}

// ComplianceCheck is one OPC/SME compliance finding.
type ComplianceCheck struct {
	Rule   string `json:"rule"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

// KPISummary is the pack's KPI strip.
type KPISummary struct {
	TotalRevenue       money.Money `json:"total_revenue"`
	NetProfit          money.Money `json:"net_profit"`
	GrossMarginPct     string      `json:"gross_margin_pct"`
	NetMarginPct       string      `json:"net_margin_pct"`
	EndingCash         money.Money `json:"ending_cash"`
	TaxReserveRequired money.Money `json:"tax_reserve_required"`
	SafeToSpendCash    money.Money `json:"safe_to_spend_cash"`
	DirectorLoanNet    money.Money `json:"director_loan_net"`
	DirectorLoanStatus string      `json:"director_loan_status"`
}

// Pack is the complete ReportingPack wire form.
type Pack struct {
	EntityCode                string                     `json:"entity_code"`
	LegalName                 string                     `json:"legal_name"`
	EntityStructure           string                     `json:"entity_structure"`
	Jurisdiction              string                     `json:"jurisdiction"`
	AccountingStandard        string                     `json:"accounting_standard"`
	Currency                  string                     `json:"currency"`
	Period                    string                     `json:"period"`
	ReportingStatus           string                     `json:"reporting_status"`
	TrialBalanceRows          []TrialBalanceRowView      `json:"trial_balance_rows"`
	TrialBalanceTotals        TrialBalanceTotals         `json:"trial_balance_totals"`
	IncomeStatement           *IncomeStatementReport     `json:"income_statement"`
	BalanceSheet              *BalanceSheetReport        `json:"balance_sheet"`
	CashFlowStatement         *CashFlowStatementReport   `json:"cash_flow_statement"`
	DetailSchedules           map[string]*DetailSchedule `json:"detail_schedules"`
	StatutoryTaxSchedule      *StatutoryTaxReport        `json:"statutory_tax_schedule"`
	CloseChecklist            []CloseChecklistStep       `json:"close_checklist"`
	OPCAndSMEComplianceChecks []ComplianceCheck          `json:"opc_and_sme_compliance_checks"`
	ConsistencyChecks         *ConsistencyCheckReport    `json:"consistency_checks"`
	KPISummary                *KPISummary                `json:"kpi_summary"`
}

// GeneratePack assembles the full pack. Every section runs in the
// reference's order; a section failure aborts the pack (fail closed — a
// half-built pack is never returned).
func GeneratePack(in PackInput) (*Pack, error) {
	comp, err := CompileTrialBalance(in.Rows)
	if err != nil {
		return nil, err
	}
	f, err := DeriveFigures(in.Rows)
	if err != nil {
		return nil, err
	}
	is, err := IncomeStatement(f, in.Period, in.Currency)
	if err != nil {
		return nil, err
	}
	bs, err := BalanceSheet(f, in.Structure, in.Period, in.Currency)
	if err != nil {
		return nil, err
	}
	// The pack's consistency proofs read computed_ending_cash from the cash
	// flow statement built here: the ledger-based statement when the caller
	// passes CashFlow (every production caller, REQ-0035 review P1-11), the
	// trial-balance-delta derivation otherwise.
	var cf *CashFlowStatementReport
	if in.CashFlow != nil {
		cf, err = CashFlowStatement(in.CashFlow.Chart, in.CashFlow.Lines, in.CashFlow.Start, in.CashFlow.End, in.Period, in.Currency)
	} else {
		cf, err = PackCashFlowStatement(f, in.Period, in.Currency)
	}
	if err != nil {
		return nil, err
	}
	computedEnding := cf.EndingCashBalance
	// BL-20: the pack's tax schedule carries the corrected boxes; the
	// schedule's warnings (input-tax pending, not filing ready) are
	// deliberately dropped here — the reference's pack has no warnings field
	// — and the P5 transport envelope reattaches them outside the parity
	// surface.
	tax, _, err := StatutoryTaxSchedule(f, in.Jurisdiction)
	if err != nil {
		return nil, err
	}
	checks, err := buildConsistencyChecks(comp, f, computedEnding)
	if err != nil {
		return nil, err
	}
	schedules, err := packDetailSchedules(in, comp, f, tax)
	if err != nil {
		return nil, err
	}
	compliance, err := complianceChecks(in, f)
	if err != nil {
		return nil, err
	}
	// Alias sub-refs to their parent schedule so any badge click resolves
	// cleanly (the reference's trailing loop).
	for _, alias := range []string{"PL-10", "PL-20", "PL-40"} {
		schedules[alias] = schedules["PL"]
	}
	kpi, err := packKPISummary(in, f)
	if err != nil {
		return nil, err
	}
	return &Pack{
		EntityCode:                in.EntityCode,
		LegalName:                 in.LegalName,
		EntityStructure:           string(in.Structure),
		Jurisdiction:              in.Jurisdiction,
		AccountingStandard:        in.Standard,
		Currency:                  in.Currency,
		Period:                    in.Period,
		ReportingStatus:           in.ReportingStatus,
		TrialBalanceRows:          comp.Rows,
		TrialBalanceTotals:        comp.Totals,
		IncomeStatement:           is,
		BalanceSheet:              bs,
		CashFlowStatement:         cf,
		DetailSchedules:           schedules,
		StatutoryTaxSchedule:      tax,
		CloseChecklist:            packCloseChecklist(in, f),
		OPCAndSMEComplianceChecks: compliance,
		ConsistencyChecks:         checks,
		KPISummary:                kpi,
	}, nil
}

// packOperatingNet is section 4's cf_operating: the period profit plus
// depreciation, less the working-capital movements — one q4 over the whole
// chain, exactly as the reference writes the expression.
func packOperatingNet(f *WindowFigures) (money.Money, error) {
	return q4(f.WindowNetProfit.Add(f.TotalDep).
		Sub(f.DeltaAR).Sub(f.DeltaPrepay).Add(f.DeltaAP).Add(f.DeltaTax))
}

// packCapexOutflow is section 4's capex_outflow: q4 of the negated FA cost
// movement (the reference's unary minus).
func packCapexOutflow(f *WindowFigures) (money.Money, error) {
	move, err := q4(f.GrossFixedAssets.Sub(f.OpeningFA))
	if err != nil {
		return money.Money{}, err
	}
	return negDisplay(move), nil
}

// The detail schedules' fixed reviewer/agent annotations (the reference's
// literals; one definition each so a reference rename updates everywhere).
const (
	detailPreparedBy = "bookkeeper-maker-01"
	detailReviewedBy = "controller-checker-01"
)

// The cash-flow line labels are frozen wire strings shared by BOTH
// derivations — the transaction-level classified statement (cashflow.go)
// and the pack's trial-balance-delta statement — so the two surfaces
// cannot drift on a rename.
const (
	cfLabelNetProfit      = "Net Profit for the Period (本期淨利)"
	cfLabelDepAddBack     = "Add back: Depreciation & Amortization (加：折舊及攤銷)"
	cfLabelARMovement     = "Increase / Decrease in Accounts Receivable (應收賬款變動)"
	cfLabelPrepayMovement = "Increase / Decrease in Prepayments & Input Tax (預付及留抵稅額變動)"
	cfLabelAPMovement     = "Increase / Decrease in Payables & Accruals (應付及應計費用變動)"
	cfLabelTaxMovement    = "Increase / Decrease in Statutory Taxes Payable (應交稅費變動)"
	cfLabelCollected      = "Cash Received from Customers (銷售商品、提供勞務收到的現金)"
	cfLabelPaidSuppliers  = "Cash Paid to Suppliers & Employees (購買商品、接受勞務及營運支付的現金)"
	cfLabelPaidTaxes      = "Cash Paid for Taxes & Levies (支付的各項稅費)"
	cfLabelCapex          = "Payments for Property, Plant & Equipment (購建固定資產支付的現金)"
	cfLabelCapital        = "Capital Contributions / Dividends (吸收投資或分配股利)"
	cfLabelDirectorLoan   = "Net Director's Loan / Owner Drawings Movement (股東/業主往來資金變動)"
)

// packSplitTotal is the reference's raw exact sum of the personal amounts
// (Decimal(str(x.get("personal_amount", "0"))), quantized nowhere); both
// the DIRECTOR schedule and the APPLIED compliance detail render it. A
// missing amount reads as "0"; a present null/empty/garbage value fails the
// pack (the reference's Decimal(str(None)) raises) — a silently-zero split
// would understate the owner's drawings.
func packSplitTotal(splits []PackSplit) (money.Money, error) {
	total := zeroQ4
	for _, split := range splits {
		if split.PersonalAmount == nil {
			continue // the reference's .get(key, "0") default
		}
		parsed, err := money.Parse(*split.PersonalAmount)
		if err != nil {
			return money.Money{}, fmt.Errorf("personal split amount %q: %w", *split.PersonalAmount, err)
		}
		total = total.Add(parsed)
	}
	return total, nil
}

// PackCashFlowStatement ports section 4: the pack's cash flow derived from
// the trial-balance rows (period movements and openings) — the reference's
// indirect + direct-memo + three-activity shape.
func PackCashFlowStatement(f *WindowFigures, period, currency string) (*CashFlowStatementReport, error) {
	opNet, err := packOperatingNet(f)
	if err != nil {
		return nil, err
	}
	capex, err := packCapexOutflow(f)
	if err != nil {
		return nil, err
	}
	net, err := q4(opNet.Add(capex).Add(f.CapitalOrDrawingsDelta).Add(f.DirLoanCashImpact))
	if err != nil {
		return nil, err
	}
	computedEnding, err := q4(f.OpeningCash.Add(net))
	if err != nil {
		return nil, err
	}
	collected, err := q4(f.TotalRevenue.Sub(f.DeltaAR))
	if err != nil {
		return nil, err
	}
	paidSupplies, err := q4(f.TotalCOGS.Add(f.TotalOpex).Add(f.DeltaPrepay).Sub(f.DeltaAP))
	if err != nil {
		return nil, err
	}
	paidTaxes, err := q4(f.TaxExpense.Sub(f.DeltaTax))
	if err != nil {
		return nil, err
	}
	finNet, err := q4(f.CapitalOrDrawingsDelta.Add(f.DirLoanCashImpact))
	if err != nil {
		return nil, err
	}
	indirect := []CFLine{
		{StatementRef: "PL", Label: cfLabelNetProfit, Amount: f.WindowNetProfit},
		{StatementRef: "FA", Label: cfLabelDepAddBack, Amount: f.TotalDep},
		{StatementRef: "AR", Label: cfLabelARMovement, Amount: negDisplay(f.DeltaAR)},
		{StatementRef: "PREPAY", Label: cfLabelPrepayMovement, Amount: negDisplay(f.DeltaPrepay)},
		{StatementRef: "AP", Label: cfLabelAPMovement, Amount: f.DeltaAP},
		{StatementRef: "TAX", Label: cfLabelTaxMovement, Amount: f.DeltaTax},
	}
	memo := []CFLine{
		{StatementRef: "AR", Label: cfLabelCollected, Amount: collected},
		{StatementRef: "AP", Label: cfLabelPaidSuppliers, Amount: negDisplay(paidSupplies)},
		{StatementRef: "TAX", Label: cfLabelPaidTaxes, Amount: negDisplay(paidTaxes)},
	}
	return &CashFlowStatementReport{
		StatementCode:                  "CF",
		Period:                         period,
		Currency:                       currency,
		IndirectMethodOperating:        indirect,
		DirectMethodOperatingMemo:      memo,
		NetCashFromOperatingActivities: opNet,
		InvestingActivities: []CFLine{
			{StatementRef: "FA", Label: cfLabelCapex, Amount: capex},
		},
		NetCashFromInvestingActivities: capex,
		FinancingActivities: []CFLine{
			{StatementRef: "EQ", Label: cfLabelCapital, Amount: f.CapitalOrDrawingsDelta},
			{StatementRef: "DIRECTOR", Label: cfLabelDirectorLoan, Amount: f.DirLoanCashImpact},
		},
		NetCashFromFinancingActivities: finNet,
		NetIncreaseInCash:              net,
		OpeningCashBalance:             f.OpeningCash,
		EndingCashBalance:              computedEnding,
	}, nil
}

// packDetailSchedules ports section 6: the drill-down schedules with their
// fixed reviewer/agent annotations and the reference's exact conditional
// lines.
func packDetailSchedules(in PackInput, comp *TrialBalanceCompilation, f *WindowFigures, tax *StatutoryTaxReport) (map[string]*DetailSchedule, error) {
	// Row-level sums the figures do not carry: the prepay and AP adjustment
	// credits, each q4'ed after the reference's sum.
	var prepayAJECredit, apAJECredit money.Money
	for _, row := range in.Rows {
		switch row.FSCategory {
		case "PREPAY_TAX":
			prepayAJECredit = prepayAJECredit.Add(row.AdjustmentCredit)
		case "AP_ACCRUAL":
			apAJECredit = apAJECredit.Add(row.AdjustmentCredit)
		}
	}
	var err error
	if prepayAJECredit, err = q4(prepayAJECredit); err != nil {
		return nil, err
	}
	if apAJECredit, err = q4(apAJECredit); err != nil {
		return nil, err
	}
	// The personal-split total is the reference's raw exact sum — quantized
	// nowhere before it renders into the DIRECTOR schedule and the APPLIED
	// compliance detail.
	splitTotal, err := packSplitTotal(in.PersonalSplits)
	if err != nil {
		return nil, err
	}
	prepayOpNet, err := q4(f.EndingPrepay.Sub(f.OpeningPrepay).Add(prepayAJECredit))
	if err != nil {
		return nil, err
	}
	apOpNet, err := q4(f.EndingAPAccruals.Sub(f.OpeningAP).Sub(apAJECredit))
	if err != nil {
		return nil, err
	}
	otherDirLoan, err := q4(f.DirLoanNet.Sub(f.OpeningDirLoan).Sub(splitTotal))
	if err != nil {
		return nil, err
	}
	collected, err := q4(f.TotalRevenue.Sub(f.DeltaAR))
	if err != nil {
		return nil, err
	}
	capex, err := packCapexOutflow(f)
	if err != nil {
		return nil, err
	}
	gm, nm, err := marginPcts(f)
	if err != nil {
		return nil, err
	}
	depAndTax, err := q4(f.TotalDep.Add(f.TaxExpense))
	if err != nil {
		return nil, err
	}
	zero := zeroQ4
	value := func(m money.Money) *money.Money { return &m }
	directLoanNote := "Net Credit Balance (Company owes Founder - Compliant)"
	if f.DirLoanNet.Cmp(zeroNum) > 0 {
		directLoanNote = "Debit Director Loan - Review Division 7A / PRC Art. 23"
	}
	schedules := map[string]*DetailSchedule{
		"CASH": {
			StatementRef:         "CASH",
			Title:                "Cash & Bank Reconciliation Schedule (貨幣資金與銀行調節)",
			GLBalance:            f.EndingCash,
			SubledgerBalance:     nil,
			ReconciliationStatus: "NOT_PERFORMED",
			Variance:             zero,
			PreparedBy:           detailPreparedBy,
			ReviewedBy:           detailReviewedBy,
			Note:                 "GL Cash Tied to Statement of Cash Flows; External Bank Feed NOT_PERFORMED (Standalone Desktop Mode)",
			AgentReasoning: "Internal General Ledger cash accounts reconciled against Statement of Cash Flows operating, " +
				"investing, and financing movements. External open banking feed and bank statement PDF OCR " +
				"are not connected in standalone offline desktop mode; manual bank reconciliation is required.",
			Items: []DetailScheduleItem{
				{Item: "Opening Bank Balance (1110)", Amount: f.OpeningCash, Note: "Agreed to prior period opening GL"},
				{Item: "Customer Receipts Reconciled", Amount: collected, Note: "Operating cash inflows from GL revenue/AR"},
				{Item: "Supplier & Operating Outflows", Amount: negDisplay(comp.Totals.TotalPeriodCredit), Note: "Includes mixed expense payments and supplier disbursements"},
				{Item: "Ending Reconciled Bank Balance", Amount: f.EndingCash, Note: "GL ending balance; manual statement tie-out pending"},
			},
		},
		"AR": {
			StatementRef:         "AR",
			Title:                "Accounts Receivable & Aging Schedule (應收賬款及賬齡分析)",
			GLBalance:            f.EndingAR,
			SubledgerBalance:     nil,
			ReconciliationStatus: "GL_CONTROL_ACCOUNT_ONLY",
			Variance:             zero,
			PreparedBy:           detailPreparedBy,
			ReviewedBy:           detailReviewedBy,
			Note:                 "GL control account 1210 agreed; External Invoicing Aging Feed NOT_INTEGRATED",
			AgentReasoning: "Trade AR control account balances tied to General Ledger trial balance. " +
				"Automated debtor sub-ledger aging and ECL calculation not performed due to absence of external CRM/ERP sync.",
			Items: []DetailScheduleItem{
				{Item: "GL Trade Accounts Receivable Ending", Amount: f.EndingAR, Note: "Current balance in Account 1210"},
			},
		},
		"PREPAY": {
			StatementRef:     "PREPAY",
			Title:            "Prepayments & Input VAT/GST Schedule (預付費用攤銷與進項稅額)",
			GLBalance:        f.EndingPrepay,
			SubledgerBalance: value(f.EndingPrepay),
			Variance:         zero,
			PreparedBy:       detailPreparedBy,
			ReviewedBy:       detailReviewedBy,
			Note:             "Prepaid amortization AJE posted & Input Tax verified against GL",
			AgentReasoning:   "Amortized prepayments and verified recoverable GST/VAT input tax on business expenses.",
			Items: []DetailScheduleItem{
				{Item: "Opening Prepayments & Input Tax", Amount: f.OpeningPrepay, Note: "Opening balance in accounts 1410/1420"},
				{Item: "Period Input Tax & Additions", Amount: prepayOpNet, Note: "Operating additions and recoverable tax"},
				{Item: "Less: Month-End Prepaid Amortization (AJE)", Amount: negDisplay(prepayAJECredit), Note: "Recognized in operating expenses"},
				{Item: "Ending Prepayments & Input Tax", Amount: f.EndingPrepay, Note: "Agrees to Balance Sheet current assets"},
			},
		},
		"DIRECTOR": {
			StatementRef:     "DIRECTOR",
			Title:            "Director's Loan & Owner Drawings Schedule (股東/董事往來與公私混用拆分)",
			GLBalance:        f.DirLoanNet,
			SubledgerBalance: value(f.DirLoanNet),
			Variance:         zero,
			PreparedBy:       detailPreparedBy,
			ReviewedBy:       detailReviewedBy,
			Note:             directLoanNote,
			AgentReasoning: "Automatically isolated non-business portions of mixed expenses into Account 2190 (DD) " +
				"so personal spending never pollutes P&L expenses or input VAT/GST claims.",
			Items: []DetailScheduleItem{
				{Item: "Opening Founder Advance / Loan Net", Amount: f.OpeningDirLoan, Note: "Opening GL balance in Account 2190"},
				{Item: fmt.Sprintf("Personal Portion of Posted Mixed Expenses (%d tx)", len(in.PersonalSplits)), Amount: splitTotal, Note: "Excluded from P&L & Input GST/VAT"},
				{Item: "Ending net balance (+Due from Owner / -Owed to Owner)", Amount: f.DirLoanNet, Note: "Flows to Balance Sheet"},
			},
		},
		"FA": {
			StatementRef:     "FA",
			Title:            "Fixed Assets & Depreciation Roll-Forward Schedule (固定資產及折舊明細表)",
			GLBalance:        f.NetBookValueFA,
			SubledgerBalance: value(f.NetBookValueFA),
			Variance:         zero,
			PreparedBy:       detailPreparedBy,
			ReviewedBy:       detailReviewedBy,
			Note:             "Fixed Asset Gross Cost and Depreciation roll-forward agrees to GL and Investing Cash Flow",
			AgentReasoning:   "Calculated monthly depreciation across equipment and verified gross additions against investing cash outflows.",
			Items: []DetailScheduleItem{
				{Item: "Opening Cost (1610)", Amount: f.OpeningFA, Note: "Opening gross fixed assets"},
				{Item: "Period CapEx Additions", Amount: negDisplay(capex), Note: "Agreed to Investing Cash Flow"},
				{Item: "Ending Gross Cost", Amount: f.GrossFixedAssets, Note: "FA-COST"},
				{Item: "Accumulated Depreciation (incl. Period AJE)", Amount: f.AccumDepreciation, Note: "FA-ACCUM"},
				{Item: "Ending Net Book Value (NBV)", Amount: f.NetBookValueFA, Note: "Agreed to Balance Sheet"},
			},
		},
		"AP": {
			StatementRef:         "AP",
			Title:                "Accounts Payable & Accrued Expenses Schedule (應付賬款及月底應計費用)",
			GLBalance:            negDisplay(f.EndingAPAccruals),
			SubledgerBalance:     nil,
			ReconciliationStatus: "GL_CONTROL_ACCOUNT_ONLY",
			Variance:             zero,
			PreparedBy:           detailPreparedBy,
			ReviewedBy:           detailReviewedBy,
			Note:                 "AP & Accruals GL balance verified; 3-Way PO/Invoice Matching: NOT_PERFORMED",
			AgentReasoning:       "Reconciled open vendor payables and accrued expenses in GL. External 3-way PO/Invoice/GRN matching not performed.",
			Items: []DetailScheduleItem{
				{Item: "Opening AP & Accruals", Amount: f.OpeningAP, Note: "Opening GL balance"},
				{Item: "Period AP Invoices & Operating Movements", Amount: apOpNet, Note: "Net vendor billings and disbursements"},
				{Item: "Month-End Accrued Expenses (AJE)", Amount: apAJECredit, Note: "Unbilled accruals"},
				{Item: "Ending Accounts Payable & Accrued Expenses", Amount: f.EndingAPAccruals, Note: "Agreed to Balance Sheet current liabilities"},
			},
		},
		"TAX": {
			StatementRef:     "TAX",
			Title:            fmt.Sprintf("Statutory Tax schedule (%s)", tax.ReturnFormName),
			GLBalance:        negDisplay(f.EndingTaxPayable),
			SubledgerBalance: value(negDisplay(f.EndingTaxPayable)),
			Variance:         zero,
			PreparedBy:       detailPreparedBy,
			ReviewedBy:       detailReviewedBy,
			Note:             tax.ReliefApplied,
			AgentReasoning: fmt.Sprintf("Computed indirect tax (VAT/GST/Use Tax) and statutory tax provision under %s SME rules.",
				in.Jurisdiction),
		},
		"EQ": {
			StatementRef:     "EQ",
			Title:            "Share Capital / Owner's Equity & Retained Earnings Roll-Forward (權益變動)",
			GLBalance:        negDisplay(f.TotalEquity),
			SubledgerBalance: value(negDisplay(f.TotalEquity)),
			Variance:         zero,
			PreparedBy:       detailPreparedBy,
			ReviewedBy:       detailReviewedBy,
			Note:             "Net Profit from PL reconciled to Ending Equity",
			AgentReasoning:   "Verified opening share/owner capital plus current period net profit tie out to Balance Sheet Equity.",
			Items: []DetailScheduleItem{
				{Item: "Opening Share / Owner Capital & Retained Surplus", Amount: f.OpeningEquityAndCapital, Note: "Agreed to statutory register"},
				{Item: "Current Period Net Profit (from PL)", Amount: f.AllTimeProfit, Note: "Automatic P&L close-out"},
				{Item: "Ending Total Equity", Amount: f.TotalEquity, Note: "Agreed to Balance Sheet"},
			},
		},
		"PL": {
			StatementRef:     "PL",
			Title:            "Income Statement schedule (損益表收入與成本費用彙總)",
			GLBalance:        f.AllTimeProfit,
			SubledgerBalance: value(f.AllTimeProfit),
			Variance:         zero,
			PreparedBy:       detailPreparedBy,
			ReviewedBy:       detailReviewedBy,
			Note:             "Cut-off tested; personal expenses excluded",
			AgentReasoning:   "Verified revenue cut-off and confirmed all month-end depreciation, prepaid amortization, and accrual AJEs are reflected.",
			Items: []DetailScheduleItem{
				{Item: "Total Revenue (PL-10)", Amount: f.TotalRevenue, Note: fmt.Sprintf("Gross Margin %s", gm)},
				{Item: "Direct COGS (PL-20)", Amount: negDisplay(f.TotalCOGS), Note: "Cloud GPU & LLM API tokens"},
				{Item: "Operating Expenses (PL-40)", Amount: negDisplay(f.TotalOpex), Note: fmt.Sprintf("From the posted ledger (%d custom AJE(s) logged)", len(in.CustomAJEs))},
				{Item: "Depreciation & Tax", Amount: negDisplay(depAndTax), Note: "Month-end provisions"},
				{Item: "Net Profit for the Period", Amount: f.AllTimeProfit, Note: fmt.Sprintf("Net Margin %s", nm)},
			},
		},
	}
	// The TAX schedule's items render the filing boxes in the reference's
	// declared order (the boxOrder the schedule records as it builds them).
	taxItems := make([]DetailScheduleItem, 0, len(tax.boxOrder))
	for _, name := range tax.boxOrder {
		taxItems = append(taxItems, DetailScheduleItem{
			Item:   name,
			Amount: tax.FilingBoxes[name],
			Note:   fmt.Sprintf("%s Statutory Return Box", in.Jurisdiction),
		})
	}
	schedules["TAX"].Items = taxItems
	// The DIRECTOR schedule's conditional line appears third — between the
	// personal portion and the ending balance — only when the residual
	// movements are non-zero.
	if otherDirLoan.Cmp(zeroNum) != 0 {
		items := schedules["DIRECTOR"].Items
		ending := items[len(items)-1]
		items = items[:len(items)-1]
		items = append(items, DetailScheduleItem{
			Item:   "Other Movements / Disallowances",
			Amount: otherDirLoan,
			Note:   "Direct settlements & adjustments",
		}, ending)
		schedules["DIRECTOR"].Items = items
	}
	return schedules, nil
}

// packCloseChecklist ports section 8: the six fixed steps; step 2 warns on
// an overdrawn director loan and step 6 reads the pack's reporting status.
func packCloseChecklist(in PackInput, f *WindowFigures) []CloseChecklistStep {
	step2 := "COMPLETED"
	if f.DirLoanAsset.Cmp(zeroNum) > 0 {
		step2 = "WARNING"
	}
	step6 := "PENDING"
	if in.ReportingStatus == "REVIEWED_AND_LOCKED" {
		step6 = "COMPLETED"
	}
	return []CloseChecklistStep{
		{Step: 1, Code: "BANK_REC_WP_A", Title: "Bank Feeds Reconciled to Statement (銀行流水對賬)", StatementRef: "CASH",
			Agent: detailPreparedBy, Status: "NOT_PERFORMED",
			Note: "Open Banking live feed not integrated in desktop standalone mode. Manual bank reconciliation required."},
		{Step: 2, Code: "OWNER_SPLIT_WP_DD", Title: "Mixed Personal/Business Expenses Apportioned (公私混用費用拆分與股東往來檢核)", StatementRef: "DIRECTOR",
			Agent: detailPreparedBy, Status: step2},
		{Step: 3, Code: "PREPAY_FA_AJE_WP_CF", Title: "Prepayments & Fixed Asset Depreciation AJEs Posted (預付攤銷與折舊提列)", StatementRef: "FA",
			Agent: detailPreparedBy, Status: "COMPLETED"},
		{Step: 4, Code: "STATUTORY_TAX_WP_CC", Title: fmt.Sprintf("Statutory Tax & %s Return Boxes Verified (稅務申報與預留稅款計算)", in.Jurisdiction), StatementRef: "TAX",
			Agent: detailPreparedBy, Status: "COMPLETED"},
		{Step: 5, Code: "THREE_STMT_PROOF", Title: "Balance check: trial balance, balance sheet equation, cash flow (三大報表平衡與現金流量勾稽)", StatementRef: "BS",
			Agent: detailReviewedBy, Status: "COMPLETED"},
		{Step: 6, Code: "CPA_FINAL_LOCK", Title: "Human CPA / Founder Final Sign-Off & Period Lock (會計師/創辦人簽核封存)", StatementRef: "EQ",
			Agent: "Griffin (CPA)", Status: step6},
	}
}

// complianceChecks ports section 7: the OPC director-loan governance checks
// per jurisdiction and the personal-split apportionment record.
func complianceChecks(in PackInput, f *WindowFigures) ([]ComplianceCheck, error) {
	var out []ComplianceCheck
	if in.Structure == StructureOPCLimited {
		var rule, creditDetail, debitDetail string
		switch in.Jurisdiction {
		case "CN":
			rule = "PRC Company Law Art. 23 (新公司法第23條一人公司財產混同檢核)"
			debitDetail = fmt.Sprintf("股東往來呈現借方佔款 (%s %s)，存在公私財產混同連帶責任風險，請於年度審計前清償。", in.Currency, f.DirLoanAsset.String())
			creditDetail = fmt.Sprintf("公私賬務完全分離（DD 貸方餘額 %s %s 為股東墊款），符合新公司法第23條要求。", in.Currency, f.DirLoanLiability.String())
		case "AU":
			rule = "ATO Division 7A (ITAA 1936) Director Loan & SBE Check"
			debitDetail = fmt.Sprintf("Director's Loan has a debit balance of %s %s (DD). Repay or execute a complying Div 7A loan agreement before tax lodgment day.", in.Currency, f.DirLoanAsset.String())
			creditDetail = fmt.Sprintf("Director's Loan is in credit (%s %s owed to founder); zero Division 7A unfranked dividend exposure.", in.Currency, f.DirLoanLiability.String())
		default:
			rule = fmt.Sprintf("%s OPC Director's Current Account Governance (DD)", in.Jurisdiction)
			debitDetail = fmt.Sprintf("Overdrawn Director's Loan of %s %s requires year-end repayment or statutory disclosure.", in.Currency, f.DirLoanAsset.String())
			creditDetail = fmt.Sprintf("Director's Current Account is in credit (%s %s); clean separation of founder & corporate funds.", in.Currency, f.DirLoanLiability.String())
		}
		status := "PASS"
		detail := creditDetail
		if f.DirLoanAsset.Cmp(zeroNum) > 0 {
			status = "WARNING"
			detail = debitDetail
		}
		out = append(out, ComplianceCheck{Rule: rule, Status: status, Detail: detail})
	} else {
		out = append(out, ComplianceCheck{
			Rule:   fmt.Sprintf("%s %s Business Entity & Tax Apportionment Check", in.Jurisdiction, string(in.Structure)),
			Status: "PASS",
			Detail: "Business vs. personal drawings cleanly segregated in DD; statutory small business tax relief applied.",
		})
	}
	if len(in.PersonalSplits) > 0 {
		// The reference renders the raw exact split sum here (no quantize).
		total, err := packSplitTotal(in.PersonalSplits)
		if err != nil {
			return nil, err
		}
		out = append(out, ComplianceCheck{
			Rule:   "Mixed Personal/Business Expense Apportionment (公私混用費用自動拆賬)",
			Status: "APPLIED",
			Detail: fmt.Sprintf("已自動拆分 %d 筆公私混用支出；私人比例 (%s %s) 已剔除於損益表與進項稅額之外，並計入 DD（股東/業主往來）。",
				len(in.PersonalSplits), in.Currency, total.String()),
		})
	}
	return out, nil
}

// packKPISummary ports section 9.
func packKPISummary(in PackInput, f *WindowFigures) (*KPISummary, error) {
	safeToSpend, err := q4(f.EndingCash.Sub(f.EndingTaxPayable))
	if err != nil {
		return nil, err
	}
	gm, nm, err := marginPcts(f)
	if err != nil {
		return nil, err
	}
	status := "CREDIT_OWED_TO_FOUNDER"
	if f.DirLoanNet.Cmp(zeroNum) > 0 {
		status = "OVERDRAWN_ASSET"
	}
	return &KPISummary{
		TotalRevenue:       f.TotalRevenue,
		NetProfit:          f.AllTimeProfit,
		GrossMarginPct:     gm,
		NetMarginPct:       nm,
		EndingCash:         f.EndingCash,
		TaxReserveRequired: f.EndingTaxPayable,
		SafeToSpendCash:    safeToSpend,
		DirectorLoanNet:    f.DirLoanNet,
		DirectorLoanStatus: status,
	}, nil
}
