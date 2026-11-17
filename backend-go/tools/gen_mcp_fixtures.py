#!/usr/bin/env python3
"""Generate golden fixtures for the MCP role surfaces (P4).

The frozen Python reference is the source of every expected value:

  - seed.json — the controlled ledger state both implementations read: the
    seeded entities + trial balance, a 14-account chart for AU-OPC-01,
    fixed journals in every lifecycle state (drafts, pending reviews, a
    proposal draft, a posted voucher, a posted reversal and its flipped
    original — the BL-17 scenario), audit rows, exceptions, and the
    principal/api_credential rows the credential wall resolves.
  - surfaces_<POSITION>.json — FastMCP list_tools() per position: the
    frozen tool names, descriptions and input schemas (the ADR-0001 D1
    versioned contract), captured from build_role_server itself.
  - call_<POSITION>_<tool>[_tag].json — one tools/call per case: the
    session the reference's wall would resolve for that surface, the
    arguments, and the wire response {is_error, text} (FastMCP's text
    content; refusals carry the SDK's "Error executing tool <name>: ..."
    wrapper).

Run (from the backend directory):
    cd backend && env -u DATABASE_URL uv run python ../backend-go/tools/gen_mcp_fixtures.py

Determinism and exclusions (the earlier generators' rules):

  - Every seeded timestamp, uuid, sha256 and voucher number is a FIXED
    literal written into both sides' state; no call response carries a
    clock or random value.
  - Write-path tools (create_voucher, propose_entry_from_document,
    attach_evidence, submit_voucher, void_voucher, reverse_voucher,
    raise_exception) are NOT fixture cases: their responses carry uuids,
    the call clock, or (for the reference) the draft-time voucher number
    whose allocation the BL-36 owner decision replaced. Their refusals and
    effects are pinned by Go unit tests instead. The one read-only refusal
    pair (get_voucher VOUCHER_NOT_FOUND, resolve_exception NOTE_REQUIRED)
    IS fixtured — refusal text is part of the frozen contract.
  - CPa_ADVISOR and FOUNDER_DIRECTOR surfaces are mounted in the reference
    but unreachable by design (resolve_api_key returns None for human
    principals — the O2-g control): their surfaces_* fixtures exist (the
    matrix is the spec) but no call fixtures do, and the Go test asserts
    the wall refuses every credential to those surfaces.
  - The two registered expected divergences (fixtures/divergences.yaml):
    bl07_clerk_scope (the reference served every voucher to scoped clerks;
    the Go fix filters to the position's scope) and
    bl17_reversed_original_ledger (the reference's account ledger dropped
    REVERSED originals; the fix includes them so a reversal pair nets to
    zero). Neither scenario reaches the fixtures without the registry
    entry naming its Go regression test.
"""

from __future__ import annotations

import asyncio
import json
import os
import tempfile
from datetime import datetime, timezone
from pathlib import Path

REPO = Path(__file__).resolve().parents[2]
OUT = REPO / "backend-go" / "fixtures" / "mcp"

os.environ.pop("DATABASE_URL", None)
DATA_DIR = tempfile.mkdtemp(prefix="mcp-fixture-")
os.environ["AGENTIC_ACCOUNTING_DATA_DIR"] = DATA_DIR

from app.core.db import (  # noqa: E402  (imports must follow the env setup)
    ChartOfAccountsModel,
    JournalEntryModel,
    JournalLineModel,
    MCPAuditLogModel,
    db_manager,
)
from app.core.auth import (  # noqa: E402
    ApiCredentialModel,
    AuthEventModel,
    PrincipalModel,
    digest,
)
from app.core.repository import repo  # noqa: E402
from app.core.positions import POSITIONS  # noqa: E402
from app.mcp_roles import PositionSession, _session_var, build_role_server  # noqa: E402

ENTITY = "AU-OPC-01"
PERIOD = "2026-10"

# Fixed identity UUIDs (mcp_server.PRINCIPALS' values — whoami serves them).
PRINCIPAL_IDS = {
    "cashier-01": "eeeeeeee-eeee-eeee-eeee-eeeeeeee0001",
    "ar-clerk-01": "eeeeeeee-eeee-eeee-eeee-eeeeeeee0002",
    "ap-clerk-01": "eeeeeeee-eeee-eeee-eeee-eeeeeeee0003",
    "fa-clerk-01": "eeeeeeee-eeee-eeee-eeee-eeeeeeee0004",
    "tax-clerk-01": "eeeeeeee-eeee-eeee-eeee-eeeeeeee0005",
    "gl-chief-01": "eeeeeeee-eeee-eeee-eeee-eeeeeeee0006",
    "finance-manager-01": "eeeeeeee-eeee-eeee-eeee-eeeeeeee0007",
    "auditor-readonly-01": "eeeeeeee-eeee-eeee-eeee-eeeeeeee0008",
    "founder-director-01": "ffffffff-ffff-ffff-ffff-ffffffff0001",
    "cpa-griffin": "dddddddd-dddd-dddd-dddd-dddddddd0001",
}

