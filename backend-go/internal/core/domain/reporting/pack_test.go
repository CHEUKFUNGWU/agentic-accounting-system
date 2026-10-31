package reporting

import (
	"strings"
	"testing"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/domain/ledger"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/domain/positions"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/money"
)

// allProofsFailed builds a consistency report where every lock gate is
// broken — the gate order must surface the FIRST refusal, never a later one.
func allProofsFailed() *ConsistencyCheckReport {
	return &ConsistencyCheckReport{
		BalanceSheetVariance: zeroQ4,
		CashFlowVariance:     zeroQ4,
	}
}

// TestPackLockAgentsNeverApprove: the pack seal is the pack-level expression
// of the agents-never-approve boundary. Every non-HUMAN_CPA role — and an
// unknown principal key — is refused before any proof is read.
func TestPackLockAgentsNeverApprove(t *testing.T) {
	roles := []positions.AgentRole{
		positions.RoleMakerBookkeeper,
		positions.RoleMakerAP,
		positions.RoleMakerARRevRec,
		positions.RoleMakerBankRec,
		positions.RoleMakerInvFA,
		positions.RoleMakerCloseConsol,
		positions.RoleCheckerController,
		positions.RoleAuditorInternal,
	}
	for _, role := range roles {
		res := EvaluatePackLock(allProofsFailed(), PackLockSigner{
			PrincipalKey: "some-agent", Role: string(role),
		}, "E1", "2026-10")
		if res.Status != "ERROR" || !strings.Contains(res.Reason, "UNAUTHORIZED_SIGNER") {
			t.Fatalf("role %s seal = %+v, want UNAUTHORIZED_SIGNER refusal", role, res)
		}
	}
	res := EvaluatePackLock(allProofsFailed(), PackLockSigner{
		PrincipalKey: "no-such-principal", Role: "WHATEVER",
	}, "E1", "2026-10")
	if res.Status != "ERROR" || !strings.Contains(res.Reason, "UNAUTHORIZED_SIGNER") {
		// The decision is pure over the (key, role) pair: anything that is
		// not a HUMAN_CPA role is refused, known key or not. Resolving a
		// key to its real identity is the P4 wall's job.
		t.Fatalf("unknown principal seal = %+v", res)
	}
}

// TestPackLockGateOrder: with every proof broken, the first gate in the
// reference's order speaks — the unadjusted trial balance.
func TestPackLockGateOrder(t *testing.T) {
	res := EvaluatePackLock(allProofsFailed(), PackLockSigner{
		PrincipalKey: "cpa-griffin", Role: RoleHumanCPA, DisplayName: "Griffin (CPA / External Reviewer)",
	}, "E1", "2026-10")
	if res.Status != "ERROR" || res.Reason != "RECONCILIATION_PROOF_FAILED: Unadjusted Trial Balance is out of balance." {
		t.Fatalf("first refusal = %+v, want the trial-balance message", res)
	}
}

// TestPackLockGateOrderBalanceSheet: the variance interpolates into the
// frozen message exactly as the reference's f-string renders it.
func TestPackLockGateOrderBalanceSheet(t *testing.T) {
	checks := &ConsistencyCheckReport{
		TrialBalanceBalanced:    true,
		AdjustmentsBalanced:     true,
		ReportedBalanceBalanced: true,
		BalanceSheetVariance:    mustParse("-12.5000"),
		CashFlowVariance:        zeroQ4,
	}
	res := EvaluatePackLock(checks, PackLockSigner{
		PrincipalKey: "cpa-griffin", Role: RoleHumanCPA,
	}, "E1", "2026-10")
	want := "RECONCILIATION_PROOF_FAILED: Balance Sheet equation out of balance (variance: -12.5000)."
	if res.Status != "ERROR" || res.Reason != want {
		t.Fatalf("refusal = %+v, want %q", res, want)
	}
}

