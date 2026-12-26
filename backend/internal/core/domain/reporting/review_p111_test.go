package reporting

import (
	"testing"
)

// REQ-0035 review P1-11: the reporting pack's cash flow statement and the
// by-nature breakdown read actual cash legs. On the BL-12 scenario (equipment
// bought on credit) the pack reported investing -5,000 and operating +5,000
// from trial-balance deltas; with the ledger it reports no investing flow.
func TestReviewP111PackCashFlowReadsActualCash(t *testing.T) {
	chart := baseChart()
	lines := bl12Seed()
	rows, err := WindowRows(chart, lines, "2026-10-01", "2026-10-31")
	if err != nil {
		t.Fatal(err)
	}
	in := PackInput{
		EntityCode: "E1", LegalName: "Demo", Structure: StructureOPCLimited,
		Jurisdiction: "AU", Standard: "IFRS", Currency: "AUD", Period: "2026-10",
		ReportingStatus: "READY", Rows: rows,
		CashFlow: &PackCashFlowSource{Chart: chart, Lines: lines, Start: "2026-10-01", End: "2026-10-31"},
	}
	pack, err := GeneratePack(in)
	if err != nil {
		t.Fatal(err)
	}
	cf := pack.CashFlowStatement
	if got := cf.NetCashFromInvestingActivities.String(); got != "0.0000" {
		t.Errorf("investing = %s, want 0.0000 (the purchase was on credit)", got)
	}
	if got := cf.NetCashFromOperatingActivities.String(); got != "-200.0000" {
		t.Errorf("operating = %s, want -200.0000 (only the opex was paid in cash)", got)
	}
	if got := cf.EndingCashBalance.String(); got != "4800.0000" {
		t.Errorf("ending cash = %s, want 4800.0000", got)
	}

	// The legacy derivation, kept for row-only callers, is the defect.
	in.CashFlow = nil
	legacy, err := GeneratePack(in)
	if err != nil {
		t.Fatal(err)
	}
	if got := legacy.CashFlowStatement.NetCashFromInvestingActivities.String(); got != "-5000.0000" {
		t.Fatalf("legacy investing = %s; the test no longer shows the defect it pins", got)
	}
}

// The breakdown's categories: a compound entry contributes only its cash leg.
func TestReviewP111BreakdownCountsOnlyCashLegs(t *testing.T) {
	chart := baseChart()
	lines := append(bl12Seed(),
		tline("J4", 1, "1000", "OPERATIONAL", "2026-10-12", "100.0000", "0.0000"),
		tline("J4", 2, "6100", "OPERATIONAL", "2026-10-12", "50.0000", "0.0000"),
		tline("J4", 3, "4100", "OPERATIONAL", "2026-10-12", "0.0000", "100.0000"),
		tline("J4", 4, "2110", "OPERATIONAL", "2026-10-12", "0.0000", "50.0000"),
	)
	flows, err := ClassifyCashFlows(chart, lines, "2026-10-01", "2026-10-31")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, c := range flows.ByCategory {
		got[c.FSCategory] = c.Inflow.String() + "/" + c.Outflow.String()
	}
	if got["REVENUE"] != "100.0000/0.0000" || got["OPEX"] != "0.0000/200.0000" || len(got) != 2 {
		t.Fatalf("by category = %v, want REVENUE in 100 and OPEX out 200 only (J4's opex and payable are noncash)", got)
	}
}