# The fixed credential tokens the tests resolve. Human principals get a
# token too — to prove the wall refuses it (O2-g).
def token_for(key: str) -> str:
    return f"aas1.test-{key}"


NOW = datetime(2026, 10, 1, 0, 0, 0, tzinfo=timezone.utc)


def iso(dt: datetime) -> str:
    return dt.isoformat()


def ts(dt: datetime) -> datetime:
    return dt


def evidence_rec(name: str, sha: str, uploaded_by: str, at: str) -> dict:
    return {
        "kind": "voucher_attachment",
        "name": name,
        "stored_name": sha[:16] + "-" + name,
        "mime": "application/pdf",
        "size": 1024,
        "sha256": sha,
        "uploaded_by": uploaded_by,
        "uploaded_at": at,
    }


SHA_A = "aa" * 32
SHA_B = "bb" * 32
SHA_C = "cc" * 32

PROPOSAL = {
    "document_kind": "invoice",
    "document_name": "cloud-invoice.pdf",
    "document_sha256": SHA_C,
    "matched_to": None,
    "extracted_fields": {"vendor": "Cloud Ltd", "amount": "30.0000", "date": "2026-10-12"},
    "uncertain": ["稅額是否含運費"],
    "proposed_by_position": "AP_CLERK",
    "proposed_at": "2026-10-12T09:00:00+00:00",
}

CHART = [
    # (code, name, type, fs_category) — normal_balance/control derive.
    ("1110", "Cash at Bank - Operating Account (銀行存款)", "ASSET", "CASH"),
    ("1210", "Accounts Receivable Control (應收賬款)", "ASSET", "AR"),
    ("1420", "Prepayments & Input VAT/GST Recoverable (預付費用及進項稅額)", "ASSET", "PREPAY_TAX"),
    ("1610", "Computer & AI Server Equipment - Cost (固定資產原值)", "ASSET", "FIXED_ASSET"),
    ("1650", "Accumulated Depreciation (累計折舊)", "ASSET", "CONTRA_ASSET"),
    ("2110", "Accounts Payable & Accrued Expenses (應付賬款及應計費用)", "LIABILITY", "AP_ACCRUAL"),
    ("2190", "Director's Loan / Owner's Current Account (股東/董事往來 / 業主往來)", "LIABILITY", "DIRECTOR_LOAN"),
    ("2210", "Statutory Taxes Payable - GST/VAT/CIT (應交稅費)", "LIABILITY", "TAX_PAYABLE"),
    ("3100", "Share Capital / Owner's Capital & Opening Surplus (實收資本及期初留存)", "EQUITY", "EQUITY"),
    ("4100", "AI Consulting & SaaS Subscription Revenue (主營業務收入)", "REVENUE", "REVENUE"),
    ("5100", "Direct Cloud GPU & LLM API Token Cost (主營業務成本)", "EXPENSE", "COGS"),
    ("6100", "Operating, Software, Rent & Professional Expenses (管理及營運費用)", "EXPENSE", "OPEX"),
    ("6410", "Depreciation Expense (折舊費用)", "EXPENSE", "DEPRECIATION"),
    ("7500", "Income Tax Expense (所得稅費用)", "EXPENSE", "TAX_EXPENSE"),
]

CONTRA = {"CONTRA_ASSET"}


def normal_balance(account_type: str, fs_category: str) -> str:
    if fs_category in CONTRA:
        return "CREDIT"
    return "DEBIT" if account_type in ("ASSET", "EXPENSE") else "CREDIT"


def journal_line(line_id, journal_id, no, code, name, dr, cr, date):
    return {
        "line_id": line_id,
        "journal_id": journal_id,
        "entity_code": ENTITY,
        "line_number": no,
        "account_id": f"{ENTITY}:{code}",
        "account_code": code,
        "account_name": name,
        "period_code": PERIOD,
        "entry_layer": "OPERATIONAL",
        "accounting_date": date,
        "tx_currency": "AUD",
        "exchange_rate": "1.00000000",
        "tx_debit": dr,
        "tx_credit": cr,
        "func_debit": dr,
        "func_credit": cr,
        "counterparty_id": None,
        "counterparty_name": "",
        "tax_code_id": None,
        "func_tax_amount": "0.0000",
        "business_use_pct": "1.0000",
        "statement_ref": "TB",
        "memo": "fixture line",
        "created_at": iso(datetime(2026, 10, 15, 0, 0, 0, tzinfo=timezone.utc)),
    }


