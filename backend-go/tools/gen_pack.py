#!/usr/bin/env python3
"""Generate golden fixtures for the full reporting pack and its lock (P3).

The frozen Python reference is the source of every expected value:

  - pack cases drive StandaloneWorkingPaperEngine.generate_reporting_pack
    and record the COMPLETE pack (dataclass asdict) — trial-balance
    serialization, the three statements, the statutory tax schedule, the
    detail schedules, the close checklist, the compliance checks, the
    consistency proofs and the KPI summary.
  - lock cases drive mcp_server.lock_and_sign_reporting_pack — the actual
    decision code — with the storage seams stubbed: the pack provider is
    monkeypatched to serve controlled consistency_checks, and on the
    success path repo.set_reporting_status and
    orchestrator.publish_outbox_event are captured instead of executed.
    A refusal records the reference's own {status, reason} dict; the
    success records the effects (the stamped status and the event args).

Parity conditions carried from the P1 statement slices (see
gen_reporting.py and internal/core/domain/reporting/pack.go):

  - BL-14: every P&L row's opening balance is zero, so the window-activity
    bands (the Go decided semantics) equal the reference's all-time
    adjusted endings.
  - BL-20: every case seeds a zero prepayment balance, so the reference's
    fabricated input-credit boxes render "0.0000" — equal to the Go
    corrected schedule — and the full pack is byte-identical by
    construction. CA/UK (the AU-fallback defect) never appear.
  - BL-12/18: the pack's cash flow is the reference's own trial-balance
    delta derivation; no ledger lines are involved.

Run (from the backend directory):
    cd backend && env -u DATABASE_URL uv run python ../backend-go/tools/gen_pack.py

Output: backend-go/fixtures/reporting/pack_*.json and lock_*.json —
deterministic, sorted keys, compact separators. Money crosses as strings;
floats never appear.
"""

from __future__ import annotations

import asyncio
import json
from dataclasses import asdict
from decimal import Decimal
from pathlib import Path
from unittest.mock import AsyncMock

REPO = Path(__file__).resolve().parents[2]
OUT = REPO / "backend-go" / "fixtures" / "reporting"

from app.core.localization import q4
from app.core.reporting import (
    EntityLegalStructure,
    StandaloneWorkingPaperEngine,
    TrialBalanceAccountRow,
)


def row(code, name, atype, cat, opening, op_dr, op_cr, aj_dr="0.0000", aj_cr="0.0000"):
    return TrialBalanceAccountRow(
        account_code=code, account_name=name, account_type=atype, fs_category=cat,
        statement_ref="TB", cash_flow_activity="OPERATING_WC",
        opening_balance=q4(Decimal(opening)),
        period_op_debit=q4(Decimal(op_dr)),
        period_op_credit=q4(Decimal(op_cr)),
        adjustment_debit=q4(Decimal(aj_dr)),
        adjustment_credit=q4(Decimal(aj_cr)),
    )


def row_dict(r):
    return {
        "account_code": r.account_code,
        "account_name": r.account_name,
        "account_type": r.account_type,
        "fs_category": r.fs_category,
        "statement_ref": r.statement_ref,
        "cash_flow_activity": r.cash_flow_activity,
        "opening_balance": str(r.opening_balance),
        "period_op_debit": str(r.period_op_debit),
        "period_op_credit": str(r.period_op_credit),
        "adjustment_debit": str(r.adjustment_debit),
        "adjustment_credit": str(r.adjustment_credit),
    }


def write(name: str, case_input: dict, output) -> None:
    doc = {"module": "reporting", "case": name, "input": case_input, "output": output}
    path = OUT / f"{name}.json"
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(
        json.dumps(doc, sort_keys=True, separators=(",", ":")) + "\n", encoding="utf-8"
    )


# ---------------------------------------------------------------------------
# Row seeds (balanced; every P&L opening is zero; no prepayment rows — the
# BL-20 note above). The same seeds gen_reporting.py uses.
# ---------------------------------------------------------------------------

CASH_MONTH_ROWS = [
    row("1000", "銀行存款", "ASSET", "CASH", "5000.0000", "1200.0000", "300.0000"),
    row("3100", "實收資本及期初留存", "EQUITY", "EQUITY", "-5000.0000", "0.0000", "0.0000"),
    row("4100", "主營業務收入", "REVENUE", "REVENUE", "0.0000", "0.0000", "1200.0000"),
    row("6100", "管理及營運費用", "EXPENSE", "OPEX", "0.0000", "300.0000", "0.0000"),
]