// TestPackLockSuccessShape: a passing gate stamps REVIEWED_AND_LOCKED and
// the frozen event shape.
func TestPackLockSuccessShape(t *testing.T) {
	checks := &ConsistencyCheckReport{
		TrialBalanceBalanced: true, AdjustmentsBalanced: true, ReportedBalanceBalanced: true,
		BalanceSheetEquationBalanced: true, BalanceSheetVariance: zeroQ4,
		CashFlowReconcilesToBSCash: true, CashFlowVariance: zeroQ4,
		NetProfitFlowsToEquity: true,
	}
	res := EvaluatePackLock(checks, PackLockSigner{
		PrincipalKey: "cpa-griffin", Role: RoleHumanCPA, DisplayName: "Griffin (CPA / External Reviewer)",
	}, "DEMO", "2026-10")
	if res.Status != "LOCKED" || res.ReportingStatus != "REVIEWED_AND_LOCKED" {
		t.Fatalf("stamp = %+v", res)
	}
	if res.Event.EventType != "period.reviewed_and_locked" ||
		res.Event.AggregateID != "DEMO-2026-10" ||
		res.Event.Payload["signed_by"] != "Griffin (CPA / External Reviewer)" ||
		res.Event.Payload["period"] != "2026-10" {
		t.Fatalf("event = %+v", res.Event)
	}
}

// TestPackZeroInputCreditsEvenWithPrepay: the golden fixtures seed a zero
// prepayment balance so the reference's fabricated input-credit boxes are
// numerically inert; this test pins the complement — with a REAL prepay the
// Go pack still reports zero input credits and no AU fallback (the BL-20
// fix holds on the pack surface, which is exactly where the reference
// diverges).
func TestPackZeroInputCreditsEvenWithPrepay(t *testing.T) {
	seeds := []struct{ code, name, atype, cat, opening string }{
		{"1000", "銀行存款", "ASSET", "CASH", "5000.0000"},
		{"1410", "預付費用及進項稅額", "ASSET", "PREPAY_TAX", "900.0000"},
		{"2210", "應交稅費", "LIABILITY", "TAX_PAYABLE", "-600.0000"},
		{"3100", "實收資本及期初留存", "EQUITY", "EQUITY", "-5300.0000"},
	}
	in := PackInput{
		EntityCode: "E1", LegalName: "Demo", Structure: StructureOPCLimited,
		Jurisdiction: "AU", Standard: "IFRS", Currency: "AUD", Period: "2026-10",
		ReportingStatus: "READY",
	}
	for _, s := range seeds {
		opening, err := money.Parse(s.opening)
		if err != nil {
			t.Fatal(err)
		}
		zero, err := money.Parse("0.0000")
		if err != nil {
			t.Fatal(err)
		}
		in.Rows = append(in.Rows, ledger.TrialBalanceReportRow{
			AccountCode: s.code, AccountName: s.name, AccountType: s.atype,
			FSCategory: s.cat, StatementRef: "TB", CashFlowActivity: "OPERATING_WC",
			OpeningBalance: opening,
			PeriodOpDebit:  zero, PeriodOpCredit: zero,
			AdjustmentDebit: zero, AdjustmentCredit: zero,
		})
	}
	pack, err := GeneratePack(in)
	if err != nil {
		t.Fatal(err)
	}
	boxes := pack.StatutoryTaxSchedule.FilingBoxes
	for name, amount := range boxes {
		if strings.Contains(name, "Input GST") || strings.Contains(name, "Input VAT") || strings.Contains(name, "已勾稽") {
			if !amount.IsZero() {
				t.Errorf("input-credit box %q = %s, want 0.0000 (BL-20: no fabricated credits)", name, amount.String())
			}
		}
	}
	if pack.StatutoryTaxSchedule.Jurisdiction != "AU" {
		t.Fatalf("jurisdiction = %q, want the requested AU (no fallback)", pack.StatutoryTaxSchedule.Jurisdiction)
	}
}

// TestPackJurisdictionRefusalPropagates: an unsupported jurisdiction fails
// the whole pack (fail closed) — the AU fallback the reference performs is
// the BL-20 defect, and the pack surface must propagate the schedule's
// refusal rather than swallow it.
func TestPackJurisdictionRefusalPropagates(t *testing.T) {
	in := PackInput{
		EntityCode: "E1", LegalName: "Demo", Structure: StructureSMECorp,
		Jurisdiction: "CA", Standard: "IFRS", Currency: "CAD", Period: "2026-10",
		ReportingStatus: "READY",
	}
	_, err := GeneratePack(in)
	if err == nil {
		t.Fatal("CA pack generated; want the unsupported-jurisdiction refusal")
	}
	if !strings.Contains(err.Error(), "FILING_JURISDICTION_UNSUPPORTED") {
		t.Fatalf("refusal = %v, want FILING_JURISDICTION_UNSUPPORTED", err)
	}
}