def draft_dict(journal_id, voucher_no, status, prepared_by, date, memo, lines, evidence, basis="TEMPLATE", proposal=None, reject_reason=None, created_at="2026-10-12T08:00:00+00:00"):
    total = "0.0000"
    for l in lines:
        total = l["debit"] if l["debit"] != "0.0000" else total
    total_dr = sum(float(l["debit"]) for l in lines)
    total_cr = sum(float(l["credit"]) for l in lines)
    fmt = lambda v: f"{v:.4f}"
    return {
        "journal_id": journal_id,
        "revision": 0,
        "entity_code": ENTITY,
        "source_module": "GL_MANUAL",
        "status": status,
        "accounting_date": date,
        "period": PERIOD,
        "voucher_no": voucher_no,
        "currency": "AUD",
        "memo": memo,
        "total_debit": fmt(total_dr),
        "total_credit": fmt(total_cr),
        "lines": lines,
        "evidence_uris": evidence,
        "created_by_principal_key": prepared_by,
        "created_by_principal_id": PRINCIPAL_IDS[prepared_by],
        "approved_by_principal_key": None,
        "approved_by_principal_id": None,
        "ai_confidence_score": "1.0000",
        "ai_reasoning_summary": "",
        "basis": basis,
        "entry_layer": "OPERATIONAL",
        "reject_reason": reject_reason,
        "submitted_at": None,
        "posted_at": None,
        "entry_hash": None,
        "prev_entry_hash": None,
        "block_index": 0,
        "reversal_of_journal_id": None,
        "review_notes": None,
        "proposal_json": json.dumps(proposal, ensure_ascii=False) if proposal else None,
        # A DISTINCT created_at per journal: the list views sort stably by
        # (accounting_date, voucher_no) and ties fall back to the
        # created_at-DESC feed order — equal keys would make that order
        # storage-dependent and the fixture flaky.
        "created_at": created_at,
    }