MARGIN_HALF_EVEN_ROWS = [
    # Gross margin 49/400 = 12.25 exactly: the one-decimal render must round
    # half-even to "12.2%", not half-up to "12.3%".
    row("1000", "銀行存款", "ASSET", "CASH", "400.0000", "0.0000", "0.0000"),
    row("5100", "主營業務成本", "EXPENSE", "COGS", "0.0000", "351.0000", "0.0000"),
    row("4100", "主營業務收入", "REVENUE", "REVENUE", "0.0000", "0.0000", "400.0000"),
]

DIRECTOR_ASSET_ROWS = [
    row("1000", "銀行存款", "ASSET", "CASH", "9200.0000", "0.0000", "0.0000"),
    row("2190", "業主往來", "LIABILITY", "DIRECTOR_LOAN", "800.0000", "0.0000", "0.0000"),
    row("3100", "實收資本及期初留存", "EQUITY", "EQUITY", "-10000.0000", "0.0000", "0.0000"),
]

DIRECTOR_LIABILITY_ROWS = [
    row("1000", "銀行存款", "ASSET", "CASH", "10800.0000", "0.0000", "0.0000"),
    row("2190", "業主往來", "LIABILITY", "DIRECTOR_LOAN", "-800.0000", "0.0000", "0.0000"),
    row("3100", "實收資本及期初留存", "EQUITY", "EQUITY", "-10000.0000", "0.0000", "0.0000"),
]

# ---------------------------------------------------------------------------
# Pack cases: the complete pack output per scenario.
# ---------------------------------------------------------------------------

PACK_SCENARIOS = [
    # name, rows, jurisdiction, structure, currency, status, splits, ajes
    ("pack_au_opc_ready", CASH_MONTH_ROWS, "AU", EntityLegalStructure.OPC_LIMITED,
     "AUD", "READY", [], 1),
    ("pack_au_opc_locked", CASH_MONTH_ROWS, "AU", EntityLegalStructure.OPC_LIMITED,
     "AUD", "REVIEWED_AND_LOCKED", [], 0),
    ("pack_cn_opc_splits_dirloan_debit", DIRECTOR_ASSET_ROWS, "CN",
     EntityLegalStructure.OPC_LIMITED, "CNY", "READY",
     [{"personal_amount": "300.0000"}, {"personal_amount": "120.5000"}], 0),
    ("pack_hk_company_dirloan_credit", DIRECTOR_LIABILITY_ROWS, "HK",
     EntityLegalStructure.SME_CORP, "HKD", "READY", [], 2),
    ("pack_hk_sole_proprietor", CASH_MONTH_ROWS, "HK",
     EntityLegalStructure.SOLE_PROPRIETOR, "HKD", "READY", [], 0),
    ("pack_us_margin", MARGIN_HALF_EVEN_ROWS, "US", EntityLegalStructure.SME_CORP,
     "USD", "READY", [], 0),
    ("pack_sg_opc_ready", CASH_MONTH_ROWS, "SG", EntityLegalStructure.OPC_LIMITED,
     "SGD", "READY", [], 0),
    ("pack_eu_company", CASH_MONTH_ROWS, "EU", EntityLegalStructure.SME_CORP,
     "EUR", "READY", [], 0),
]


def gen_packs() -> int:
    for name, rows, jurisdiction, structure, currency, status, splits, aje_count in PACK_SCENARIOS:
        pack = StandaloneWorkingPaperEngine.generate_reporting_pack(
            entity_code="DEMO", legal_name="Demo Limited", entity_structure=structure,
            jurisdiction=jurisdiction, accounting_standard="IFRS", currency=currency,
            period="2026-10", trial_balance_accounts=rows,
            personal_split_transactions=splits,
            custom_aje_history=[{"memo": f"custom aje {i}"} for i in range(aje_count)],
            reporting_status=status,
        )
        write(name, {
            "op": "pack",
            "entity_code": "DEMO",
            "legal_name": "Demo Limited",
            "entity_structure": structure.value,
            "jurisdiction": jurisdiction,
            "accounting_standard": "IFRS",
            "currency": currency,
            "period": "2026-10",
            "reporting_status": status,
            "rows": [row_dict(r) for r in rows],
            "personal_splits": splits,
            "custom_ajes": [{"memo": f"custom aje {i}"} for i in range(aje_count)],
        }, asdict(pack))
    return len(PACK_SCENARIOS)