DRAFTS = [
    draft_dict("jv-draft-ap", None, "DRAFT", "ap-clerk-01", "2026-10-12", "辦公用品",
               [{"line_number": 1, "account_code": "2110", "account_name": "Accounts Payable & Accrued Expenses (應付賬款及應計費用)", "debit": "80.0000", "credit": "0.0000", "memo": "辦公用品", "counterparty": ""},
                {"line_number": 2, "account_code": "6100", "account_name": "Operating, Software, Rent & Professional Expenses (管理及營運費用)", "debit": "0.0000", "credit": "80.0000", "memo": "辦公用品", "counterparty": ""}],
               [evidence_rec("receipt.pdf", SHA_A, "ap-clerk-01", "2026-10-12T08:00:00+00:00")],
               created_at="2026-10-12T08:00:00+00:00"),
    draft_dict("jv-proposed-ap", None, "DRAFT", "ap-clerk-01", "2026-10-12", "雲端發票",
               [{"line_number": 1, "account_code": "1420", "account_name": "Prepayments & Input VAT/GST Recoverable (預付費用及進項稅額)", "debit": "30.0000", "credit": "0.0000", "memo": "雲端發票", "counterparty": ""},
                {"line_number": 2, "account_code": "2110", "account_name": "Accounts Payable & Accrued Expenses (應付賬款及應計費用)", "debit": "0.0000", "credit": "30.0000", "memo": "雲端發票", "counterparty": ""}],
               [evidence_rec("cloud-invoice.pdf", SHA_C, "ap-clerk-01", "2026-10-12T09:00:00+00:00")],
               basis="EXTRACTED", proposal=PROPOSAL,
               created_at="2026-10-12T09:00:00+00:00"),
    draft_dict("jv-pending-gl", None, "PENDING_CHECKER", "gl-chief-01", "2026-10-13", "股東往來",
               [{"line_number": 1, "account_code": "2190", "account_name": "Director's Loan / Owner's Current Account (股東/董事往來 / 業主往來)", "debit": "40.0000", "credit": "0.0000", "memo": "股東往來", "counterparty": ""},
                {"line_number": 2, "account_code": "3100", "account_name": "Share Capital / Owner's Capital & Opening Surplus (實收資本及期初留存)", "debit": "0.0000", "credit": "40.0000", "memo": "股東往來", "counterparty": ""}],
               [evidence_rec("gl-slip.pdf", SHA_B, "gl-chief-01", "2026-10-13T08:00:00+00:00")],
               created_at="2026-10-13T07:00:00+00:00"),
    draft_dict("jv-pending-cash", None, "PENDING_CHECKER", "cashier-01", "2026-10-14", "銀行手續費",
               [{"line_number": 1, "account_code": "1110", "account_name": "Cash at Bank - Operating Account (銀行存款)", "debit": "25.0000", "credit": "0.0000", "memo": "銀行手續費", "counterparty": ""},
                {"line_number": 2, "account_code": "4100", "account_name": "AI Consulting & SaaS Subscription Revenue (主營業務收入)", "debit": "0.0000", "credit": "25.0000", "memo": "銀行手續費", "counterparty": ""}],
               [evidence_rec("bank-fee.pdf", "dd" * 32, "cashier-01", "2026-10-14T08:00:00+00:00")],
               proposal={"document_kind": "bank_slip", "document_name": "bank-fee.pdf", "document_sha256": "dd" * 32,
                         "matched_to": None, "extracted_fields": {"amount": "25.0000"}, "uncertain": ["科目歸屬", "期間"],
                         "proposed_by_position": "CASHIER", "proposed_at": "2026-10-14T08:00:00+00:00"},
               created_at="2026-10-14T07:00:00+00:00"),
    draft_dict("jv-rejected-tax", None, "REJECTED", "tax-clerk-01", "2026-10-15", "稅項調整",
               [{"line_number": 1, "account_code": "2210", "account_name": "Statutory Taxes Payable - GST/VAT/CIT (應交稅費)", "debit": "15.0000", "credit": "0.0000", "memo": "稅項調整", "counterparty": ""},
                {"line_number": 2, "account_code": "7500", "account_name": "Income Tax Expense (所得稅費用)", "debit": "0.0000", "credit": "15.0000", "memo": "稅項調整", "counterparty": ""}],
               [evidence_rec("tax.pdf", "ee" * 32, "tax-clerk-01", "2026-10-15T08:00:00+00:00")],
               reject_reason="金額待確認", created_at="2026-10-15T07:00:00+00:00"),
]

REVIEW_NOTES = json.dumps({
    "verdict": "APPROVE", "reviewer_position": "GL_ACCOUNTANT", "reviewer_principal_key": "gl-chief-01",
    "checked": ["金額與單據相符", "科目性質正確"], "reason": "", "reviewed_at": "2026-10-05T12:00:00+00:00",
}, ensure_ascii=False)


def posted_row(journal_id, voucher_no, status, prepared_by, approved_by, date, memo, lines, block, entry_hash, source_module="GL_MANUAL", reversal_of=None, review_notes=None, created_at="2026-10-05T09:00:00+00:00"):
    total_dr = sum(float(l["debit"]) for l in lines)
    total_cr = sum(float(l["credit"]) for l in lines)
    fmt = lambda v: f"{v:.4f}"
    return {
        "journal_id": journal_id,
        "revision": 1,
        "entity_code": ENTITY,
        "source_module": source_module,
        "status": status,
        "accounting_date": date,
        "period": PERIOD,
        "voucher_no": voucher_no,
        "currency": "AUD",
        "memo": memo,
        "total_debit": fmt(total_dr),
        "total_credit": fmt(total_cr),
        "lines": lines,
        "evidence_uris": [evidence_rec("posted.pdf", "ff" * 32, prepared_by, "2026-10-05T00:00:00+00:00")],
        "created_by_principal_key": prepared_by,
        "created_by_principal_id": PRINCIPAL_IDS[prepared_by],
        "approved_by_principal_key": approved_by,
        "approved_by_principal_id": PRINCIPAL_IDS[approved_by],
        "ai_confidence_score": "1.0000",
        "ai_reasoning_summary": "",
        "basis": "RECURRING",
        "entry_layer": "OPERATIONAL",
        "reject_reason": None,
        "submitted_at": iso(datetime(2026, 10, 5, 10, 0, 0, tzinfo=timezone.utc)),
        "posted_at": iso(datetime(2026, 10, 5, 12, 0, 0, tzinfo=timezone.utc)),
        "entry_hash": entry_hash,
        "prev_entry_hash": "GENESIS_BLOCK_0000000000000000000000000000000000000000000000000000000000" if block == 1 else "aa5108e7bd9d4b4a0c2f6c3f1e8d7b6a5f4e3d2c1b0a99887766554433221100",
        "block_index": block,
        "reversal_of_journal_id": reversal_of,
        "review_notes": review_notes,
        "proposal_json": None,
        "created_at": created_at,
    }


POSTED = [
    posted_row("jv-posted-cash", "記-2026-10-0001", "POSTED", "cashier-01", "gl-chief-01", "2026-10-05",
               "銀行收款", [
                   {"line_number": 1, "account_code": "1110", "account_name": "Cash at Bank - Operating Account (銀行存款)", "debit": "250.0000", "credit": "0.0000", "memo": "銀行收款", "counterparty": ""},
                   {"line_number": 2, "account_code": "4100", "account_name": "AI Consulting & SaaS Subscription Revenue (主營業務收入)", "debit": "0.0000", "credit": "250.0000", "memo": "銀行收款", "counterparty": ""}],
               1, "11" * 32, review_notes=REVIEW_NOTES, created_at="2026-10-05T09:00:00+00:00"),
    posted_row("jv-rev-original", "記-2026-10-0002", "REVERSED", "ar-clerk-01", "gl-chief-01", "2026-10-08",
               "收入沖銷前", [
                   {"line_number": 1, "account_code": "1210", "account_name": "Accounts Receivable Control (應收賬款)", "debit": "100.0000", "credit": "0.0000", "memo": "收入沖銷前", "counterparty": ""},
                   {"line_number": 2, "account_code": "4100", "account_name": "AI Consulting & SaaS Subscription Revenue (主營業務收入)", "debit": "0.0000", "credit": "100.0000", "memo": "收入沖銷前", "counterparty": ""}],
               2, "22" * 32, created_at="2026-10-08T09:00:00+00:00"),
    posted_row("jv-reversal", "記-2026-10-0003", "POSTED", "gl-chief-01", "finance-manager-01", "2026-10-09",
               "沖銷憑證 記-2026-10-0002：duplicate posting", [
                   {"line_number": 1, "account_code": "1210", "account_name": "Accounts Receivable Control (應收賬款)", "debit": "0.0000", "credit": "100.0000", "memo": "沖銷", "counterparty": ""},
                   {"line_number": 2, "account_code": "4100", "account_name": "AI Consulting & SaaS Subscription Revenue (主營業務收入)", "debit": "100.0000", "credit": "0.0000", "memo": "沖銷", "counterparty": ""}],
               3, "33" * 32, source_module="REVERSAL", reversal_of="jv-rev-original", created_at="2026-10-09T09:00:00+00:00"),
]

POSTED_LINES = [
    journal_line("PL1:1", "jv-posted-cash", 1, "1110", "Cash at Bank - Operating Account (銀行存款)", "250.0000", "0.0000", "2026-10-05"),
    journal_line("PL1:2", "jv-posted-cash", 2, "4100", "AI Consulting & SaaS Subscription Revenue (主營業務收入)", "0.0000", "250.0000", "2026-10-05"),
    journal_line("PL2:1", "jv-rev-original", 1, "1210", "Accounts Receivable Control (應收賬款)", "100.0000", "0.0000", "2026-10-08"),
    journal_line("PL2:2", "jv-rev-original", 2, "4100", "AI Consulting & SaaS Subscription Revenue (主營業務收入)", "0.0000", "100.0000", "2026-10-08"),
    journal_line("PL3:1", "jv-reversal", 1, "1210", "Accounts Receivable Control (應收賬款)", "0.0000", "100.0000", "2026-10-09"),
    journal_line("PL3:2", "jv-reversal", 2, "4100", "AI Consulting & SaaS Subscription Revenue (主營業務收入)", "100.0000", "0.0000", "2026-10-09"),
]

AUDIT_ROWS = [
    {
        "log_id": "log-a", "position": "GL_ACCOUNTANT", "principal_key": "gl-chief-01",
        "tool": "list_vouchers", "outcome": "OK", "error_code": None, "error_message": None,
        "entity_code": ENTITY, "journal_id": None,
        "params_json": json.dumps({"entity_code": ENTITY}), "document_sha256s": "[]",
        "duration_ms": 12, "created_at": iso(datetime(2026, 10, 1, 8, 0, 0, tzinfo=timezone.utc)),
    },
    {
        "log_id": "log-b", "position": "AP_CLERK", "principal_key": "ap-clerk-01",
        "tool": "create_voucher", "outcome": "REFUSED", "error_code": "ACCOUNT_OUT_OF_SCOPE",
        "error_message": "ACCOUNT_OUT_OF_SCOPE: 1110 不在 應付會計 的負責範圍。",
        "entity_code": ENTITY, "journal_id": None,
        "params_json": json.dumps({"account_code": "1110"}), "document_sha256s": "[]",
        "duration_ms": 7, "created_at": iso(datetime(2026, 10, 1, 9, 0, 0, tzinfo=timezone.utc)),
    },
]