# ---------------------------------------------------------------------------
# Lock cases: the reference's own decision code with stubbed storage.
# ---------------------------------------------------------------------------

def checks_of(**overrides):
    checks = {
        "trial_balance_balanced": True,
        "adjustments_balanced": True,
        "reported_balance_balanced": True,
        "balance_sheet_equation_balanced": True,
        "balance_sheet_variance": "0.0000",
        "cash_flow_reconciles_to_bs_cash": True,
        "cash_flow_variance": "0.0000",
        "net_profit_flows_to_equity": True,
    }
    checks.update(overrides)
    return checks


def gen_locks() -> int:
    import app.mcp_server as mcp

    async def drive(case_input):
        """Run lock_and_sign_reporting_pack with stubbed storage; return the
        wire output: a refusal is the reference's own dict, the success is
        the captured effects."""
        captured = {}
        mcp.PACK_STATUS_STATE.clear()

        async def fake_pack(entity_code, period):
            return {"consistency_checks": dict(case_input["checks"])}

        async def fake_status(code, status):
            captured["reporting_status"] = status

        async def fake_event(**kwargs):
            captured["event"] = kwargs

        original_pack = mcp.generate_three_statements_reporting
        original_status = mcp.repo.set_reporting_status
        original_event = mcp.orchestrator.publish_outbox_event
        mcp.generate_three_statements_reporting = fake_pack
        mcp.repo.set_reporting_status = fake_status
        mcp.orchestrator.publish_outbox_event = AsyncMock(side_effect=fake_event)
        try:
            out = await mcp.lock_and_sign_reporting_pack(
                entity_code=case_input["entity_code"],
                cpa_principal_key=case_input["signer"]["principal_key"],
                period=case_input["period"],
            )
        finally:
            mcp.generate_three_statements_reporting = original_pack
            mcp.repo.set_reporting_status = original_status
            mcp.orchestrator.publish_outbox_event = original_event
        if out.get("status") == "ERROR":
            return {"status": "ERROR", "reason": out["reason"]}
        return captured

    signer_cpa = {"principal_key": "cpa-griffin", "role": "HUMAN_CPA",
                  "display_name": "Griffin (CPA / External Reviewer)"}
    signer_ap = {"principal_key": "bookkeeper-maker-01", "role": "MAKER_AP",
                 "display_name": "Bookkeeper 01"}

    cases = [
        ("lock_unauthorized_signer", {
            "op": "lock", "entity_code": "DEMO", "period": "2026-10", "signer": signer_ap,
            "checks": checks_of()}),
        ("lock_proof_trial_balance", {
            "op": "lock", "entity_code": "DEMO", "period": "2026-10", "signer": signer_cpa,
            "checks": checks_of(trial_balance_balanced=False)}),
        ("lock_proof_adjustments", {
            "op": "lock", "entity_code": "DEMO", "period": "2026-10", "signer": signer_cpa,
            "checks": checks_of(adjustments_balanced=False)}),
        ("lock_proof_reported_balance", {
            "op": "lock", "entity_code": "DEMO", "period": "2026-10", "signer": signer_cpa,
            "checks": checks_of(reported_balance_balanced=False)}),
        ("lock_proof_balance_sheet", {
            "op": "lock", "entity_code": "DEMO", "period": "2026-10", "signer": signer_cpa,
            "checks": checks_of(balance_sheet_equation_balanced=False,
                                balance_sheet_variance="-12.5000")}),
        ("lock_proof_cash_flow", {
            "op": "lock", "entity_code": "DEMO", "period": "2026-10", "signer": signer_cpa,
            "checks": checks_of(cash_flow_reconciles_to_bs_cash=False,
                                cash_flow_variance="3.0000")}),
        ("lock_success", {
            "op": "lock", "entity_code": "DEMO", "period": "2026-10", "signer": signer_cpa,
            "checks": checks_of()}),
    ]
    for name, case_input in cases:
        out = asyncio.run(drive(case_input))
        write(name, case_input, out)
    return len(cases)


def main() -> None:
    total = gen_packs() + gen_locks()
    print(f"generated {total} pack/lock fixtures under {OUT}")


if __name__ == "__main__":
    main()