EXCEPTIONS = [
    {
        "exception_id": "exc-open", "entity_code": ENTITY, "journal_id": "jv-draft-ap",
        "subject": "無法判斷的費用", "detail": "vendor unknown",
        "raised_by_principal_key": "ap-clerk-01", "raised_by_position": "AP_CLERK",
        "status": "OPEN", "resolved_by_principal_key": None, "resolution_note": None,
        "created_at": iso(datetime(2026, 10, 2, 10, 0, 0, tzinfo=timezone.utc)),
        "resolved_at": None,
    },
    {
        "exception_id": "exc-resolved", "entity_code": ENTITY, "journal_id": None,
        "subject": "幣別疑義", "detail": "",
        "raised_by_principal_key": "cashier-01", "raised_by_position": "CASHIER",
        "status": "RESOLVED", "resolved_by_principal_key": "finance-manager-01",
        "resolution_note": "已按 AUD 入帳",
        "created_at": iso(datetime(2026, 10, 3, 10, 0, 0, tzinfo=timezone.utc)),
        "resolved_at": iso(datetime(2026, 10, 4, 10, 0, 0, tzinfo=timezone.utc)),
    },
]

# The auth rows: an agent principal per surface key, one HUMAN principal,
# agent credentials for every agent, and one human credential — whose only
# purpose in the tests is to be refused (O2-g: humans never resolve through
# an API credential).
AUTH_SEEDS = []
for key, pid in PRINCIPAL_IDS.items():
    pos = next(p for p in POSITIONS.values() if p.principal_key == key)
    AUTH_SEEDS.append({
        "principal_id": pid, "principal_key": key,
        "display_name": pos.title_en, "position_id": pos.position_id,
        "is_human": pos.is_human, "status": "ACTIVE",
        "max_auto_approve_func_amount": "0.0000",
        "min_confidence_threshold": "0.9000",
        "created_at": 1700000000,
    })
AUTH_SEEDS.append({
    "principal_id": "00000000-0000-0000-0000-00000000dead",
    "principal_key": "suspended-agent", "display_name": "Suspended",
    "position_id": "AP_CLERK", "is_human": False, "status": "SUSPENDED",
    "max_auto_approve_func_amount": "0.0000", "min_confidence_threshold": "0.9000",
    "created_at": 1700000000,
})

CREDENTIAL_SEEDS = []
for key, pid in PRINCIPAL_IDS.items():
    token = token_for(key)
    CREDENTIAL_SEEDS.append({
        "credential_id": f"cred-{key}", "principal_id": pid,
        "token_prefix": token[:13], "token_hash": digest(token),
        "issued_at": 1700000000, "expires_at": 1900000000,
        "last_used_at": None, "revoked_at": None,
    })
# A revoked and an expired credential for the fail-closed unit tests.
CREDENTIAL_SEEDS.append({
    "credential_id": "cred-revoked", "principal_id": PRINCIPAL_IDS["ap-clerk-01"],
    "token_prefix": "aas1.revoked", "token_hash": digest("aas1.revoked-token"),
    "issued_at": 1700000000, "expires_at": 1900000000,
    "last_used_at": None, "revoked_at": 1750000000,
})
CREDENTIAL_SEEDS.append({
    "credential_id": "cred-expired", "principal_id": PRINCIPAL_IDS["ap-clerk-01"],
    "token_prefix": "aas1.expired", "token_hash": digest("aas1.expired-token"),
    "issued_at": 1600000000, "expires_at": 1650000000,
    "last_used_at": None, "revoked_at": None,
})
# A credential for the suspended principal and the human founder.
CREDENTIAL_SEEDS.append({
    "credential_id": "cred-suspended", "principal_id": "00000000-0000-0000-0000-00000000dead",
    "token_prefix": "aas1.suspended", "token_hash": digest("aas1.suspended-token"),
    "issued_at": 1700000000, "expires_at": 1900000000,
    "last_used_at": None, "revoked_at": None,
})
CREDENTIAL_SEEDS.append({
    "credential_id": "cred-human", "principal_id": PRINCIPAL_IDS["founder-director-01"],
    "token_prefix": "aas1.human", "token_hash": digest("aas1.human-founder"),
    "issued_at": 1700000000, "expires_at": 1900000000,
    "last_used_at": None, "revoked_at": None,
})


def write(name: str, doc: dict) -> None:
    OUT.mkdir(parents=True, exist_ok=True)
    (OUT / name).write_text(
        json.dumps(doc, ensure_ascii=False, sort_keys=True, separators=(",", ":")) + "\n",
        encoding="utf-8",
    )


async def seed_state() -> None:
    await db_manager.init_db()
    await repo.init_seed_data_if_needed()
    async with db_manager.session_factory() as session:
        for code, name, atype, fs in CHART:
            session.add(ChartOfAccountsModel(
                account_id=f"{ENTITY}:{code}", entity_code=ENTITY, parent_account_id=None,
                account_code=code, account_name=name, account_type=atype,
                normal_balance=normal_balance(atype, fs), fs_category=fs,
                default_statement_ref="TB", cash_flow_activity="OPERATING_WC",
                is_control_account=fs in {"AR", "AP_ACCRUAL", "INVENTORY", "FIXED_ASSET", "TAX_PAYABLE", "DIRECTOR_LOAN"},
                allow_manual_je=True, tax_code_default=None, is_active=True,
                effective_from=None, effective_to=None,
                created_at=datetime(2026, 10, 1, 0, 0, 0, tzinfo=timezone.utc),
            ))
        for row in DRAFTS:
            draft = dict(row)
            draft.pop("revision", None)  # save_journal refuses a revision key on the insert path
            await repo.save_journal(draft)
        for row in POSTED:
            values = {}
            for k, v in row.items():
                if k == "lines":
                    values["lines_json"] = json.dumps(v, ensure_ascii=False)
                elif k == "evidence_uris":
                    values["evidence_uris"] = json.dumps(v, ensure_ascii=False)
                else:
                    values[k] = v
            values.pop("revision", None)  # the model default writes 0; save via raw insert
            for ts_field in ("submitted_at", "posted_at", "created_at"):
                if values.get(ts_field):
                    values[ts_field] = datetime.fromisoformat(values[ts_field])
            session.add(JournalEntryModel(**values))
        for raw_line in POSTED_LINES:
            line = dict(raw_line)
            line["created_at"] = datetime.fromisoformat(line["created_at"])
            session.add(JournalLineModel(**line))
        for row in AUDIT_ROWS:
            audit = dict(row)
            audit["created_at"] = datetime.fromisoformat(audit["created_at"])
            session.add(MCPAuditLogModel(**audit))
        for row in EXCEPTIONS:
            exc = dict(row)
            exc["created_at"] = datetime.fromisoformat(exc["created_at"])
            if exc["resolved_at"]:
                exc["resolved_at"] = datetime.fromisoformat(exc["resolved_at"])
            await repo.save_exception(exc)
        for row in AUTH_SEEDS:
            session.add(PrincipalModel(**row))
        for row in CREDENTIAL_SEEDS:
            session.add(ApiCredentialModel(**row))
        session.add(AuthEventModel(event="FIXTURE_SEED", principal_key="fixture",
                                   detail="gen_mcp_fixtures", occurred_at=1700000000))
        await session.commit()


async def capture() -> None:
    # The seed document the Go test replays.
    tb_rows = [
        {
            "account_code": r.account_code, "account_name": r.account_name,
            "account_type": r.account_type, "fs_category": r.fs_category,
            "statement_ref": r.statement_ref, "cash_flow_activity": r.cash_flow_activity,
            "opening_balance": str(r.opening_balance),
            "period_op_debit": str(r.period_op_debit), "period_op_credit": str(r.period_op_credit),
            "adjustment_debit": str(r.adjustment_debit), "adjustment_credit": str(r.adjustment_credit),
        }
        for r in await repo.get_trial_balance_accounts(ENTITY)
    ]
    write("seed.json", {
        "module": "mcp",
        "entity": await repo.get_entity(ENTITY),
        "period": PERIOD,
        "trial_balance": tb_rows,
        "chart": [dict(zip(("account_code", "account_name", "account_type", "fs_category"), row)) for row in CHART],
        "journals": DRAFTS + POSTED,
        "posted_lines": POSTED_LINES,
        "audit_rows": AUDIT_ROWS,
        "exceptions": EXCEPTIONS,
        "principals": AUTH_SEEDS,
        "credentials": CREDENTIAL_SEEDS,
    })

    sessions = {}
    for pid, pos in POSITIONS.items():
        if pid == "ADMIN":
            continue
        key = pos.principal_key
        sessions[pid] = PositionSession(
            token="", position=pos, principal_key=key,
            principal_id=PRINCIPAL_IDS.get(key, ""), credential_id=f"cred-{key}",
        )

    # tools/list per position, from the reference's own role servers.
    for pid, pos in POSITIONS.items():
        if pid == "ADMIN":
            continue
        server = build_role_server(pos)
        tools = await server.list_tools()
        write(f"surfaces_{pid}.json", {
            "module": "mcp", "position": pid,
            "tools": [
                {"name": t.name, "description": t.description, "inputSchema": t.inputSchema}
                for t in tools
            ],
        })

    async def call(position_id, tool, tag, arguments):
        pos = POSITIONS[position_id]
        server = build_role_server(pos)
        _session_var.set(sessions[position_id])
        try:
            try:
                result = await server.call_tool(tool, arguments)
                # call_tool(convert_result=True) returns (content_blocks,
                # structured): content[0] is TextContent(to_json(result,
                # indent=2)) — the exact wire text.
                if isinstance(result, tuple):
                    blocks = result[0]
                    text = "\n".join(b.text for b in blocks if hasattr(b, "text"))
                elif isinstance(result, str):
                    text = result
                elif isinstance(result, list):
                    text = "\n".join(b.text for b in result if hasattr(b, "text"))
                else:
                    text = json.dumps(result, ensure_ascii=False, indent=2)
                is_error = False
            except Exception as exc:
                # base.py's tool.run wraps EVERY exception (ToolError
                # included) as "Error executing tool <name>: ..." before the
                # protocol turns it into an isError result — the raised text
                # is already the wire form; do not wrap again.
                text = str(exc)
                is_error = True
        finally:
            _session_var.set(None)
        write(f"call_{position_id}_{tool}" + (f"_{tag}" if tag else "") + ".json", {
            "module": "mcp", "position": position_id, "tool": tool,
            "arguments": arguments, "is_error": is_error, "text": text,
        })

    # Read-only calls only (see the docstring for the exclusion rules).
    for pid in POSITIONS:
        if pid == "ADMIN" or pid in {"CPA_ADVISOR", "FOUNDER_DIRECTOR"}:
            continue  # human surfaces: mounted but unreachable (O2-g)
        await call(pid, "whoami", "", {})
        await call(pid, "list_accounts", "", {})
    # Scope-bounded reads.
    await call("CASHIER", "get_account_ledger", "", {"account_code": "1110"})
    await call("CASHIER", "get_account_ledger", "out_of_scope", {"account_code": "2110"})
    await call("GL_ACCOUNTANT", "get_account_ledger", "", {"account_code": "1210"})  # the BL-17 case
    await call("AP_CLERK", "list_vouchers", "", {})  # the BL-07 case
    for pid in ("GL_ACCOUNTANT", "FINANCE_MANAGER", "AUDITOR_READONLY"):
        await call(pid, "list_vouchers", "", {})
        await call(pid, "get_voucher", "", {"journal_id": "jv-posted-cash"})
    await call("AP_CLERK", "get_voucher", "", {"journal_id": "jv-draft-ap"})  # in-scope: equal
    await call("GL_ACCOUNTANT", "get_voucher", "missing", {"journal_id": "no-such-voucher"})
    for pid in ("FINANCE_MANAGER", "AUDITOR_READONLY"):
        await call(pid, "get_reporting_pack", "", {"period": PERIOD})
    await call("GL_ACCOUNTANT", "get_pending_reviews", "", {})
    # The audit views sit behind the read_all && (can_review || is_human)
    # gate — reachable on the GL surface (an agent), not the auditor's.
    await call("GL_ACCOUNTANT", "get_agent_activity", "", {})
    await call("GL_ACCOUNTANT", "get_unreviewed_agent_entries", "", {})
    await call("FINANCE_MANAGER", "list_exceptions", "", {})
    await call("FINANCE_MANAGER", "list_exceptions", "all", {"status": "RESOLVED"})
    await call("FINANCE_MANAGER", "resolve_exception", "note_required",
               {"exception_id": "exc-open", "note": ""})

    print(f"fixtures written to {OUT} (data dir {DATA_DIR})")


async def main() -> None:
    await seed_state()
    await capture()


if __name__ == "__main__":
    asyncio.run(main())
