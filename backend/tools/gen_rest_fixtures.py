#!/usr/bin/env python3
"""Generate golden fixtures for the frozen /api/v1 REST + SSE contract (REQ-0035 P5).

The frozen Python reference (backend/app/, ADR-0002 D3) is the source of every
expected value. This script starts the real FastAPI app with uvicorn in a
background thread on an ephemeral port (an httpx.ASGITransport cannot read an
endless SSE stream) on a fresh temporary SQLite database with the reference's own
lifespan seeding, and drives it over real HTTP. One scripted case = one file
backend-go/fixtures/rest/<case>.json, replayed by Go internal/api/apitest.

Run (from the backend directory):

    cd backend && env -u DATABASE_URL uv run python ../backend-go/tools/gen_rest_fixtures.py
    cd backend && env -u DATABASE_URL uv run python ../backend-go/tools/gen_rest_fixtures.py --only vouchers

Determinism
-----------
  - The clock is FROZEN at 2026-10-20T12:00:00+00:00 by monkeypatching, per
    module and narrowly: `date.today` and `datetime.now(timezone.utc)` in the app
    modules that use them, and the `time` module attribute of app.core.auth and
    app.api_auth. Never time.monotonic, never the global time.time (uvicorn,
    httpx and asyncio keep their real timers). uuid4 and secrets stay random;
    the normalizer covers them.
  - Every case runs on fresh state (one worker process per case segment, fresh
    temp data dir) and is run TWICE; the normalized expectations of the two runs
    must be identical or the generator fails. That self-check is the proof that
    the normalizer covers every volatile value.
  - A case whose steps span a server restart (BL-26) is split into segments at
    the restart step: the next segment is a genuinely fresh process on the same
    data directory, with the captures and session cookies handed over.

Fixture credentials are DERIVED, never stored (the Go harness derives the same
values, see apitest.Password/apitest.Token):
  - human password for principal key K: "fx-" + sha256("aas-rest-fixture:" + K)[:40]
  - agent bearer token for principal key K: "aas1.fixture-" + K
Principals are provisioned through the reference's own provision_principal /
issue_key (human login), and the credential row is then pointed at the derived
token. No password or token value appears in any fixture file.

Fixture file
------------
  {"module": "rest", "case": <file stem>, "description", "finding"?, "fixed_now",
   "principals": [{principal_key, position_id, display_name, is_human}]  # provisioning order
   "rules": {voucher_number, reporting_pack, outbox_status, tax_credit_box},
   "steps":   [{name, actor, method, path, headers?, json? | form?+file? | raw_base64?,
                capture?: {var: jsonpath}, csrf?: false, autologin?: false,
                sse?: {frames, trigger: [steps]}, restart?: true, stub?: {port, status|action}}],
   "expected": [{name, status, headers (subset), body | frames}]}

Step semantics (identical in the generator's worker and the Go replay engine):
  - actor: "anonymous", or a principal key from the case's principals list. A
    human principal (is_human: true) gets a session: the engine logs in once on
    first use (POST /auth/login with the derived password), keeps the
    aas_session cookie and sends X-CSRF-Token on every non-GET request (unless
    "csrf": false). "autologin": false means the step itself is the login. An
    agent principal sends "Authorization: Bearer <derived token>". One cookie
    jar per actor; sessions and captures survive a restart segment.
  - {var} placeholders in path, header values and string values of bodies are
    replaced from `capture`s (raw response values by dotted JSON path; the
    special source "$cookie.aas_session" captures the session cookie value).
    A string that is exactly one placeholder takes the captured value's type.
  - expected headers are the subset {content-type, cache-control, retry-after,
    www-authenticate, set-cookie}; body is the NORMALIZED response body (a JSON
    value, {"$text": ...} for other UTF-8 text, {"$base64": ...} otherwise,
    null when empty). An sse step records `frames` instead of `body`.
  - a "stub" step starts an HTTP stub on a fixed webhook port (the reference's
    orchestrator subscription) answering `status`; {"action": "count"} records
    how many deliveries the stub received so far.
  - steps named bl<NN>_* are finding reproduction scenarios: the reference's
    captured output there is the DEFECT, kept verbatim in the fixture.

Normalizer (the Python half; internal/api/apitest/normalize.go is the Go half,
rule for rule). Volatile values are replaced by placeholder strings:
  R1  UUID: a string that is a UUID -> "<uuid>" (the reference's FIXED identity
      UUIDs — the 13 mcp_server.PRINCIPALS ids and the all-zero system id — are
      constants, not volatility, and stay verbatim). UUIDs embedded inside a
      longer string (error messages naming a journal) are replaced in place.
  R2  Monolith ids: ^(JE|LC|AUD|INV|BILL|FA|AGT)-[0-9A-Fa-f]{6,}$ -> "<id>";
      AJE-<8 hex> (an aje_id) -> "<aje-id>"; AJE-YYYY-MM-<8 hex> (the voucher_no
      of an AJE journal) -> "<aje-voucher-no>". Embedded occurrences are
      replaced in place too (audit summaries such as "Matched BF-903 to LC-...").
  R3  By key: hash, previousHash, entry_hash, prev_entry_hash, csrf_hash,
      sessionId, credentialId -> "<hash>"; csrfToken -> "<token>" (strings only;
      null stays null). Also sha256 inside an evidence record of kind
      "reversal_of" -> "<hash>": that record carries the original's entry_hash,
      not a file digest.
  R4  By key: stored_name -> "<stored>".
  R5  Absolute paths under the case's data directory -> "<path>".
  R6  set-cookie header: the aas_session value -> "<token>", attribute names
      lower-cased (RFC 6265 names are case-insensitive), the expires value ->
      "<date>" (Starlette stamps the real clock when deleting a cookie), the
      SameSite value lower-cased, attributes sorted.
  R7  Outbox events (objects with event_id/event_type/status) whose type has a
      webhook subscriber in _default_agent_team_subscriptions: status ->
      "<outbox-status>". Whether a local port answers is an environment
      property, not a contract. Unsubscribed types stay verbatim (PENDING).
  R8  Desktop backup: file_size_bytes, file_size_formatted, backup_size_bytes
      -> "<size>" (the SQLite file size is an engine artefact); app_platform
      -> "<platform>" (the host OS that served the request); the backup
      response's timestamp -> "<timestamp>" (a local-clock filename stamp).
  R9  BL-20: the reference fabricates input-tax credit boxes from the
      prepayment balance; the Go pack reports zero. The four fabricated boxes
      (filing_boxes[<name>] and the TAX schedule item of the same name) ->
      "<tax-credit>". Opt out (tax_credit_box: false) to keep the defect.
  R10 Opt-in voucher_number: the BL-36 owner decision replaced draft-time
      記-YYYY-MM-NNNN numbers with posting-time JV-YYYY-NNNN, so the voucher_no
      key (any value, null included) -> "<voucher-no>" and both number forms
      embedded in strings (reversal memos) are replaced. Flow cases opt in;
      bl36_* keeps the draft number verbatim.
  R11 Opt-in reporting_pack: the `reporting_pack` key embedded in a response is
      REMOVED before comparison. The legacy ingress handlers (AJE, expense
      split) return the whole pack to the caller, and for the AP clerk that is
      the BL-07 leak; a flow must not pin a defect, so the key is dropped on
      both sides whatever the Go handler puts there (absent, null, scoped).
      The pack itself is pinned by the reporting read cases, and the leak
      verbatim by bl07_ap_clerk_reporting_pack (rules: {}).
"""

from __future__ import annotations

import argparse
import asyncio
import base64
import concurrent.futures
import difflib
import hashlib
import http.cookiejar
import importlib
import json
import logging
import os
import re
import shutil
import socket
import subprocess
import sys
import tempfile
import threading
import time
import traceback
from dataclasses import dataclass, replace
from datetime import UTC, date, datetime
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

REPO = Path(__file__).resolve().parents[2]
BACKEND = REPO / "backend"
OUT = REPO / "backend-go" / "fixtures" / "rest"
MODULE = "rest"
FIXED_NOW = "2026-10-20T12:00:00+00:00"
FIXED = datetime(2026, 10, 20, 12, 0, 0, tzinfo=UTC)

API = "/api/v1"
LOGIN = f"{API}/auth/login"
ENTITY = "AU-OPC-01"
ENTITIES = ["AU-OPC-01", "CN-OPC-01", "HK-SME-01", "SG-OPC-01", "US-SOLE-01", "EU-OPC-01"]
MIGRATION_JOURNAL = "MIGRATION-AU-OPC-01-OPERATIONAL"
ZERO_UUID = "00000000-0000-0000-0000-000000000000"

# Actor shorthand (principal keys; see PRINCIPAL_CATALOG).
CPA, FND, ADM, FM, GL = "cpa-griffin", "founder-director-01", "admin-01", "fm-human", "gl-human"
AP, BM, GLC, FMB = "ap-clerk-01", "bookkeeper-maker-01", "gl-chief-01", "finance-manager-01"
AR, CASH, AUD = "ar-clerk-01", "cashier-01", "auditor-readonly-01"


# ---------------------------------------------------------------------------
# Fixture credentials (derived, never stored)
# ---------------------------------------------------------------------------

def fixture_password(key: str) -> str:
    """Fixture-only dummy password for a human principal key (apitest.Password)."""
    return "fx-" + hashlib.sha256(f"aas-rest-fixture:{key}".encode()).hexdigest()[:40]


def fixture_token(key: str) -> str:
    """Fixture-only agent bearer token (apitest.Token)."""
    return f"aas1.fixture-{key}"


# position_id, display_name, is_human (the display name only matters for rows the
# seed does not already carry; seeded principals keep the seed's name). A human is
# provisioned with a password and authenticates by session + CSRF; an agent is
# provisioned with an API key and authenticates by bearer token. The same position
# can be held either way, so humanness is a property of the principal, not the position.
PRINCIPAL_CATALOG = {
    ADM: ("ADMIN", "System administrator", True),
    CPA: ("CPA_ADVISOR", "Griffin (CPA / External Reviewer)", True),
    FND: ("FOUNDER_DIRECTOR", "Founder / Director (human)", True),
    FM: ("FINANCE_MANAGER", "Finance operator", True),
    GL: ("GL_ACCOUNTANT", "Chief accountant operator", True),
    AP: ("AP_CLERK", "AP Clerk Bot (應付會計)", False),
    BM: ("AP_CLERK", "bookkeeper-and-split-agent", False),
    AR: ("AR_CLERK", "AR Clerk Bot (應收會計)", False),
    CASH: ("CASHIER", "Cashier Bot (出納)", False),
    GLC: ("GL_ACCOUNTANT", "Chief Accountant Bot (會計主任)", False),
    FMB: ("FINANCE_MANAGER", "Finance Manager Bot (財務經理)", False),
    AUD: ("AUDITOR_READONLY", "Auditor Bot (唯讀)", False),
}


# ---------------------------------------------------------------------------
# Normalizer (Python half — mirror of internal/api/apitest/normalize.go)
# ---------------------------------------------------------------------------

@dataclass
class Rules:
    """Per-case normalizer switches (fixture "rules")."""

    voucher_number: bool = False
    reporting_pack: bool = False
    outbox_status: bool = True
    tax_credit_box: bool = True

    def as_dict(self) -> dict:
        return {
            "voucher_number": self.voucher_number,
            "reporting_pack": self.reporting_pack,
            "outbox_status": self.outbox_status,
            "tax_credit_box": self.tax_credit_box,
        }


# The reference's fixed identity UUIDs (mcp_server.PRINCIPALS + SYSTEM_PRINCIPAL_ID).
FIXED_UUIDS = frozenset({
    "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaa0001",
    "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaa0002",
    "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbb0001",
    "dddddddd-dddd-dddd-dddd-dddddddd0001",
    "eeeeeeee-eeee-eeee-eeee-eeeeeeee0001",
    "eeeeeeee-eeee-eeee-eeee-eeeeeeee0002",
    "eeeeeeee-eeee-eeee-eeee-eeeeeeee0003",
    "eeeeeeee-eeee-eeee-eeee-eeeeeeee0004",
    "eeeeeeee-eeee-eeee-eeee-eeeeeeee0005",
    "eeeeeeee-eeee-eeee-eeee-eeeeeeee0006",
    "eeeeeeee-eeee-eeee-eeee-eeeeeeee0007",
    "eeeeeeee-eeee-eeee-eeee-eeeeeeee0008",
    "ffffffff-ffff-ffff-ffff-ffffffff0001",
    ZERO_UUID,
})

_UUID = r"[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}"
UUID_RE = re.compile(rf"^{_UUID}$")
EMBED_UUID_RE = re.compile(_UUID)
ID_RE = re.compile(r"^(JE|LC|AUD|INV|BILL|FA|AGT)-[0-9A-Fa-f]{6,}$")
AJE_ID_RE = re.compile(r"^AJE-[0-9A-Fa-f]{8}$")
AJE_NO_RE = re.compile(r"^AJE-\d{4}-\d{2}-[0-9A-Fa-f]{8}$")  # voucher_no of an AJE journal
EMBED_ID_RE = re.compile(r"(?<![0-9A-Za-z])(?:JE|LC|AUD|INV|BILL|FA|AGT)-[0-9A-Fa-f]{6,}(?![0-9A-Za-z])")
EMBED_AJE_RE = re.compile(r"(?<![0-9A-Za-z])AJE-(?P<period>\d{4}-\d{2}-)?(?P<hex>[0-9A-Fa-f]{8})(?![0-9A-Za-z])")
VOUCHER_NO_RE = re.compile(r"^(?:記-\d{4}-\d{2}-\d{4}|JV-\d{4}-\d{4})$")
EMBED_VOUCHER_NO_RE = re.compile(r"記-\d{4}-\d{2}-\d{4}|JV-\d{4}-\d{4}")

HASH_KEYS = frozenset({"hash", "previousHash", "entry_hash", "prev_entry_hash", "csrf_hash", "sessionId", "credentialId"})
SIZE_KEYS = frozenset({"file_size_bytes", "file_size_formatted", "backup_size_bytes"})
# Event types with a webhook subscriber in the reference's default agent team.
SUBSCRIBED_EVENT_TYPES = frozenset({"invoice.received", "bank_feed.imported", "period.soft_closed", "proposal.pending_checker", "journal.posted"})
# Boxes the reference derives from the prepayment balance (core/reporting.py, BL-20).
FABRICATED_CREDIT_BOXES = frozenset({
    "1B GST Credits on Purchases (Input GST)",
    "金稅四期已勾稽進項稅額",
    "Box 7 Input Tax Refund Claimed",
    "Recoverable Input VAT",
})

HEADER_SUBSET = ("content-type", "cache-control", "retry-after", "www-authenticate", "set-cookie")


def _norm_uuid_embedded(match: re.Match) -> str:
    return match.group(0) if match.group(0) in FIXED_UUIDS else "<uuid>"


def normalize_string(value: str, rules: Rules, data_dir: str | None) -> str:
    """R1, R2, R5, R10 on one string."""
    if data_dir and value.startswith(data_dir):
        return "<path>"
    if UUID_RE.fullmatch(value) and value not in FIXED_UUIDS:
        return "<uuid>"
    if ID_RE.fullmatch(value):
        return "<id>"
    if AJE_ID_RE.fullmatch(value):
        return "<aje-id>"
    if AJE_NO_RE.fullmatch(value):
        return "<aje-voucher-no>"
    if rules.voucher_number and VOUCHER_NO_RE.fullmatch(value):
        return "<voucher-no>"
    out = EMBED_UUID_RE.sub(_norm_uuid_embedded, value)
    out = EMBED_ID_RE.sub("<id>", out)
    out = EMBED_AJE_RE.sub(lambda m: "<aje-voucher-no>" if m.group("period") else "<aje-id>", out)
    if rules.voucher_number:
        out = EMBED_VOUCHER_NO_RE.sub("<voucher-no>", out)
    return out


def normalize_set_cookie(header: str) -> str:
    """R6: aas_session=<token>; attribute names lower-cased, values kept, expires=<date>, sorted."""
    first, _, rest = header.partition(";")
    name, _, value = first.strip().partition("=")
    attrs = []
    for part in rest.split(";"):
        part = part.strip()
        if not part:
            continue
        key, sep, val = part.partition("=")
        key = key.strip().lower()
        val = val.strip()
        if key == "expires":
            part = "expires=<date>"
        elif key == "samesite" and sep:
            part = f"samesite={val.lower()}"
        else:
            part = f"{key}={val}" if sep else key
        attrs.append(part)
    if name == "aas_session":
        value = "<token>"
    return "; ".join([f"{name}={value}", *sorted(attrs)])


def normalize(value, rules: Rules | None = None, data_dir: str | None = None):
    """Replace volatile values in a parsed response body (rules R1–R11)."""
    rules = rules or Rules()
    if isinstance(value, dict):
        is_event = "event_id" in value and "event_type" in value and "status" in value
        backup = value.get("status") == "BACKUP_CREATED"
        out = {}
        for key, item in value.items():
            if rules.outbox_status and is_event and key == "status" and value.get("event_type") in SUBSCRIBED_EVENT_TYPES:
                out[key] = "<outbox-status>"
            elif backup and key == "timestamp":
                out[key] = "<timestamp>"
            elif rules.tax_credit_box and key == "amount" and value.get("item") in FABRICATED_CREDIT_BOXES:
                out[key] = "<tax-credit>"
            elif key in SIZE_KEYS:
                out[key] = "<size>"
            elif key == "app_platform" and isinstance(item, str):
                out[key] = "<platform>"
            elif key in HASH_KEYS and isinstance(item, str):
                out[key] = "<hash>"
            elif key == "sha256" and value.get("kind") == "reversal_of" and isinstance(item, str):
                out[key] = "<hash>"  # the reversal evidence record carries the original's entry_hash
            elif key == "csrfToken" and isinstance(item, str):
                out[key] = "<token>"
            elif key == "stored_name" and isinstance(item, str):
                out[key] = "<stored>"
            elif rules.reporting_pack and key == "reporting_pack":
                continue  # R11: dropped, not pinned (see the module docstring)
            elif rules.voucher_number and key == "voucher_no":
                out[key] = "<voucher-no>"
            else:
                out[key] = normalize(item, rules, data_dir)
        if rules.tax_credit_box and isinstance(value.get("filing_boxes"), dict):
            for name in FABRICATED_CREDIT_BOXES & value["filing_boxes"].keys():
                out["filing_boxes"][name] = "<tax-credit>"
        return out
    if isinstance(value, list):
        return [normalize(item, rules, data_dir) for item in value]
    if isinstance(value, str):
        return normalize_string(value, rules, data_dir)
    return value


def sorted_keys(value):
    """Canonical key order for stored expected bodies (Go sorts on encode)."""
    if isinstance(value, dict):
        return {key: sorted_keys(value[key]) for key in sorted(value)}
    if isinstance(value, list):
        return [sorted_keys(item) for item in value]
    return value


# ---------------------------------------------------------------------------
# Case scripts
# ---------------------------------------------------------------------------

HELPER_ONLY_KEYS = ("want", "expect")


HTTP_METHODS = frozenset({"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD"})


def S(name, actor="anonymous", method="GET", path="", **kw):
    """One scripted step. Helper-only keys (want, expect) stay out of the fixture.

    S(name, "POST", path...) is shorthand for an anonymous POST (the path may be
    positional or keyword).
    """
    if actor.upper() in HTTP_METHODS:
        actor, method, path = "anonymous", actor.upper(), path or method
    step = {"name": name, "actor": actor, "method": method, "path": path}
    step.update({key: val for key, val in kw.items() if val is not None})
    return step


def F(filename, content, mime="text/plain", field="file"):
    """A multipart file part."""
    return {"field": field, "filename": filename, "content_base64": base64.b64encode(content).decode(), "content_type": mime}


def raw(obj) -> str:
    """Exact request bytes as base64 (use when a number literal must not be re-serialized)."""
    return base64.b64encode(json.dumps(obj, ensure_ascii=False, separators=(",", ":")).encode()).decode()


@dataclass
class Case:
    name: str
    description: str
    steps: list
    rules: Rules | None = None
    finding: str | None = None
    exclusive: bool = False  # binds a fixed port: must run with no other worker

    def __post_init__(self):
        if self.rules is None:
            self.rules = Rules()
        names = [step["name"] for step in self.iter_steps()]
        dup = sorted({n for n in names if names.count(n) > 1})
        if dup:
            raise ValueError(f"{self.name}: duplicate step names {dup}")

    def iter_steps(self):
        for step in self.steps:
            yield step
            yield from step.get("sse", {}).get("trigger", [])

    @property
    def principals(self) -> list:
        seen = []
        for step in self.iter_steps():
            actor = step.get("actor", "anonymous")
            if actor != "anonymous" and actor not in seen:
                seen.append(actor)
        return [{"principal_key": key, "position_id": PRINCIPAL_CATALOG[key][0], "display_name": PRINCIPAL_CATALOG[key][1], "is_human": PRINCIPAL_CATALOG[key][2]} for key in seen]


FLOW = Rules(voucher_number=True)  # flow cases opt into R10
FLOW_PACK = replace(FLOW, reporting_pack=True)  # ... and R11 where a response embeds the pack

RECEIPT = b"RECEIPT AU-OPC-01\nSaaS subscription invoice INV-7002\nAmount AUD 200.00\nThank you.\n"
RECEIPT_2 = b"RECEIPT AU-OPC-01\nSaaS subscription invoice INV-7003\nAmount AUD 120.00\nThank you.\n"
PDF = b"%PDF-1.4\n1 0 obj<</Type/Catalog>>endobj\ntrailer<</Root 1 0 R>>\n%%EOF\n"
DOC = b"INVOICE INV-7003\nAcme Cloud Pty Ltd\nAmount due AUD 480.00\nDue 2026-11-12\n"
DOC_2 = b"INVOICE INV-7004\nAcme Cloud Pty Ltd\nAmount due AUD 90.00\nPaid by director\n"
DOC_BILL = b"INVOICE INV-7101\nAcme Cloud Pty Ltd\nAmount due AUD 200.00\n"

SPLIT = {"entity_code": ENTITY, "expense_description": "Founder travel mixed with business", "gross_amount_paid": "1100.0000", "tax_rate": "0.10", "business_use_pct": "0.70", "evidence_uri": "s3://evidence/travel-101.pdf"}
AJE = {"entity_code": ENTITY, "debit_account_code": "6100", "credit_account_code": "2110", "amount": "1500.0000", "memo": "Accrued external CPA review fee", "statement_ref": "AP"}
JE_LINES = [{"accountCode": "6010", "debit": 100, "credit": 0}, {"accountCode": "1010", "debit": 0, "credit": 100}]
FORECAST_DRIVERS = {"scenarioId": "base", "scenarioName": "Base Operating Plan", "quarterlyRevGrowthPct": 11.5, "cloudCogsRatioPct": 14.5, "quarterlyOpexGrowthPct": 5, "effectiveTaxRatePct": 21}
BUDGET_ROW = {"accountCode": "6399", "accountName": "New department", "department": "Engineering", "category": "Expense", "q4Budget": 50000, "customActual": 45000}
ATTACHMENT = {"id": "receipt", "name": "receipt.txt", "mimeType": "text/plain", "dataUrl": "data:text/plain;base64," + base64.b64encode(b"Test evidence").decode()}


def voucher_lines(dr="200.0000", cr="200.0000", memo="SaaS subscription consumed"):
    return [
        {"account_code": "6100", "debit": dr, "credit": "0.0000", "memo": memo},
        {"account_code": "1420", "debit": "0.0000", "credit": cr},
    ]


def create_draft(name, memo, var="jid", date="2026-10-18", amount="200.0000"):
    body = {"entity_code": ENTITY, "period": "2026-10", "accounting_date": date, "memo": memo, "lines": voucher_lines(amount, amount)}
    return S(name, AP, "POST", f"{API}/vouchers", json=body, capture={var: "voucher.journal_id"}, want=200)


def attach(name, jid="{jid}", content=RECEIPT, filename="receipt.txt", mime="text/plain", capture=None):
    return S(name, AP, "POST", f"{API}/vouchers/{jid}/attachments", file=F(filename, content, mime), capture=capture, want=200)


def submit(name, jid="{jid}"):
    return S(name, AP, "POST", f"{API}/vouchers/{jid}/submit", json={}, want=200)


def approve(name, jid="{jid}", actor=CPA):
    return S(name, actor, "POST", f"{API}/vouchers/{jid}/approve", json={}, want=200)


def pending_voucher(prefix, memo, var="jid", **kw):
    """create draft -> attach evidence -> submit (PENDING_CHECKER)."""
    return [
        create_draft(f"{prefix} create draft", memo, var=var, **kw),
        attach(f"{prefix} attach receipt", jid="{" + var + "}"),
        submit(f"{prefix} submit", jid="{" + var + "}"),
    ]


def posted_voucher(prefix, memo, var="jid", **kw):
    return [*pending_voucher(prefix, memo, var=var, **kw), approve(f"{prefix} approve", jid="{" + var + "}")]


def monolith(name, actor, action, payload, n, want=200, rev="{rev}", expect=None):
    """A Monolith command with a fixed command id; captures the new revision on success."""
    body = {"action": action, "payload": payload, "revision": rev, "commandId": f"10000000-0000-4000-8000-{n:012d}"}
    return S(name, actor, "POST", f"{API}/monolith/commands", json=body, capture={"rev": "revision"} if want == 200 else None, want=want, expect=expect)


def workspace(name, actor=CPA, path=f"{API}/monolith/workspace", capture=None):
    return S(name, actor, "GET", path, capture=capture or {"rev": "revision"}, want=200)


def capture_ws(name, actor, var, path):
    return workspace(name, actor, capture={var: path})


def upload_doc(name, content=DOC, filename="supplier-invoice.txt", form=None, capture=None, expect=None):
    data = {"entity_code": ENTITY, "doc_type": "bill", "doc_date": "2026-10-12", "counterparty_name": "", "amount": "480.00", "currency": "", "note": "October hosting"}
    data.update(form or {})
    return S(name, AP, "POST", f"{API}/documents", form=data, file=F(filename, content), capture=capture, want=200, expect=expect)


def posted_doc_voucher(prefix, memo, var="jid", content=DOC_BILL, amount="200.00"):
    """capture -> to-voucher -> submit -> approve (POSTED), for a voucher that the reference can reverse.

    Only document-derived journals carry a persisted entry_layer; a voucher created
    through POST /vouchers has none and the reference refuses to reverse it
    (REVERSAL_INVALID). See the "reversal originals" note in the module docstring.
    """
    return [
        upload_doc(f"{prefix} upload", content=content, form={"amount": amount}, capture={f"doc_{prefix}": "document.document_id"}),
        S(f"{prefix} to-voucher", AP, "POST", f"{API}/documents/{{doc_{prefix}}}/to-voucher", json={"debit_account_code": "6100", "credit_account_code": "1420", "memo": memo}, capture={var: "journal_id"}, want=200),
        submit(f"{prefix} submit"),
        approve(f"{prefix} approve"),
    ]


def seed_fresh_start():
    steps = [S("system overview", CPA, path=f"{API}/system/overview", want=200), S("principals", CPA, path=f"{API}/principals", want=200)]
    for route in ("accounts", "chart-of-accounts", "periods", "tax-codes", "counterparties"):
        for code in ENTITIES:
            steps.append(S(f"{route} {code}", CPA, path=f"{API}/entities/{code}/{route}", want=200))
    steps += [
        S("counterparties vendor filter", CPA, path=f"{API}/entities/{ENTITY}/counterparties?counterparty_type=VENDOR", want=200),
        S("trial-balance", CPA, path=f"{API}/ledger/trial-balance?entity_code={ENTITY}", want=200),
        S("trial-balance other entity", CPA, path=f"{API}/ledger/trial-balance?entity_code=CN-OPC-01", want=200),
        S("trial-balance prior period", CPA, path=f"{API}/ledger/trial-balance?entity_code={ENTITY}&period=2026-09", want=200),
        S("trial-balance-proof", CPA, path=f"{API}/entities/{ENTITY}/trial-balance-proof", want=200),
        S("vouchers list", CPA, path=f"{API}/vouchers?entity_code={ENTITY}", want=200),
        S("vouchers list other entity", CPA, path=f"{API}/vouchers?entity_code=HK-SME-01", want=200),
        S("vouchers list draft filter", CPA, path=f"{API}/vouchers?entity_code={ENTITY}&status=DRAFT&period=2026-10", want=200),
        S("documents list", CPA, path=f"{API}/documents?entity_code={ENTITY}", want=200),
        S("pending journals", CPA, path=f"{API}/journals/pending", want=200),
        S("pending journals by entity", CPA, path=f"{API}/journals/pending?entity_code={ENTITY}", want=200),
        S("ledger journals", CPA, path=f"{API}/ledger/journals", want=200),
        S("mcp surfaces", CPA, path=f"{API}/mcp/surfaces", want=200),
        S("account ledger 1110", CPA, path=f"{API}/ledger/accounts/1110?entity_code={ENTITY}", want=200),
        S("cash-flow-breakdown", CPA, path=f"{API}/ledger/cash-flow-breakdown?entity_code={ENTITY}", want=200),
        S("agent activity", CPA, path=f"{API}/audit/agent-activity", want=200),
        S("no-human-review", CPA, path=f"{API}/audit/no-human-review", want=200),
        workspace("monolith workspace"),
        S("monolith trial-balance", CPA, path=f"{API}/monolith/trial-balance", want=200),
    ]
    return Case("seed_fresh_start", "Reference-data reads immediately after startup, before any mutation.", steps, FLOW)


def auth_login():
    steps = [
        S("login disallowed origin", "POST", path=LOGIN, headers={"Origin": "https://evil.example"}, json={"username": CPA, "password": "not-the-password"}, want=403),
        S("login wrong password", "POST", path=LOGIN, json={"username": CPA, "password": "not-the-password"}, want=401),
        S("login unknown user", "POST", path=LOGIN, json={"username": "unknown-account", "password": "not-the-password"}, want=401),
        S("login", CPA, "POST", LOGIN, json={"username": CPA, "password": "{password}"}, autologin=False, capture={"tok": "$cookie.aas_session"}, want=200),
        S("me", CPA, path=f"{API}/auth/me", want=200),
        S("me again", CPA, path=f"{API}/auth/me", want=200),
        S("logout without csrf", CPA, "POST", f"{API}/auth/logout", csrf=False, want=403),
        S("logout wrong origin", CPA, "POST", f"{API}/auth/logout", headers={"Origin": "https://evil.example"}, want=403),
        S("logout allowed origin", CPA, "POST", f"{API}/auth/logout", headers={"Origin": "http://localhost:5173"}, want=200),
        S("me after logout with revoked cookie", path=f"{API}/auth/me", headers={"Cookie": "aas_session={tok}"}, want=401),
        S("login again", CPA, "POST", LOGIN, json={"username": CPA, "password": "{password}"}, autologin=False, want=200),
        S("logout", CPA, "POST", f"{API}/auth/logout", want=200),
    ]
    return Case("auth_login", "Login, /auth/me, logout, CSRF and Origin gates on a session.", steps)


def auth_throttle():
    """Every attempt charges a per-account and a per-peer bucket; the fifth failure locks both.

    The lock lasts 30 s x 2^(failures - 5) (at most 900 s); with the frozen clock it never
    lifts inside a case, so every later login from this client is refused with Retry-After 900.
    """
    bad = {"username": FND, "password": "not-the-password"}
    steps = [S(f"bad login {i}", "POST", LOGIN, json=bad, want=401 if i <= 5 else 429) for i in range(1, 7)]
    steps.append(S("good login while locked", FND, "POST", LOGIN, json={"username": FND, "password": "{password}"}, autologin=False, want=429))
    steps.append(S("other account same peer locked", "POST", LOGIN, json={"username": CPA, "password": "not-the-password"}, want=429))
    steps.append(S("validation still runs", "POST", LOGIN, json={"username": "", "password": "x"}, want=422))
    return Case("auth_throttle", "Login throttle: the fifth failure locks the account and the peer bucket; Retry-After 900.", steps)


def auth_admin():
    steps = [
        S("admin overview", ADM, path=f"{API}/admin/overview", want=200),
        S("admin workspace denied", ADM, path=f"{API}/monolith/workspace", want=403),
        S("admin reporting denied", ADM, path=f"{API}/reporting/{ENTITY}/2026-10", want=403),
        S("admin vouchers denied", ADM, path=f"{API}/vouchers?entity_code={ENTITY}", want=403),
        S("admin backup", ADM, "POST", f"{API}/desktop/backup", want=200),
        S("fm overview denied", FM, path=f"{API}/admin/overview", want=403),
        S("fm backup denied", FM, "POST", f"{API}/desktop/backup", want=403),
        S("admin overview after", ADM, path=f"{API}/admin/overview", want=200),
    ]
    return Case("auth_admin", "ADMIN-only governance: overview and backup; separation from accounting reads.", steps)


def auth_unauthenticated():
    steps = []
    families = [
        ("GET", "/monolith/workspace"), ("GET", "/ledger/journals"), ("GET", "/admin/overview"), ("GET", "/auth/me"),
        ("GET", "/events/stream"), ("GET", "/mcp/surfaces"), ("GET", "/system/overview"), ("GET", f"/documents?entity_code={ENTITY}"),
        ("POST", "/desktop/backup"), ("POST", "/vouchers"), ("POST", "/auth/logout"),
    ]
    for method, path in families:
        body = {} if method == "POST" and path == "/vouchers" else None
        steps.append(S(f"anonymous {method} {path}", method, path=f"{API}{path}", json=body, want=401))
    steps += [
        S("bogus bearer", path=f"{API}/auth/me", headers={"Authorization": "Bearer aas1.nope"}, want=401),
        S("non-bearer scheme", path=f"{API}/auth/me", headers={"Authorization": "Basic YWRtaW46eA=="}, want=401),
        S("bogus session cookie", path=f"{API}/auth/me", headers={"Cookie": "aas_session=bogus"}, want=401),
        S("fixture-shaped bearer of an unprovisioned key", path=f"{API}/auth/me", headers={"Authorization": "Bearer aas1.fixture-nobody-provisioned-this"}, want=401),
    ]
    return Case("auth_unauthenticated", "The 401 shape of every path family without a valid principal.", steps)


def validation_errors():
    cmd = f"{API}/monolith/commands"
    steps = [
        S("login empty username", "POST", LOGIN, json={"username": "", "password": "x"}, want=422),
        S("login extra field", "POST", LOGIN, json={"username": CPA, "password": "x", "role": "ADMIN"}, want=422),
        S("login non-object", "POST", LOGIN, json=["x"], want=422),
        S("voucher extra field", AP, "POST", f"{API}/vouchers", json={"created_by_principal_key": "cpa-griffin"}, want=422),
        S("voucher line wrong type", AP, "POST", f"{API}/vouchers", json={"lines": [{"account_code": "6100", "debit": "abc"}, {"account_code": "1420", "credit": 5}]}, want=422),
        S("voucher line missing account", AP, "POST", f"{API}/vouchers", json={"lines": [{"debit": "10"}, {"account_code": "1420", "credit": "10"}]}, want=422),
        S("voucher no body", AP, "POST", f"{API}/vouchers", want=422),
        S("monolith missing commandId", CPA, "POST", cmd, json={"action": "journal.create", "payload": {}, "revision": 0}, want=422),
        S("monolith bad revision and uuid", CPA, "POST", cmd, json={"action": "x", "payload": {}, "revision": -1, "commandId": "nope"}, want=422),
        S("monolith extra field", CPA, "POST", cmd, json={"action": "x", "payload": {}, "revision": 0, "commandId": "10000000-0000-4000-8000-000000000001", "actor": "me"}, want=422),
        S("monolith invalid json", CPA, "POST", cmd, raw_base64=base64.b64encode(b"{bad json").decode(), content_type="application/json", want=422),
        S("monolith payload not object", CPA, "POST", cmd, json={"action": "x", "payload": [], "revision": 0, "commandId": "10000000-0000-4000-8000-000000000002"}, want=422),
        S("document missing file", AP, "POST", f"{API}/documents", form={"entity_code": ENTITY}, want=422),
        S("document missing entity", AP, "POST", f"{API}/documents", file=F("a.txt", b"x"), want=422),
        S("to-voucher extra field", AP, "POST", f"{API}/documents/{ZERO_UUID}/to-voucher", json={"debit_account_code": "6100", "credit_account_code": "1420", "entity": "x"}, want=422),
        S("reject reason wrong type", CPA, "POST", f"{API}/vouchers/{ZERO_UUID}/reject", json={"reason": 5}, want=422),
        S("aje missing fields", AP, "POST", f"{API}/reporting/aje", json={"debit_account_code": "6100"}, want=422),
        S("review extra field", CPA, "POST", f"{API}/journals/{ZERO_UUID}/review", json={"action": "APPROVE", "reviewer_principal_key": "x"}, want=422),
        S("lock extra field", FM, "POST", f"{API}/reporting/{ENTITY}/2026-10/lock", json={"x": 1}, want=403),
        S("voucher not found", CPA, path=f"{API}/vouchers/nope", want=404),
        S("unknown route", CPA, path=f"{API}/nope", want=404),
    ]
    return Case("validation_errors", "FastAPI validation bodies (422) and not-found shapes the frontend surfaces.", steps, FLOW)


def access_matrix_read():
    tb = f"{API}/ledger/trial-balance?entity_code={ENTITY}"
    steps = [
        S("ap trial-balance", AP, path=tb, want=403),
        S("ap vouchers list", AP, path=f"{API}/vouchers?entity_code={ENTITY}", want=403),
        S("ap accounts", AP, path=f"{API}/entities/{ENTITY}/accounts", want=403),
        S("cashier reporting", CASH, path=f"{API}/reporting/{ENTITY}/2026-10", want=403),
        S("ap agent-activity", AP, path=f"{API}/audit/agent-activity", want=403),
        S("ap no-human-review", AP, path=f"{API}/audit/no-human-review", want=403),
        S("cashier company-file", CASH, path=f"{API}/desktop/company-file", want=403),
        S("cashier mcp surfaces", CASH, path=f"{API}/mcp/surfaces", want=403),
        S("ap workspace", AP, path=f"{API}/monolith/workspace", want=403),
        S("cashier monolith trial-balance", CASH, path=f"{API}/monolith/trial-balance", want=403),
        S("ap monolith command", AP, "POST", f"{API}/monolith/commands", json={"action": "preferences.update", "payload": {}, "revision": 0, "commandId": "10000000-0000-4000-8000-0000000000a1"}, want=403),
        S("admin vouchers", ADM, path=f"{API}/vouchers?entity_code={ENTITY}", want=403),
        S("admin ledger journals", ADM, path=f"{API}/ledger/journals", want=403),
        S("admin journals pending", ADM, path=f"{API}/journals/pending", want=403),
        S("admin auth me", ADM, path=f"{API}/auth/me", want=200),
        S("founder trial-balance", FND, path=tb, want=200),
        S("auditor trial-balance", AUD, path=tb, want=200),
        S("auditor mcp surfaces", AUD, path=f"{API}/mcp/surfaces", want=200),
        S("auditor workspace", AUD, path=f"{API}/monolith/workspace", want=200),
        S("gl bot workspace", GLC, path=f"{API}/monolith/workspace", want=200),
        S("fm human workspace", FM, path=f"{API}/monolith/workspace", want=200),
    ]
    return Case("access_matrix_read", "enforce_api_access on GET: account scope, workspace scope and governance branches by position.", steps, FLOW)


def access_matrix_write():
    v = f"{API}/vouchers"
    chart = f"{API}/entities/{ENTITY}/chart-of-accounts"
    steps = [
        S("fm lock", FM, "POST", f"{API}/reporting/{ENTITY}/2026-10/lock", json={}, want=403),
        S("ap close", AP, "POST", f"{API}/entities/{ENTITY}/periods/2026-10/close", json={}, want=403),
        S("fm close", FM, "POST", f"{API}/entities/{ENTITY}/periods/2026-10/close", json={}, want=403),
        S("founder review", FND, "POST", f"{API}/journals/{ZERO_UUID}/review", json={"action": "APPROVE"}, want=403),
        S("ap approve", AP, "POST", f"{v}/{ZERO_UUID}/approve", json={}, want=403),
        S("ap review", AP, "POST", f"{API}/journals/{ZERO_UUID}/review", json={"action": "APPROVE"}, want=403),
        S("cpa reject without reason", CPA, "POST", f"{v}/{ZERO_UUID}/reject", json={}, want=400),
        S("ap chart upsert", AP, "PUT", f"{chart}/6997", json={}, want=403),
        S("cashier voucher create", CASH, "POST", v, json={"lines": []}, want=403),
        S("ar webhook", AR, "POST", f"{API}/webhooks/personal-expense-split", json=SPLIT, want=403),
        S("cpa voucher create", CPA, "POST", v, json={"lines": []}, want=403),
        S("cpa chart upsert", CPA, "PUT", f"{chart}/6996", json={}, want=403),
        S("founder voucher create", FND, "POST", v, json={"lines": []}, want=403),
        S("founder aje", FND, "POST", f"{API}/reporting/aje", json=AJE, want=403),
        S("auditor voucher create", AUD, "POST", v, json={"lines": []}, want=403),
        S("admin backup", ADM, "POST", f"{API}/desktop/backup", want=200),
        S("cpa backup", CPA, "POST", f"{API}/desktop/backup", want=403),
        S("gl human voucher create", GL, "POST", v, json={"lines": voucher_lines()}, want=403),
        S("gl human chart upsert", GL, "PUT", f"{chart}/6995", json={}, want=403),
        S("gl bot chart upsert", GLC, "PUT", f"{chart}/6994", json={}, want=403),
        S("gl bot voucher create", GLC, "POST", v, json={"lines": []}, want=403),
        S("fm bot voucher create", FMB, "POST", v, json={"lines": []}, want=400),
        S("fm human voucher create", FM, "POST", v, json={"lines": []}, want=400),
        S("fm human chart upsert", FM, "PUT", f"{chart}/6999", json={"account_name": "Provision expense", "account_type": "EXPENSE"}, want=200),
        S("fm bot chart upsert", FMB, "PUT", f"{chart}/6998", json={"account_name": "Bot-created account"}, want=200),
        S("chart after upsert", CPA, path=f"{chart}?include_inactive=true", want=200),
        S("chart invalid type", FM, "PUT", f"{chart}/6997", json={"account_type": "WEIRD"}, want=400),
        S("trial-balance after upsert", CPA, path=f"{API}/ledger/trial-balance?entity_code={ENTITY}", want=200),
        S("accounts route unchanged", CPA, path=f"{API}/entities/{ENTITY}/accounts", want=200),
    ]
    return Case("access_matrix_write", "enforce_api_access on writes: MFA, review, command and prepare gates; chart upsert by the finance manager.", steps, FLOW)


def vouchers_flow_draft_to_pending():
    steps = [
        create_draft("v create draft", "Prepaid SaaS consumed in October"),
        attach("v attach receipt"),
        S("get draft", CPA, path=f"{API}/vouchers/{{jid}}", want=200),
        S("vouchers list draft filter", CPA, path=f"{API}/vouchers?entity_code={ENTITY}&status=DRAFT&period=2026-10", want=200),
        S("update voucher", AP, "PUT", f"{API}/vouchers/{{jid}}", json={"memo": "Prepaid SaaS consumed in October (revised)", "lines": voucher_lines("250.0000", "250.0000")}, want=200),
        S("get updated", CPA, path=f"{API}/vouchers/{{jid}}", want=200),
        submit("v submit"),
        S("get voucher", CPA, path=f"{API}/vouchers/{{jid}}", want=200),
        S("vouchers list", CPA, path=f"{API}/vouchers?entity_code={ENTITY}", want=200),
        S("vouchers list pending filter", CPA, path=f"{API}/vouchers?entity_code={ENTITY}&status=PENDING_CHECKER&period=2026-10", want=200),
        S("pending journals", CPA, path=f"{API}/journals/pending?entity_code={ENTITY}", want=200),
        S("pending journals all", CPA, path=f"{API}/journals/pending", want=200),
        S("submit again", AP, "POST", f"{API}/vouchers/{{jid}}/submit", json={}, want=400),
        S("update pending", AP, "PUT", f"{API}/vouchers/{{jid}}", json={"memo": "late edit"}, want=400),
    ]
    return Case("vouchers_flow_draft_to_pending", "Draft: create, read, list, edit, evidence, submit, pending queue.", steps, FLOW)


def vouchers_flow_review_post():
    steps = [
        *pending_voucher("v", "Prepaid SaaS consumed in October"),
        S("gl approve escalates", GL, "POST", f"{API}/vouchers/{{jid}}/approve", json={}, want=200),
        S("voucher awaiting cpa", CPA, path=f"{API}/vouchers/{{jid}}", want=200),
        approve("cpa approves"),
        S("approve again", CPA, "POST", f"{API}/vouchers/{{jid}}/approve", json={}, want=409),
        S("voucher posted", CPA, path=f"{API}/vouchers/{{jid}}", want=200),
        S("vouchers posted filter", CPA, path=f"{API}/vouchers?entity_code={ENTITY}&status=POSTED", want=200),
        S("account ledger 6100", CPA, path=f"{API}/ledger/accounts/6100?entity_code={ENTITY}", want=200),
        S("account ledger 1420", CPA, path=f"{API}/ledger/accounts/1420?entity_code={ENTITY}", want=200),
        S("trial-balance", CPA, path=f"{API}/ledger/trial-balance?entity_code={ENTITY}", want=200),
        S("trial-balance-proof", CPA, path=f"{API}/entities/{ENTITY}/trial-balance-proof", want=200),
        S("cash-flow-breakdown", CPA, path=f"{API}/ledger/cash-flow-breakdown?entity_code={ENTITY}", want=200),
        S("pending journals", CPA, path=f"{API}/journals/pending?entity_code={ENTITY}", want=200),
        S("agent activity", CPA, path=f"{API}/audit/agent-activity", want=200),
        S("no-human-review", CPA, path=f"{API}/audit/no-human-review", want=200),
        S("ledger journals", CPA, path=f"{API}/ledger/journals", want=200),
    ]
    return Case("vouchers_flow_review_post", "Review: chief-accountant escalation, CPA approval, posting and the derived ledger reads.", steps, FLOW)


def vouchers_flow_reject_void():
    j = f"{API}/vouchers/{{jid}}"
    steps = [
        *pending_voucher("v", "Office fit-out charged to prepayments"),
        S("reject without reason", CPA, "POST", f"{j}/reject", json={}, want=400),
        S("reject", CPA, "POST", f"{j}/reject", json={"reason": "Not a prepayment; use 6100 only"}, want=200),
        S("voucher rejected", CPA, path=j, want=200),
        S("review rejected again", CPA, "POST", f"{API}/journals/{{jid}}/review", json={"action": "REJECT", "rejection_reason": "again"}, want=409),
        S("approve rejected", CPA, "POST", f"{j}/approve", json={}, want=409),
        S("edit rejected back to draft", AP, "PUT", j, json={"memo": "Office fit-out expensed"}, want=200),
        S("void without reason", AP, "POST", f"{j}/void", json={}, want=400),
        S("void", AP, "POST", f"{j}/void", json={"reason": "Entered twice"}, want=200),
        S("void again", AP, "POST", f"{j}/void", json={"reason": "again"}, want=400),
        S("voucher void", CPA, path=j, want=200),
        S("submit void", AP, "POST", f"{j}/submit", json={}, want=400),
        S("vouchers list with void", CPA, path=f"{API}/vouchers?entity_code={ENTITY}", want=200),
    ]
    return Case("vouchers_flow_reject_void", "Rejection with a mandatory reason, edit-back-to-draft, and void by the maker.", steps, FLOW)


def vouchers_flow_reverse():
    steps = [
        *posted_doc_voucher("v", "Prepaid SaaS consumed in October"),
        S("reverse by non-maker", GL, "POST", f"{API}/vouchers/{{jid}}/reverse", json={"reason": "wrong period"}, want=403),
        S("reverse", AP, "POST", f"{API}/vouchers/{{jid}}/reverse", json={"reason": "Wrong month"}, capture={"rid": "voucher.journal_id"}, want=200),
        S("reversal draft", CPA, path=f"{API}/vouchers/{{rid}}", want=200),
        submit("submit reversal", jid="{rid}"),
        approve("approve reversal", jid="{rid}"),
        S("original reversed", CPA, path=f"{API}/vouchers/{{jid}}", want=200),
        S("reversal posted", CPA, path=f"{API}/vouchers/{{rid}}", want=200),
        S("reverse again", AP, "POST", f"{API}/vouchers/{{jid}}/reverse", json={"reason": "again"}, want=400),
        S("reverse the reversal", AP, "POST", f"{API}/vouchers/{{rid}}/reverse", json={"reason": "nope"}, want=400),
        S("account ledger 6100", CPA, path=f"{API}/ledger/accounts/6100?entity_code={ENTITY}", want=200),
        S("trial-balance", CPA, path=f"{API}/ledger/trial-balance?entity_code={ENTITY}", want=200),
        S("trial-balance-proof", CPA, path=f"{API}/entities/{ENTITY}/trial-balance-proof", want=200),
        S("cash-flow-breakdown", CPA, path=f"{API}/ledger/cash-flow-breakdown?entity_code={ENTITY}", want=200),
        S("vouchers list", CPA, path=f"{API}/vouchers?entity_code={ENTITY}", want=200),
        S("ledger journals", CPA, path=f"{API}/ledger/journals", want=200),
    ]
    return Case("vouchers_flow_reverse", "Correction by reversal: mirror voucher, same review path, original marked REVERSED.", steps, FLOW)


def vouchers_flow_attachments():
    j = f"{API}/vouchers/{{jid}}"
    steps = [
        create_draft("v create draft", "SaaS invoices for October"),
        attach("upload receipt", capture={"stored": "attachment.stored_name"}),
        attach("upload pdf", content=PDF, filename="invoice.pdf", mime="application/pdf", capture={"stored2": "attachment.stored_name"}),
        S("voucher with evidence", CPA, path=j, want=200),
        S("download receipt", CPA, path=f"{API}/attachments/{ENTITY}/{{stored}}", want=200),
        S("download pdf", CPA, path=f"{API}/attachments/{ENTITY}/{{stored2}}", want=200),
        S("download unknown", CPA, path=f"{API}/attachments/{ENTITY}/nope.txt", want=404),
        S("upload empty", AP, "POST", f"{j}/attachments", file=F("empty.txt", b""), want=400),
        S("detach pdf", AP, "DELETE", f"{j}/attachments/{{stored2}}", want=200),
        S("voucher after detach", CPA, path=j, want=200),
        S("detach unknown name", AP, "DELETE", f"{j}/attachments/zzz", want=200),
        S("upload other ap identity", BM, "POST", f"{j}/attachments", file=F("x.txt", b"x"), want=403),
        S("detach other ap identity", BM, "DELETE", f"{j}/attachments/{{stored}}", want=403),
        submit("submit"),
        approve("approve"),
        S("upload after posting", AP, "POST", f"{j}/attachments", file=F("late.txt", b"late"), want=400),
        S("detach after posting", AP, "DELETE", f"{j}/attachments/{{stored}}", want=400),
        S("voucher posted", CPA, path=j, want=200),
    ]
    return Case("vouchers_flow_attachments", "Evidence: upload, download, detach (tombstone), ownership and immutability.", steps, FLOW)


def vouchers_flow_refusals():
    v = f"{API}/vouchers"
    lines = voucher_lines()

    def refused(name, body, want):
        return S(name, AP, "POST", v, json=body, want=want)

    steps = [
        refused("unbalanced", {"lines": voucher_lines("100.0000", "99.0000")}, 400),
        refused("single line", {"lines": [{"account_code": "6100", "debit": "10.0000"}]}, 400),
        refused("negative amount", {"lines": [{"account_code": "6100", "debit": "-10.0000"}, {"account_code": "1420", "credit": "10.0000"}]}, 400),
        refused("debit and credit on one line", {"lines": [{"account_code": "6100", "debit": "10.0000", "credit": "10.0000"}, {"account_code": "1420", "credit": "10.0000"}]}, 400),
        refused("zero line", {"lines": [{"account_code": "6100", "debit": "0.0000"}, {"account_code": "1420", "credit": "0.0000"}]}, 400),
        refused("unknown account", {"lines": [{"account_code": "9999", "debit": "10.0000"}, {"account_code": "1420", "credit": "10.0000"}]}, 403),
        refused("out of scope account", {"lines": [{"account_code": "2190", "debit": "10.0000"}, {"account_code": "1420", "credit": "10.0000"}]}, 403),
        refused("unknown entity", {"entity_code": "XX-00", "lines": lines}, 400),
        refused("bad date format", {"accounting_date": "10/20/2026", "lines": lines}, 400),
        refused("control account draft", {"memo": "Accrual", "lines": [{"account_code": "6100", "debit": "10.0000"}, {"account_code": "2110", "credit": "10.0000"}]}, 200),
        create_draft("v create draft", "Target for ownership refusals"),
        attach("v attach receipt"),
    ]
    steps[9]["capture"] = {"ctrl": "voucher.journal_id"}
    steps += [
        S("control account submit refused", AP, "POST", f"{v}/{{ctrl}}/submit", json={}, want=400),
        S("edit by other ap identity", BM, "PUT", f"{v}/{{jid}}", json={"memo": "hijack"}, want=403),
        S("submit by other ap identity", BM, "POST", f"{v}/{{jid}}/submit", json={}, want=403),
        S("void by other ap identity", BM, "POST", f"{v}/{{jid}}/void", json={"reason": "hijack"}, want=403),
        S("reverse a draft", AP, "POST", f"{v}/{{jid}}/reverse", json={"reason": "nope"}, want=400),
        S("voucher not found", CPA, path=f"{v}/{ZERO_UUID}", want=404),
        S("submit not found", AP, "POST", f"{v}/{ZERO_UUID}/submit", json={}, want=404),
    ]
    return Case("vouchers_flow_refusals", "Structural, scope, state and ownership refusals of the voucher path.", steps, FLOW)


def documents_flow():
    d = f"{API}/documents"
    steps = [
        upload_doc("upload", capture={"doc": "document.document_id"}),
        S("upload same bytes", AP, "POST", d, form={"entity_code": ENTITY, "doc_type": "INVOICE", "doc_date": "2026-10-12", "amount": "480.00"}, file=F("same-bytes.txt", DOC), want=200),
        S("documents list", CPA, path=f"{d}?entity_code={ENTITY}", want=200),
        S("to-voucher", AP, "POST", f"{d}/{{doc}}/to-voucher", json={"debit_account_code": "6100", "credit_account_code": "1420", "memo": "October hosting"}, capture={"jid": "journal_id"}, want=200),
        S("voucher from document", CPA, path=f"{API}/vouchers/{{jid}}", want=200),
        S("to-voucher again", AP, "POST", f"{d}/{{doc}}/to-voucher", json={"debit_account_code": "6100", "credit_account_code": "1420"}, want=400),
        submit("submit"),
        approve("approve"),
        S("document linked", CPA, path=f"{d}?entity_code={ENTITY}", want=200),
        S("download file", CPA, path=f"{d}/{{doc}}/file", want=200),
        upload_doc("upload second", content=DOC_2, filename="director-receipt.txt", form={"doc_type": "receipt", "doc_date": "2026-10-15", "amount": "90.00"}, capture={"doc2": "document.document_id"}),
        S("void without reason", AP, "POST", f"{d}/{{doc2}}/void", json={}, want=400),
        S("void", AP, "POST", f"{d}/{{doc2}}/void", json={"reason": "Paid personally; re-enter via expense split"}, want=200),
        S("void posted document", AP, "POST", f"{d}/{{doc}}/void", json={"reason": "x"}, want=400),
        S("to-voucher voided", AP, "POST", f"{d}/{{doc2}}/to-voucher", json={"debit_account_code": "6100", "credit_account_code": "1420"}, want=400),
        S("documents list final", CPA, path=f"{d}?entity_code={ENTITY}", want=200),
        S("documents void filter", CPA, path=f"{d}?entity_code={ENTITY}&status=VOID", want=200),
        S("vouchers list", CPA, path=f"{API}/vouchers?entity_code={ENTITY}", want=200),
    ]
    return Case("documents_flow", "Capture first: upload, convert to a draft voucher, review, post, void a second capture, download.", steps, FLOW)


def documents_flow_refusals():
    d = f"{API}/documents"
    accounts = {"debit_account_code": "6100", "credit_account_code": "1420"}
    steps = [
        S("invalid doc type", AP, "POST", d, form={"entity_code": ENTITY, "doc_type": "stmt"}, file=F("a.txt", b"x"), want=400),
        S("empty file", AP, "POST", d, form={"entity_code": ENTITY}, file=F("empty.txt", b""), want=400),
        S("unknown entity", AP, "POST", d, form={"entity_code": "XX-00"}, file=F("a.txt", b"x"), want=404),
        upload_doc("upload", capture={"doc": "document.document_id"}),
        S("upload zero-amount document", AP, "POST", d, form={"entity_code": ENTITY, "amount": "0"}, file=F("zero.txt", b"ZERO AMOUNT DOC"), capture={"doc0": "document.document_id"}, want=200),
        S("to-voucher no accounts", AP, "POST", f"{d}/{{doc}}/to-voucher", json={}, want=400),
        S("to-voucher unknown account", AP, "POST", f"{d}/{{doc}}/to-voucher", json=dict(accounts, debit_account_code="9999"), want=400),
        S("to-voucher out of scope", AP, "POST", f"{d}/{{doc}}/to-voucher", json=dict(accounts, credit_account_code="1110"), want=403),
        S("to-voucher zero amount", AP, "POST", f"{d}/{{doc0}}/to-voucher", json=accounts, want=400),
        S("to-voucher by cpa", CPA, "POST", f"{d}/{{doc}}/to-voucher", json=accounts, want=403),
        S("to-voucher unknown document", AP, "POST", f"{d}/{ZERO_UUID}/to-voucher", json=accounts, want=404),
        S("void unknown document", AP, "POST", f"{d}/{ZERO_UUID}/void", json={"reason": "x"}, want=404),
        S("download unknown document", CPA, path=f"{d}/{ZERO_UUID}/file", want=404),
        S("documents by other ap identity", BM, path=f"{d}?entity_code={ENTITY}", want=403),
    ]
    return Case("documents_flow_refusals", "Document intake refusals: type, emptiness, entity, accounts, amount, state.", steps, FLOW)


def monolith_flow_journal_bank():
    steps = [
        workspace("m workspace", FM),
        monolith("m journal draft", FM, "journal.create", {"memo": "Server validated journal", "date": "2026-10-17", "reference": "TEST-JE", "lines": JE_LINES}, 1),
        capture_ws("m capture draft id", FM, "je", "journalEntries.0.id"),
        monolith("m review own draft refused", FM, "journal.review", {"id": "{je}"}, 2, want=403),
        monolith("m cpa reviews", CPA, "journal.review", {"id": "{je}"}, 3),
        monolith("m review again", CPA, "journal.review", {"id": "{je}"}, 4, want=409),
        monolith("m reconcile amount mismatch", FM, "bank.reconcile", {"bankId": "BF-905", "ledgerId": "LC-04"}, 5, want=422),
        monolith("m reconcile", FM, "bank.reconcile", {"bankId": "BF-903", "ledgerId": "LC-04"}, 6),
        monolith("m reconcile again", FM, "bank.reconcile", {"bankId": "BF-903", "ledgerId": "LC-04"}, 7, want=409),
        monolith("m reconcile payroll", FM, "bank.reconcile", {"bankId": "BF-904", "ledgerId": "LC-03"}, 8),
        monolith("m reconcile unknown bank item", FM, "bank.reconcile", {"bankId": "BF-000", "ledgerId": "LC-03"}, 9, want=404),
        monolith("m batch", FM, "bank.batch", {}, 10),
        S("m trial-balance", CPA, path=f"{API}/monolith/trial-balance", want=200),
        S("m workspace final", CPA, path=f"{API}/monolith/workspace", want=200),
    ]
    return Case("monolith_flow_journal_bank", "Manual journal with human review, bank matching and the workspace trial balance.", steps)


def monolith_flow_ar_ap():
    bill = {"vendor": "Test vendor", "reference": "BILL-TEST", "dueDate": "2026-11-15", "expenseAccountCode": "5010", "amount": 50}
    invoice = {"customer": "Halcyon Data Ltd", "dueDate": "2026-11-15", "revenueAccountCode": "4010", "amount": 123.45}
    steps = [
        workspace("m workspace", FM),
        monolith("m invoice", FM, "invoice.create", invoice, 11),
        capture_ws("m capture invoice id", FM, "inv", "receivables.0.id"),
        monolith("m collect", FM, "invoice.collect", {"id": "{inv}"}, 12),
        monolith("m collect again", FM, "invoice.collect", {"id": "{inv}"}, 13, want=409),
        monolith("m bill", FM, "bill.create", bill, 14),
        capture_ws("m capture bill id", FM, "bill", "payables.0.id"),
        monolith("m pay before approval", FM, "bill.pay", {"id": "{bill}"}, 15, want=409),
        monolith("m founder approves bill", FND, "bill.approve", {"id": "{bill}"}, 16),
        monolith("m approve again", FND, "bill.approve", {"id": "{bill}"}, 17, want=409),
        monolith("m pay", FM, "bill.pay", {"id": "{bill}"}, 18),
        monolith("m pay again", FM, "bill.pay", {"id": "{bill}"}, 19, want=409),
        monolith("m founder journal refused", FND, "journal.create", {"memo": "x", "lines": JE_LINES}, 20, want=403),
        monolith("m founder pay refused", FND, "bill.pay", {"id": "{bill}"}, 21, want=403),
        monolith("m cpa invoice refused", CPA, "invoice.create", dict(invoice, amount=1), 22, want=403),
        S("m trial-balance", CPA, path=f"{API}/monolith/trial-balance", want=200),
    ]
    return Case("monolith_flow_ar_ap", "Invoice collection and the bill approve-then-pay lifecycle with action-level authority.", steps)


def monolith_flow_tax_assets_close():
    provision = {"formCode": "Form 100-ES", "jurisdiction": "California", "amount": 88}
    laptop = {"name": "Laptop", "category": "Workstations", "usefulLifeMonths": 12, "costBasis": 1200, "salvageValue": 0}
    steps = [
        workspace("m workspace", FM),
        monolith("m tax filed refused", FM, "tax.update", {"id": "TAX-CA-FRAN", "updates": {"status": "Filed"}}, 31, want=422),
        monolith("m tax bad field", FM, "tax.update", {"id": "TAX-CA-FRAN", "updates": {"nope": 1}}, 32, want=422),
        monolith("m tax unknown", FM, "tax.update", {"id": "TAX-XX", "updates": {}}, 33, want=404),
        monolith("m tax update", FM, "tax.update", {"id": "TAX-CA-FRAN", "updates": {"taxableBase": 1000, "creditsAndDeductions": 0}}, 34),
        monolith("m provision mismatch", FM, "tax.provision", dict(provision, amount=1), 35, want=422),
        monolith("m provision", FM, "tax.provision", provision, 36),
        monolith("m provision again", FM, "tax.provision", provision, 37, want=409),
        monolith("m provision unknown form", FM, "tax.provision", dict(provision, formCode="Nope"), 38, want=404),
        monolith("m register asset", FM, "asset.register", laptop, 39),
        monolith("m register bad life", FM, "asset.register", dict(laptop, name="Bad", usefulLifeMonths=0), 40, want=422),
        monolith("m register bad category", FM, "asset.register", dict(laptop, name="Bad", category="Nope"), 41, want=422),
        monolith("m register salvage over cost", FM, "asset.register", dict(laptop, name="Bad", salvageValue=1300), 42, want=422),
        monolith("m checklist toggle", FM, "close.checklist", {"id": "CLS-04"}, 43),
        monolith("m checklist gate", FM, "close.checklist", {"id": "CLS-06"}, 44, want=422),
        monolith("m checklist unknown", FM, "close.checklist", {"id": "CLS-99"}, 45, want=404),
        monolith("m amortize", FM, "close.amortize", {"id": "SCH-DEF-01"}, 46),
        monolith("m amortize again", FM, "close.amortize", {"id": "SCH-DEF-01"}, 47, want=409),
        S("m trial-balance", CPA, path=f"{API}/monolith/trial-balance", want=200),
    ]
    return Case("monolith_flow_tax_assets_close", "Tax schedule inputs and provision, asset register, close checklist and amortization.", steps)


def monolith_flow_settings():
    alloc = [BUDGET_ROW]
    lunch = [{"accountCode": "6010", "debit": 5}, {"accountCode": "1010", "credit": 5}]
    steps = [
        workspace("m workspace", FM),
        monolith("m preferences", FM, "preferences.update", {"language": "ja", "theme": "dark"}, 51),
        monolith("m preferences bad value", FM, "preferences.update", {"language": "xx"}, 52, want=422),
        monolith("m preferences empty", FM, "preferences.update", {}, 53, want=422),
        monolith("m preferences by cpa", CPA, "preferences.update", {"theme": "light"}, 54),
        monolith("m budget", FM, "budget.save", {"allocations": alloc}, 55),
        monolith("m budget duplicate account", FM, "budget.save", {"allocations": alloc + [dict(BUDGET_ROW)]}, 56, want=422),
        monolith("m budget bad department", FM, "budget.save", {"allocations": [dict(BUDGET_ROW, department="Nope")]}, 57, want=422),
        monolith("m budget not a list", FM, "budget.save", {"allocations": "x"}, 58, want=422),
        monolith("m budget wrong category", FM, "budget.save", {"allocations": [dict(BUDGET_ROW, accountCode="4010", category="Expense")]}, 59, want=422),
        monolith("m forecast", FM, "forecast.save", {"drivers": FORECAST_DRIVERS, "overrides": {"saas-1": 98765}}, 60),
        monolith("m forecast missing driver", FM, "forecast.save", {"drivers": {k: v for k, v in FORECAST_DRIVERS.items() if k != "scenarioId"}, "overrides": {}}, 61, want=422),
        monolith("m forecast bad cell", FM, "forecast.save", {"drivers": FORECAST_DRIVERS, "overrides": {"bogus-1": 5}}, 62, want=422),
        monolith("m forecast bad scenario", FM, "forecast.save", {"drivers": dict(FORECAST_DRIVERS, scenarioId="nope"), "overrides": {}}, 63, want=422),
        monolith("m forecast rate out of range", FM, "forecast.save", {"drivers": dict(FORECAST_DRIVERS, effectiveTaxRatePct=150), "overrides": {}}, 64, want=422),
        monolith("m journal with attachment", FM, "journal.create", {"memo": "Team lunch", "reference": "ATT-1", "attachments": [ATTACHMENT], "lines": lunch}, 65),
        monolith("m journal bad attachment", FM, "journal.create", {"memo": "Team lunch", "reference": "ATT-2", "attachments": [dict(ATTACHMENT, dataUrl="data:text/plain;base64,!!!!")], "lines": JE_LINES}, 66, want=422),
        monolith("m journal bad source", FM, "journal.create", {"memo": "x", "reference": "ATT-3", "source": "Nope", "lines": JE_LINES}, 67, want=422),
        monolith("m agent resolve draft", FM, "agent.resolve", {"id": "AGT-101"}, 68),
        monolith("m agent resolve again", FM, "agent.resolve", {"id": "AGT-101"}, 69, want=409),
        monolith("m agent resolve tax", FM, "agent.resolve", {"id": "AGT-103"}, 70),
        S("m workspace final", CPA, path=f"{API}/monolith/workspace", want=200),
    ]
    return Case("monolith_flow_settings", "Preferences, budget, forecast, attachments and the agent queue.", steps)


def monolith_flow_errors():
    manual = {"memo": "Server validated journal", "date": "2026-10-17", "reference": "TEST-JE", "lines": JE_LINES}
    steps = [
        workspace("m workspace", FM),
        monolith("m unknown action", FM, "nope", {}, 81, want=403),
        monolith("m period lock", FM, "period.lock", {}, 82, want=403),
        monolith("m period unlock", FM, "period.unlock", {}, 83, want=403),
        monolith("m unbalanced", FM, "journal.create", {"memo": "unbalanced", "lines": [{"accountCode": "6010", "debit": 100}, {"accountCode": "1010", "credit": 99}]}, 84, want=422),
        monolith("m unknown account", FM, "journal.create", {"memo": "bad acct", "lines": [{"accountCode": "9999", "debit": 100}, {"accountCode": "1010", "credit": 100}]}, 85, want=422),
        monolith("m bad date", FM, "journal.create", {"memo": "bad date", "date": "not-a-date", "lines": JE_LINES}, 86, want=422),
        monolith("m date outside period", FM, "journal.create", {"memo": "other period", "date": "2026-11-01", "lines": JE_LINES}, 87, want=422),
        monolith("m single line", FM, "journal.create", {"memo": "one line", "lines": [JE_LINES[0]]}, 88, want=422),
        monolith("m nan amount", FM, "journal.create", {"memo": "nan", "lines": [{"accountCode": "6010", "debit": "NaN"}, JE_LINES[1]]}, 89, want=422),
        monolith("m negative amount", FM, "journal.create", {"memo": "neg", "lines": [{"accountCode": "6010", "debit": -100}, {"accountCode": "1010", "credit": -100}]}, 90, want=422),
        monolith("m create", FM, "journal.create", manual, 91),
        monolith("m replay same command", FM, "journal.create", manual, 91),
        monolith("m command id reused", FM, "journal.create", dict(manual, memo="Changed"), 91, want=409),
        monolith("m stale revision", FM, "journal.create", dict(manual, reference="STALE"), 92, rev=0, want=409),
        monolith("m current revision", FM, "journal.create", dict(manual, reference="FRESH"), 93),
        monolith("m agent command", AP, "preferences.update", {}, 94, want=403),
    ]
    return Case("monolith_flow_errors", "Command refusals: authority, validation, replay, reused command id, stale revision.", steps)


def legacy_flow_aje():
    j = f"{API}/journals/{{jid}}"
    steps = [
        S("l post aje", AP, "POST", f"{API}/reporting/aje", json=AJE, capture={"jid": "aje_result.journal_id"}, want=200),
        S("l pending journals", CPA, path=f"{API}/journals/pending?entity_code={ENTITY}", want=200),
        S("l review approve", CPA, "POST", f"{j}/review", json={"action": "APPROVE"}, want=200),
        S("l voucher posted", CPA, path=f"{API}/vouchers/{{jid}}", want=200),
        S("l trial-balance", CPA, path=f"{API}/ledger/trial-balance?entity_code={ENTITY}", want=200),
        S("l trial-balance-proof", CPA, path=f"{API}/entities/{ENTITY}/trial-balance-proof", want=200),
        S("l reporting pack after aje", CPA, path=f"{API}/reporting/{ENTITY}/2026-10", want=200),
        S("l review again", CPA, "POST", f"{j}/review", json={"action": "APPROVE"}, want=409),
        S("l invalid verdict", CPA, "POST", f"{j}/review", json={"action": "MAYBE"}, want=400),
        S("l ledger journals", CPA, path=f"{API}/ledger/journals", want=200),
        S("l no-human-review", CPA, path=f"{API}/audit/no-human-review", want=200),
        S("l pending empty", CPA, path=f"{API}/journals/pending?entity_code={ENTITY}", want=200),
        S("l aje unknown account", AP, "POST", f"{API}/reporting/aje", json=dict(AJE, debit_account_code="9999"), want=400),
        S("l aje other owner", AP, "POST", f"{API}/reporting/aje", json=dict(AJE, debit_account_code="1110", credit_account_code="4100"), want=400),
        S("l aje zero amount", AP, "POST", f"{API}/reporting/aje", json=dict(AJE, amount="0"), want=400),
        S("l aje same account", AP, "POST", f"{API}/reporting/aje", json=dict(AJE, credit_account_code="6100"), want=400),
        S("l aje unknown entity", AP, "POST", f"{API}/reporting/aje", json=dict(AJE, entity_code="XX"), want=400),
        S("l aje by finance manager", FM, "POST", f"{API}/reporting/aje", json=AJE, want=400),
    ]
    return Case("legacy_flow_aje", "Adjusting entry proposal, human review over the legacy journal entrance, effects on the ledger.", steps, FLOW_PACK)


def legacy_flow_split():
    wh = f"{API}/webhooks/personal-expense-split"
    steps = [
        S("l split", AP, "POST", wh, json=SPLIT, capture={"jid": "maker_result.journal_id"}, want=200),
        S("l pending journals", CPA, path=f"{API}/journals/pending?entity_code={ENTITY}", want=200),
        S("l review reject", CPA, "POST", f"{API}/journals/{{jid}}/review", json={"action": "REJECT", "rejection_reason": "Personal portion mislabelled"}, want=200),
        S("l split again", AP, "POST", wh, json=dict(SPLIT, expense_description="Founder travel, corrected"), capture={"jid2": "maker_result.journal_id"}, want=200),
        S("l review approve", CPA, "POST", f"{API}/journals/{{jid2}}/review", json={"action": "APPROVE"}, want=200),
        S("l reporting pack after split", CPA, path=f"{API}/reporting/{ENTITY}/2026-10", want=200),
        S("l trial-balance", CPA, path=f"{API}/ledger/trial-balance?entity_code={ENTITY}", want=200),
        S("l ledger journals", CPA, path=f"{API}/ledger/journals", want=200),
        S("l no-human-review", CPA, path=f"{API}/audit/no-human-review", want=200),
        S("l vouchers list", CPA, path=f"{API}/vouchers?entity_code={ENTITY}", want=200),
        S("l system overview", CPA, path=f"{API}/system/overview", want=200),
        S("l split bad tax rate", AP, "POST", wh, json=dict(SPLIT, tax_rate="0.6"), want=400),
        S("l split bad business pct", AP, "POST", wh, json=dict(SPLIT, business_use_pct="1.5"), want=400),
        S("l split zero gross", AP, "POST", wh, json=dict(SPLIT, gross_amount_paid="0"), want=400),
        S("l split no evidence", AP, "POST", wh, json=dict(SPLIT, evidence_uri=""), want=400),
        S("l split unknown entity", AP, "POST", wh, json=dict(SPLIT, entity_code="XX"), want=400),
        S("l split by finance manager", FM, "POST", wh, json=SPLIT, want=400),
    ]
    return Case("legacy_flow_split", "Mixed-expense webhook, rejection and approval through the legacy review entrance.", steps, FLOW_PACK)


def legacy_flow_review_gates():
    j = f"{API}/journals/{{jid}}"
    steps = [
        S("l post aje", AP, "POST", f"{API}/reporting/aje", json=AJE, capture={"jid": "aje_result.journal_id"}, want=200),
        S("l agent cannot review", GLC, "POST", f"{j}/review", json={"action": "APPROVE"}, want=403),
        S("l review a finalized journal", CPA, "POST", f"{API}/journals/{MIGRATION_JOURNAL}/review", json={"action": "APPROVE"}, want=409),
        S("l chief accountant escalates", GL, "POST", f"{j}/review", json={"action": "APPROVE"}, want=200),
        S("l journal awaiting cpa", CPA, path=f"{API}/journals/pending?entity_code={ENTITY}", want=200),
        S("l cpa posts", CPA, "POST", f"{j}/review", json={"action": "APPROVE"}, want=200),
        S("l ledger journals", CPA, path=f"{API}/ledger/journals", want=200),
    ]
    return Case("legacy_flow_review_gates", "Who may decide: agents never review; escalation to the CPA; finalized journals refuse.", steps, FLOW_PACK)


def legacy_flow_desktop():
    steps = [
        S("d company file", ADM, path=f"{API}/desktop/company-file", want=200),
        S("d backup", ADM, "POST", f"{API}/desktop/backup", want=200),
        S("d company file after backup", ADM, path=f"{API}/desktop/company-file", want=200),
        S("d agent activity", ADM, path=f"{API}/audit/agent-activity", want=200),
        S("d no-human-review", ADM, path=f"{API}/audit/no-human-review", want=200),
        S("d mcp surfaces", ADM, path=f"{API}/mcp/surfaces", want=200),
        S("d cpa company file", CPA, path=f"{API}/desktop/company-file", want=200),
        S("d cpa no-human-review other entity", CPA, path=f"{API}/audit/no-human-review?entity_code=CN-OPC-01", want=200),
        S("d cpa agent activity limit", CPA, path=f"{API}/audit/agent-activity?entity_code=CN-OPC-01&limit=5", want=200),
    ]
    return Case("legacy_flow_desktop", "Governance reads: company file, backup, agent activity, MCP surfaces.", steps, FLOW)


def seed_reporting_packs():
    steps = [S(f"reporting pack {code}", CPA, path=f"{API}/reporting/{code}/2026-10", want=200) for code in ENTITIES]
    steps.append(S("reporting pack quarter", CPA, path=f"{API}/reporting/{ENTITY}/2026-Q4", want=200))
    steps.append(S("reporting pack unknown entity", CPA, path=f"{API}/reporting/XX-00/2026-10", want=404))
    return Case("seed_reporting_packs", "The reporting pack per entity over the seeded ledger (the fabricated credit boxes are normalized, see BL-20).", steps)


def legacy_invalid_period_500():
    steps = [
        S("reporting invalid period", CPA, path=f"{API}/reporting/{ENTITY}/2026-13", want=500),
        S("trial-balance invalid period", CPA, path=f"{API}/ledger/trial-balance?entity_code={ENTITY}&period=2026-13", want=500),
        S("account ledger invalid period", CPA, path=f"{API}/ledger/accounts/1110?entity_code={ENTITY}&period=2026-13", want=404),
    ]
    return Case("legacy_invalid_period_500", "An unparseable period escapes as an unhandled 500 (text/plain) on the reporting and trial-balance reads; the account ledger answers 404 INVALID_PERIOD.", steps, FLOW)


def sse_basic():
    trigger = posted_voucher("s", "SaaS consumed (SSE)")
    return Case("sse_basic", "One journal.posted frame on /events/stream after an approval.", [S("stream", CPA, path=f"{API}/events/stream", sse={"frames": 1, "trigger": trigger}, want=200)], FLOW)


def sse_two_frames():
    trigger = [
        *pending_voucher("a", "Posted over SSE"),
        *pending_voucher("b", "Rejected over SSE", var="jidb", amount="120.0000"),
        approve("a approve"),
        S("b reject", CPA, "POST", f"{API}/vouchers/{{jidb}}/reject", json={"reason": "Duplicate"}, want=200),
    ]
    return Case("sse_two_frames", "Two frames in publish order: journal.posted then proposal.rejected.", [S("stream", CPA, path=f"{API}/events/stream", sse={"frames": 2, "trigger": trigger}, want=200)], FLOW)


def _bl(name, description, steps, finding, rules=FLOW, **kw):
    return Case(name, description, steps, rules, finding=finding, **kw)


def bl02_stale_edit_after_posting():
    j = f"{API}/vouchers/{{jid}}"
    steps = [
        *posted_voucher("v", "Stale edit target"),
        S("v stale edit after posting", AP, "PUT", j, json={"memo": "edited after posting"}, want=400),
        S("v stale submit", AP, "POST", f"{j}/submit", json={}, want=400),
        S("v stale void", AP, "POST", f"{j}/void", json={"reason": "late"}, want=400),
        S("v unchanged", CPA, path=j, want=200),
        S("v account ledger", CPA, path=f"{API}/ledger/accounts/6100?entity_code={ENTITY}", want=200),
    ]
    return _bl("bl02_stale_edit_after_posting", "A client still holding the DRAFT screen edits after the voucher was posted: refused, ledger untouched.", steps, "BL-02")


def bl03_second_reversal_posted():
    steps = [
        *posted_doc_voucher("v", "Original to reverse"),
        S("r first reversal", AP, "POST", f"{API}/vouchers/{{jid}}/reverse", json={"reason": "first"}, capture={"r1": "voucher.journal_id"}, want=200),
        S("r second reversal", AP, "POST", f"{API}/vouchers/{{jid}}/reverse", json={"reason": "second"}, capture={"r2": "voucher.journal_id"}, want=200),
        submit("r submit first", jid="{r1}"),
        submit("r submit second", jid="{r2}"),
        approve("r approve first", jid="{r1}"),
        S("r approve second", CPA, "POST", f"{API}/vouchers/{{r2}}/approve", json={}, want=409),
        S("r account ledger", CPA, path=f"{API}/ledger/accounts/6100?entity_code={ENTITY}", want=200),
        S("r trial-balance", CPA, path=f"{API}/ledger/trial-balance?entity_code={ENTITY}", want=200),
    ]
    return _bl("bl03_second_reversal_posted", "Two reversal drafts may exist; only one can post.", steps, "BL-03")


def bl04_date_period_cutoff():
    v = f"{API}/vouchers"

    def create(name, body, want, capture=None):
        return S(name, AP, "POST", v, json={"lines": voucher_lines(), **body}, capture=capture, want=want)

    steps = [
        create("c create mismatched date", {"accounting_date": "2026-09-15", "period": "2026-11"}, 400),
        create("c create non-canonical date", {"accounting_date": "2026-9-15"}, 400),
        create("c create annual period", {"period": "2026", "accounting_date": "2026-10-18"}, 400),
        create("c create quarter label", {"period": "2026-Q4", "accounting_date": "2026-10-18", "memo": "Quarter-labelled"}, 200, {"q": "voucher.journal_id"}),
        S("c update into november quarter", AP, "PUT", f"{v}/{{q}}", json={"accounting_date": "2026-11-05"}, want=200),
        S("c update outside quarter", AP, "PUT", f"{v}/{{q}}", json={"accounting_date": "2026-09-30"}, want=400),
    ]
    return _bl("bl04_date_period_cutoff", "The accounting date must fall inside the labelled period; explicit labels are never rewritten.", steps, "BL-04")


def bl07_ap_clerk_reporting_pack():
    steps = [
        S("split response with pack", AP, "POST", f"{API}/webhooks/personal-expense-split", json=SPLIT, want=200, expect={"reporting_pack.entity_code": ENTITY}),
        S("clerk cannot read the pack directly", AP, path=f"{API}/reporting/{ENTITY}/2026-10", want=403),
        S("aje response with pack", AP, "POST", f"{API}/reporting/aje", json=AJE, want=200, expect={"reporting_pack.entity_code": ENTITY}),
    ]
    return _bl("bl07_ap_clerk_reporting_pack", "An AP clerk whose GET of the reporting pack is refused receives the full pack inside the split and AJE mutation responses.", steps, "BL-07", Rules())


def bl08_detach_only_attachment_then_submit():
    j = f"{API}/vouchers/{{jid}}"
    steps = [
        create_draft("v create draft", "Only evidence detached"),
        attach("v attach", capture={"stored": "attachment.stored_name"}),
        S("v detach", AP, "DELETE", f"{j}/attachments/{{stored}}", want=200),
        S("v after detach", CPA, path=j, want=200),
        S("v submit", AP, "POST", f"{j}/submit", json={}, want=200),
        S("v approve", CPA, "POST", f"{j}/approve", json={}, want=200, expect={"voucher.status": "POSTED"}),
        S("v account ledger", CPA, path=f"{API}/ledger/accounts/6100?entity_code={ENTITY}", want=200),
    ]
    return _bl("bl08_detach_only_attachment_then_submit", "Detaching the only attachment leaves a tombstone that still satisfies the evidence check: submitted and posted without active evidence.", steps, "BL-08")


def bl09_bank_exception_duplicates_settlement():
    bill = {"vendor": "Delaware Secretary of State", "reference": "ACH-1102940", "dueDate": "2026-11-15", "expenseAccountCode": "6800", "amount": 4200}
    steps = [
        workspace("m workspace", FM),
        monolith("m bill", FM, "bill.create", bill, 101),
        capture_ws("m capture bill id", FM, "bill", "payables.0.id"),
        monolith("m approve", FM, "bill.approve", {"id": "{bill}"}, 102),
        monolith("m pay", FM, "bill.pay", {"id": "{bill}"}, 103),
        monolith("m exception", FM, "bank.exception", {"id": "BF-906"}, 104),
        S("m trial-balance", CPA, path=f"{API}/monolith/trial-balance", want=200),
    ]
    return _bl("bl09_bank_exception_duplicates_settlement", "Paying the 4,200 bill and then recording the matching bank exception posts the settlement twice.", steps, "BL-09")


def bl10_control_account_journal_bypasses_subledger():
    steps = [
        workspace("m workspace", FM),
        monolith("m invoice", FM, "invoice.create", {"customer": "Citadel Quantitative Systems", "dueDate": "2026-10-31", "revenueAccountCode": "4010", "amount": 100}, 111),
        capture_ws("m capture invoice id", FM, "inv", "receivables.0.id"),
        monolith("m manual receipt", FM, "journal.create", {"memo": "Manual receipt", "reference": "RECEIPT", "lines": [{"accountCode": "1010", "debit": 100}, {"accountCode": "1100", "credit": 100}]}, 112),
        capture_ws("m capture receipt id", FM, "je", "journalEntries.0.id"),
        monolith("m review", CPA, "journal.review", {"id": "{je}"}, 113),
        S("m invoice still collectible", FM, path=f"{API}/monolith/workspace", want=200, expect={"receivables.0.status": "Open", "receivables.0.paidAmount": 0}),
        monolith("m collect", FM, "invoice.collect", {"id": "{inv}"}, 114),
    ]
    return _bl("bl10_control_account_journal_bypasses_subledger", "A reviewed manual receipt credits the AR control account directly; the invoice stays collectible and collecting it counts the cash twice.", steps, "BL-10")


def bl11_depreciation_without_acquisition():
    steps = [
        workspace("m workspace", FM),
        monolith("m register", FM, "asset.register", {"name": "Laptop", "category": "Workstations", "usefulLifeMonths": 12, "costBasis": 1200, "salvageValue": 0}, 121),
        monolith("m depreciate", FM, "asset.depreciate", {}, 122, expect={"fixedAssets.0.accumulatedDepreciation": 100}),
        S("m trial-balance", CPA, path=f"{API}/monolith/trial-balance", want=200),
    ]
    return _bl("bl11_depreciation_without_acquisition", "An asset registered without any acquisition posting is depreciated.", steps, "BL-11")


def bl14_pack_next_period():
    steps = [
        S("pack 2026-11", CPA, path=f"{API}/reporting/{ENTITY}/2026-11", want=200, expect={"income_statement.line_items.0.amount": "150000.0000"}),
        S("pack 2026-09", CPA, path=f"{API}/reporting/{ENTITY}/2026-09", want=200),
    ]
    return _bl("bl14_pack_next_period", "The reference reports all-time P&L under any period: the 2026-11 pack carries October's revenue.", steps, "BL-14", Rules())


def bl17_account_ledger_after_reversal():
    led = f"{API}/ledger/accounts"
    steps = [
        *posted_doc_voucher("v", "Reversed original"),
        S("v reverse", AP, "POST", f"{API}/vouchers/{{jid}}/reverse", json={"reason": "erroneous"}, capture={"rid": "voucher.journal_id"}, want=200),
        submit("v submit reversal", jid="{rid}"),
        approve("v approve reversal", jid="{rid}"),
        S("v ledger 6100", CPA, path=f"{led}/6100?entity_code={ENTITY}", want=200),
        S("v ledger 1420", CPA, path=f"{led}/1420?entity_code={ENTITY}", want=200),
        S("v trial-balance", CPA, path=f"{API}/ledger/trial-balance?entity_code={ENTITY}", want=200),
        S("v proof", CPA, path=f"{API}/entities/{ENTITY}/trial-balance-proof", want=200),
    ]
    return _bl("bl17_account_ledger_after_reversal", "The REST account ledger (core.ledger projection) after a posted reversal pair keeps the original and the reversing amounts; the BL-17 defect is the separate MCP projection.", steps, "BL-17")


def bl20_pack_fabricated_input_credit():
    steps = [
        S("pack AU", CPA, path=f"{API}/reporting/{ENTITY}/2026-10", want=200, expect={"statutory_tax_schedule.filing_boxes.1B GST Credits on Purchases (Input GST)": "5400.0000"}),
        S("pack CN", CPA, path=f"{API}/reporting/CN-OPC-01/2026-10", want=200, expect={"statutory_tax_schedule.filing_boxes.金稅四期已勾稽進項稅額": "4950.0000"}),
    ]
    return _bl("bl20_pack_fabricated_input_credit", "Input-tax credits are fabricated from the prepayment balance: AU shows 5,400 and CN 4,950 with no supporting transaction.", steps, "BL-20", Rules(tax_credit_box=False))


def bl21_provision_inputs_editable():
    tax = {"id": "TAX-FED-1120", "updates": {"taxableBase": 1000, "creditsAndDeductions": 0}}
    provision = {"formCode": "Form 1120-W", "jurisdiction": "United States — Federal", "amount": 210}
    steps = [
        workspace("m workspace", FM),
        monolith("m tax update", FM, "tax.update", tax, 131),
        monolith("m provision", FM, "tax.provision", provision, 132),
        monolith("m tax update after provision", FM, "tax.update", {"id": "TAX-FED-1120", "updates": {"taxableBase": 2000}}, 133, expect={"taxSchedules.0.taxableBase": 2000}),
        S("m trial-balance", CPA, path=f"{API}/monolith/trial-balance", want=200),
    ]
    return _bl("bl21_provision_inputs_editable", "After the 210 provision is posted the inputs stay editable: the base becomes 2,000 while the journal stays 210.", steps, "BL-21")


def bl24_webhook_500_marked_dispatched():
    steps = [
        S("webhook stub answers 500", stub={"port": 8105, "status": 500}),
        *posted_voucher("v", "Posted while the auditor webhook fails"),
        S("stub deliveries", stub={"port": 8105, "action": "count"}, expect={"requests": 1}),
        S("event marked dispatched", CPA, path=f"{API}/ledger/journals", want=200, expect={"recent_outbox_events.0.status": "DISPATCHED"}),
    ]
    return _bl("bl24_webhook_500_marked_dispatched", "A subscriber answering HTTP 500 is recorded as DISPATCHED with no retry.", steps, "BL-24", Rules(outbox_status=False), exclusive=True)


def bl26_events_lost_after_restart():
    steps = [
        *posted_voucher("v", "Posted before a restart"),
        S("events before restart", CPA, path=f"{API}/ledger/journals", want=200, expect={"recent_outbox_events.0.event_type": "journal.posted"}),
        S("restart the server", restart=True),
        S("events after restart", CPA, path=f"{API}/ledger/journals", want=200, expect={"recent_outbox_events": []}),
        S("voucher survives restart", CPA, path=f"{API}/vouchers/{{jid}}", want=200, expect={"voucher.status": "POSTED"}),
        S("session survives restart", CPA, path=f"{API}/auth/me", want=200),
    ]
    return _bl("bl26_events_lost_after_restart", "Outbox events live in process memory: a restart drops the history of a posted journal.", steps, "BL-26")


def bl27_money_precision_lost():
    body = (
        '{"action":"journal.create","payload":{"memo":"Precision probe","reference":"BL27","lines":'
        '[{"accountCode":"6010","debit":999999999999.9997},{"accountCode":"1010","credit":999999999999.9997}]},'
        '"revision":0,"commandId":"10000000-0000-4000-8000-000000000127"}'
    )
    steps = [
        workspace("m workspace", FM),
        S("m journal create", FM, "POST", f"{API}/monolith/commands", raw_base64=base64.b64encode(body.encode()).decode(), content_type="application/json", want=200, expect={"journalEntries.0.lines.0.debit": 999999999999.9998}),
        S("m trial-balance", CPA, path=f"{API}/monolith/trial-balance", want=200),
    ]
    return _bl("bl27_money_precision_lost", "999999999999.9997 is accepted and silently stored as 999999999999.9998.", steps, "BL-27")


def bl28_ingress_replay_duplicates():
    wh = f"{API}/webhooks/personal-expense-split"
    key = {"Idempotency-Key": "7f000000-0000-4000-8000-000000000028"}
    steps = [
        S("w split", AP, "POST", wh, json=SPLIT, capture={"j1": "maker_result.journal_id"}, want=200),
        S("w same payload again", AP, "POST", wh, json=SPLIT, want=200),
        S("w same payload with idempotency key", AP, "POST", wh, json=SPLIT, headers=key, want=200),
        S("w different payload same key", AP, "POST", wh, json=dict(SPLIT, gross_amount_paid="1300.0000"), headers=key, want=200),
        S("a aje", AP, "POST", f"{API}/reporting/aje", json=AJE, capture={"a1": "aje_result.journal_id"}, want=200),
        S("a same aje again", AP, "POST", f"{API}/reporting/aje", json=AJE, want=200),
        S("pending journals", CPA, path=f"{API}/journals/pending?entity_code={ENTITY}", want=200, expect={"pending_count": 6}),
    ]
    return _bl("bl28_ingress_replay_duplicates", "The same webhook payload (with or without an Idempotency-Key) and the same AJE each create a new independently postable journal.", steps, "BL-28", FLOW_PACK)


def bl30_document_creates_counterparty():
    form = {"counterparty_name": "Acme Cloud Pty Ltd"}
    steps = [
        upload_doc("upload names a new vendor", form=form, expect={"document.counterparty_id": "AU-OPC-01:acme-cloud-pty-ltd"}),
        S("counterparties after upload", CPA, path=f"{API}/entities/{ENTITY}/counterparties", want=200),
    ]
    return _bl("bl30_document_creates_counterparty", "A document upload creates a vendor master record as a side effect of intake.", steps, "BL-30")


def bl32_duplicate_bill_accepted():
    bill = {"vendor": "CoreWeave GPU Cloud", "reference": "CW-H100-882", "dueDate": "2026-10-30", "expenseAccountCode": "5010", "amount": 36000}
    steps = [
        workspace("m workspace", FM),
        monolith("m bill", FM, "bill.create", bill, 141),
        monolith("m same bill again", FM, "bill.create", bill, 142),
    ]
    return _bl("bl32_duplicate_bill_accepted", "The same supplier invoice is recorded twice: one seeded bill plus two new ones with the same reference.", steps, "BL-32")


def bl33_bill_cannot_be_voided():
    bill = {"vendor": "Disputed Vendor Pty Ltd", "reference": "DISPUTED-1", "dueDate": "2026-11-15", "expenseAccountCode": "6250", "amount": 18500}
    steps = [
        workspace("m workspace", FM),
        monolith("m bill", FM, "bill.create", bill, 151),
        capture_ws("m capture bill id", FM, "bill", "payables.0.id"),
        monolith("m void refused", FM, "bill.void", {"id": "{bill}"}, 152, want=403),
        monolith("m reject refused", FM, "bill.reject", {"id": "{bill}"}, 153, want=403),
    ]
    return _bl("bl33_bill_cannot_be_voided", "A disputed bill that already posted expense and payables has no reject or void transition.", steps, "BL-33")


def bl34_document_date_ignored():
    steps = [
        workspace("m workspace", FM),
        monolith("m bill with document date", FM, "bill.create", {"vendor": "Late Vendor", "reference": "LATE-1", "dueDate": "2026-11-15", "expenseAccountCode": "6250", "amount": 500, "date": "2026-09-15", "billDate": "2026-09-15"}, 161, expect={"payables.0.billDate": "2026-10-20"}),
        monolith("m invoice with document date", FM, "invoice.create", {"customer": "Late Customer", "dueDate": "2026-11-15", "revenueAccountCode": "4010", "amount": 500, "date": "2026-09-15", "issueDate": "2026-09-15"}, 162, expect={"receivables.0.issueDate": "2026-10-20"}),
    ]
    return _bl("bl34_document_date_ignored", "A supplied prior-period document date is ignored: the bill and the invoice are recognized on today's date.", steps, "BL-34")


def bl35_aging_never_recalculated():
    steps = [
        workspace("m workspace", FM),
        monolith("m overdue invoice", FM, "invoice.create", {"customer": "Slow Payer Ltd", "dueDate": "2026-09-30", "revenueAccountCode": "4010", "amount": 500}, 171, expect={"receivables.0.agingBucket": "Current"}),
        capture_ws("m capture invoice id", FM, "inv", "receivables.0.id"),
        monolith("m collect", FM, "invoice.collect", {"id": "{inv}"}, 172),
    ]
    return _bl("bl35_aging_never_recalculated", "An invoice due 2026-09-30 is created as Current on 2026-10-20 and stays Current after collection.", steps, "BL-35")


def bl36_draft_voucher_number():
    steps = [
        S("v create draft", AP, "POST", f"{API}/vouchers", json={"memo": "Draft before review", "lines": voucher_lines()}, want=200, expect={"voucher.status": "DRAFT", "voucher.voucher_no": "記-2026-10-0001"}),
        S("v vouchers list", CPA, path=f"{API}/vouchers?entity_code={ENTITY}&status=DRAFT", want=200),
    ]
    return _bl("bl36_draft_voucher_number", "The voucher number 記-2026-10-0001 is allocated at draft creation, before review, and is consumed even if the draft is voided.", steps, "BL-36", Rules())


def all_cases() -> list:
    return [
        seed_fresh_start(), auth_login(), auth_throttle(), auth_admin(), auth_unauthenticated(), validation_errors(),
        access_matrix_read(), access_matrix_write(),
        vouchers_flow_draft_to_pending(), vouchers_flow_review_post(), vouchers_flow_reject_void(), vouchers_flow_reverse(), vouchers_flow_attachments(), vouchers_flow_refusals(),
        documents_flow(), documents_flow_refusals(),
        monolith_flow_journal_bank(), monolith_flow_ar_ap(), monolith_flow_tax_assets_close(), monolith_flow_settings(), monolith_flow_errors(),
        legacy_flow_aje(), legacy_flow_split(), legacy_flow_review_gates(), legacy_flow_desktop(),
        seed_reporting_packs(), legacy_invalid_period_500(),
        sse_basic(), sse_two_frames(),
        bl02_stale_edit_after_posting(), bl03_second_reversal_posted(), bl04_date_period_cutoff(), bl07_ap_clerk_reporting_pack(),
        bl08_detach_only_attachment_then_submit(), bl09_bank_exception_duplicates_settlement(), bl10_control_account_journal_bypasses_subledger(),
        bl11_depreciation_without_acquisition(), bl14_pack_next_period(), bl17_account_ledger_after_reversal(), bl20_pack_fabricated_input_credit(),
        bl21_provision_inputs_editable(), bl24_webhook_500_marked_dispatched(), bl26_events_lost_after_restart(), bl27_money_precision_lost(),
        bl28_ingress_replay_duplicates(), bl30_document_creates_counterparty(), bl32_duplicate_bill_accepted(), bl33_bill_cannot_be_voided(),
        bl34_document_date_ignored(), bl35_aging_never_recalculated(), bl36_draft_voucher_number(),
    ]


# ---------------------------------------------------------------------------
# Worker: one process per case segment (fresh interpreter state, fresh app)
# ---------------------------------------------------------------------------

# The app modules whose module-level `datetime`/`date`/`time` attributes are the
# reference's clock. app.main imports datetime inside the backup handler, so its
# filename stamp is normalized (R8) instead of frozen.
CLOCK_MODULES = (
    "app.core.auth", "app.api_auth", "app.core.db", "app.core.vouchers", "app.core.repository",
    "app.core.document_sources", "app.core.ledger", "app.mcp_server", "app.api_vouchers",
    "app.api_documents", "app.core.monolith", "app.orchestrator.event_bus",
)


class ScenarioError(Exception):
    """The reference no longer behaves the way the script asserts (scenario drift)."""


class FrozenDateTime(datetime):
    @classmethod
    def now(cls, tz=None):
        return FIXED.astimezone(tz) if tz else FIXED.replace(tzinfo=None)


class FrozenDate(date):
    @classmethod
    def today(cls):
        return FIXED.date()


class FrozenTime:
    """Stand-in for the `time` module inside app.core.auth / app.api_auth: time() frozen, the rest real."""

    @staticmethod
    def time():
        return int(FIXED.timestamp())

    def __getattr__(self, name):
        return getattr(time, name)


def freeze_clock():
    """Narrow, per-module clock patches (never the global time.time or time.monotonic)."""
    for modname in CLOCK_MODULES:
        module = importlib.import_module(modname)
        if getattr(module, "datetime", None) is datetime:
            module.datetime = FrozenDateTime
        if getattr(module, "date", None) is date:
            module.date = FrozenDate
        if getattr(module, "time", None) is time:
            module.time = FrozenTime()


class UvicornThread:
    """The reference app served by uvicorn on an ephemeral port in a daemon thread."""

    def __init__(self, app):
        import uvicorn

        sock = socket.socket()
        sock.bind(("127.0.0.1", 0))
        port = sock.getsockname()[1]
        sock.close()
        config = uvicorn.Config(app, host="127.0.0.1", port=port, log_level="critical", lifespan="on", access_log=False)
        self.server = uvicorn.Server(config)
        self.thread = threading.Thread(target=self.server.run, daemon=True)

    def start(self):
        self.thread.start()
        deadline = time.time() + 180
        while not self.server.started:
            if not self.thread.is_alive() or time.time() > deadline:
                raise RuntimeError("uvicorn did not start")
            time.sleep(0.05)

    @property
    def base_url(self) -> str:
        return f"http://127.0.0.1:{self.server.config.port}"

    def run_coroutine(self, coro, timeout=120):
        """Run reference-side async work on the server's own loop (shared async engine pool)."""
        loop = self.server.servers[0].get_loop()  # the asyncio loop uvicorn listens on
        return asyncio.run_coroutine_threadsafe(coro, loop).result(timeout)

    def stop(self):
        self.server.should_exit = True
        self.thread.join(120)


def provision(server, principals):
    """Provision through the reference's own CLI path, in fixture order.

    Humans: provision_principal(password) (a seeded human gains a secret, a new
    human is created). Agents: provision_principal() then issue_key(); the issued
    credential row is pointed at the derived fixture token.
    """
    from sqlalchemy import update

    from app.core.auth import ApiCredentialModel, digest, issue_key, provision_principal
    from app.core.db import db_manager

    async def run():
        for row in principals:
            key, position_id, display_name = row["principal_key"], row["position_id"], row["display_name"]
            if row["is_human"]:
                await provision_principal(key, display_name, position_id, password=fixture_password(key))
                continue
            await provision_principal(key, display_name, position_id)
            credential = await issue_key(key)
            token = fixture_token(key)
            async with db_manager.session_factory() as db:
                await db.execute(update(ApiCredentialModel).where(ApiCredentialModel.credential_id == credential["credentialId"]).values(token_hash=digest(token), token_prefix=token[:13]))
                await db.commit()

    server.run_coroutine(run())


def settle(server):
    """Wait until the reference's outbox consumer has handled every queued event."""
    from app.orchestrator.event_bus import orchestrator

    server.run_coroutine(orchestrator._outbox_queue.join(), timeout=60)


class _StubHandler(BaseHTTPRequestHandler):
    def do_POST(self):  # http.server dispatches on this exact name
        self.rfile.read(int(self.headers.get("Content-Length") or 0))
        with self.server.counter[1]:
            self.server.counter[0] += 1
        self.send_response(self.server.status)
        self.send_header("Content-Length", "0")
        self.end_headers()

    def log_message(self, *args):  # silence
        return


class _StubV6(ThreadingHTTPServer):
    address_family = socket.AF_INET6


class WebhookStub:
    """Answers on the reference's subscription port (localhost resolves to both loopbacks)."""

    def __init__(self, port, status):
        self.counter = [0, threading.Lock()]  # requests, lock — shared by both listeners
        self.status = status
        self.servers = []
        for cls, host in ((ThreadingHTTPServer, "127.0.0.1"), (_StubV6, "::1")):
            try:
                srv = cls((host, port), _StubHandler)
            except OSError:
                if host == "127.0.0.1":
                    raise RuntimeError(f"cannot bind the webhook stub on port {port}: is something else listening there?") from None
                continue  # no IPv6 loopback on this host
            srv.counter, srv.status = self.counter, status
            self.servers.append(srv)
        for srv in self.servers:
            threading.Thread(target=srv.serve_forever, daemon=True).start()

    @property
    def requests(self) -> int:
        return self.counter[0]

    def stop(self):
        for srv in self.servers:
            srv.shutdown()
            srv.server_close()


PLACEHOLDER = re.compile(r"\{([A-Za-z0-9_]+)\}")


def get_path(obj, path):
    """Dotted JSON path with numeric segments for arrays; raises KeyError when absent."""
    cur = obj
    for part in path.split("."):
        if isinstance(cur, list):
            cur = cur[int(part)]
        elif isinstance(cur, dict):
            cur = cur[part]
        else:
            raise KeyError(path)
    return cur


def decode_body(content: bytes, content_type: str):
    if content_type.split(";")[0].strip() == "application/json":
        return json.loads(content)
    if not content:
        return None
    try:
        return {"$text": content.decode("utf-8")}
    except UnicodeDecodeError:
        return {"$base64": base64.b64encode(content).decode()}


def parse_set_cookie(header: str):
    first, _, rest = header.partition(";")
    name, _, value = first.strip().partition("=")
    attrs = {}
    for part in rest.split(";"):
        key, sep, val = part.strip().partition("=")
        if sep:
            attrs[key.strip().lower()] = val.strip()
    return name, value.strip('"'), attrs


class Driver:
    """Runs one case segment over real HTTP with one cookie jar per actor (the Go Replay twin)."""

    def __init__(self, base_url, state, rules, data_dir, settle_fn):
        import httpx

        jar = http.cookiejar.CookieJar(policy=http.cookiejar.DefaultCookiePolicy(allowed_domains=[]))
        self.c = httpx.Client(base_url=base_url, timeout=120.0, cookies=jar)
        self.captures = dict(state.get("captures") or {})
        self.sessions = dict(state.get("sessions") or {})
        self.rules = rules
        self.data_dir = data_dir
        self.settle = settle_fn
        self.stubs = {}

    # -- placeholders -------------------------------------------------------
    def lookup(self, var, step):
        if var == "password" and step.get("actor", "anonymous") != "anonymous":
            return fixture_password(step["actor"])
        if var not in self.captures:
            raise ScenarioError(f"{step['name']}: unknown capture {{{var}}}")
        return self.captures[var]

    def subst(self, value, step):
        if isinstance(value, str):
            whole = PLACEHOLDER.fullmatch(value)
            if whole:
                return self.lookup(whole.group(1), step)
            return PLACEHOLDER.sub(lambda m: str(self.lookup(m.group(1), step)), value)
        if isinstance(value, list):
            return [self.subst(item, step) for item in value]
        if isinstance(value, dict):
            return {key: self.subst(item, step) for key, item in value.items()}
        return value

    # -- principals ---------------------------------------------------------
    def login(self, key):
        r = self.c.post(LOGIN, json={"username": key, "password": fixture_password(key)})
        if r.status_code != 200:
            raise ScenarioError(f"login as {key} failed: {r.status_code} {r.text[:200]}")
        self.absorb_cookies(key, r)
        self.sessions[key]["csrf"] = r.json()["csrfToken"]

    def authenticate(self, step, headers, method):
        actor = step.get("actor", "anonymous")
        if actor == "anonymous":
            return
        if not PRINCIPAL_CATALOG[actor][2]:
            headers.setdefault("Authorization", f"Bearer {fixture_token(actor)}")
            return
        if actor not in self.sessions and step.get("autologin", True):
            self.login(actor)
        session = self.sessions.get(actor)
        if not session:
            return
        headers.setdefault("Cookie", f"aas_session={session['token']}")
        if method not in ("GET", "HEAD", "OPTIONS") and step.get("csrf", True) and session.get("csrf"):
            headers.setdefault("X-CSRF-Token", session["csrf"])

    def absorb_cookies(self, actor, r):
        if actor == "anonymous":
            return
        for header in r.headers.get_list("set-cookie"):
            name, value, attrs = parse_set_cookie(header)
            if name != "aas_session":
                continue
            if value == "" or attrs.get("max-age") == "0":
                self.sessions.pop(actor, None)
            else:
                self.sessions[actor] = {"token": value, "csrf": self.sessions.get(actor, {}).get("csrf")}

    # -- expectations -------------------------------------------------------
    def header_subset(self, headers):
        out = {}
        for key in HEADER_SUBSET:
            if key == "set-cookie":
                values = headers.get_list(key)
                if values:
                    out[key] = normalize_set_cookie(values[0])
            elif key in headers:
                out[key] = headers[key]
        return out

    def entry(self, step, status, headers, content):
        body = decode_body(content, headers.get("content-type", "")) if content or status != 204 else None
        return {"name": step["name"], "status": status, "headers": self.header_subset(headers), "body": sorted_keys(normalize(body, self.rules, self.data_dir))}

    def check(self, step, body):
        if "expect" in step:
            for path, want in step["expect"].items():
                try:
                    got = get_path(body, path)
                except (KeyError, IndexError, TypeError, ValueError) as exc:
                    raise ScenarioError(f"{step['name']}: expected {path}={want!r}, path missing ({exc!r})") from None
                if got != want:
                    raise ScenarioError(f"{step['name']}: expected {path}={want!r}, got {got!r}")

    # -- steps --------------------------------------------------------------
    def run(self, step) -> list:
        """Execute one step; returns its expected entries (an sse step adds its triggers' entries first)."""
        if "stub" in step:
            return self.run_stub(step)
        if "sse" in step:
            return self.run_sse(step)
        return [self.run_http(step)]

    def run_stub(self, step) -> list:
        spec = dict(step["stub"])
        port = int(spec["port"])
        if spec.get("action") == "count":
            stub = self.stubs.get(port)
            count = stub.requests if stub else 0
            body = {"requests": count}
            self.check(step, body)
            return [{"name": step["name"], "body": body}]
        self.stubs[port] = WebhookStub(port, int(spec.get("status", 200)))
        return []

    def run_http(self, step) -> dict:
        method = step["method"].upper()
        headers = {key: str(val) for key, val in self.subst(step.get("headers") or {}, step).items()}
        self.authenticate(step, headers, method)
        path = self.subst(step["path"], step)
        kwargs = {"headers": headers}
        if "json" in step:
            kwargs["json"] = self.subst(step["json"], step)
        elif "raw_base64" in step:
            kwargs["content"] = base64.b64decode(step["raw_base64"])
            headers.setdefault("Content-Type", step.get("content_type", "application/json"))
        else:
            if "form" in step:
                kwargs["data"] = self.subst(step["form"], step)
            if "file" in step:
                part = step["file"]
                kwargs["files"] = {part["field"]: (part["filename"], base64.b64decode(part["content_base64"]), part.get("content_type") or "application/octet-stream")}
        r = self.c.request(method, path, **kwargs)
        self.settle()
        self.absorb_cookies(step.get("actor", "anonymous"), r)
        want = step.get("want")
        if want is not None and r.status_code != want:
            raise ScenarioError(f"{step['name']}: want status {want}, got {r.status_code}: {r.text[:300]}")
        entry = self.entry(step, r.status_code, r.headers, r.content)
        if "json" in r.headers.get("content-type", ""):
            body = json.loads(r.content)
            if step.get("actor", "anonymous") != "anonymous" and r.status_code == 200 and path == LOGIN:
                self.sessions[step["actor"]]["csrf"] = body["csrfToken"]
            for var, source in (step.get("capture") or {}).items():
                if source.startswith("$cookie."):
                    for header in r.headers.get_list("set-cookie"):
                        name, value, _attrs = parse_set_cookie(header)
                        if name == source[len("$cookie."):] and value:
                            self.captures[var] = value
                else:
                    try:
                        self.captures[var] = get_path(body, source)
                    except (KeyError, IndexError, TypeError, ValueError):
                        pass  # a refused command has no revision to capture
            self.check(step, body)
        return entry

    def run_sse(self, step) -> list:
        spec = step["sse"]
        method = step["method"].upper()
        headers = {}
        self.authenticate(step, headers, method)
        path = self.subst(step["path"], step)
        entries = []
        with self.c.stream(method, path, headers=headers) as r:
            status, response_headers = r.status_code, r.headers
            if status != 200:
                content = r.read()
                frames = None
            else:
                time.sleep(0.3)  # let the server register the subscriber before the triggers run
                for trigger in spec["trigger"]:
                    entries += self.run(trigger)
                frames = []
                lines = r.iter_lines()
                while len(frames) < spec["frames"]:
                    try:
                        line = next(lines)
                    except StopIteration:
                        raise ScenarioError(f"{step['name']}: stream closed after {len(frames)} frame(s)") from None
                    if line.startswith("data: "):
                        frames.append(json.loads(line[6:]))
                content = b""
        want = step.get("want")
        if want is not None and status != want:
            raise ScenarioError(f"{step['name']}: want status {want}, got {status}")
        stream = {"name": step["name"], "status": status, "headers": self.header_subset(response_headers)}
        if frames is None:
            stream["body"] = sorted_keys(normalize(decode_body(content, response_headers.get("content-type", "")), self.rules, self.data_dir))
        else:
            stream["frames"] = [sorted_keys(normalize(frame, self.rules, self.data_dir)) for frame in frames]
            self.check(step, frames[-1] if frames else {})
        return entries + [stream]


def public_steps(steps):
    out = []
    for step in steps:
        public = {key: val for key, val in step.items() if key not in HELPER_ONLY_KEYS}
        if "sse" in public:
            public["sse"] = {**public["sse"], "trigger": public_steps(public["sse"]["trigger"])}
        out.append(public)
    return out


def run_worker(args) -> int:
    case = next(c for c in all_cases() if c.name == args.worker)
    data_dir = Path(args.data_dir).resolve()
    os.environ["AGENTIC_ACCOUNTING_DATA_DIR"] = str(data_dir)
    os.environ.pop("DATABASE_URL", None)
    logging.disable(logging.INFO)
    sys.path.insert(0, str(BACKEND))
    server = driver = None
    try:
        from app.main import app

        freeze_clock()
        server = UvicornThread(app)
        server.start()
        if args.segment == 0:
            provision(server, case.principals)
        state = json.loads(Path(args.state_in).read_text()) if args.state_in else {}
        driver = Driver(server.base_url, state, case.rules, str(data_dir), lambda: settle(server))
        # Segment N resumes after the N-th restart step: everything before it ran
        # in an earlier process on the same data directory.
        expected, restart, passed = [], False, 0
        for step in case.steps:
            if step.get("restart"):
                if passed < args.segment:
                    passed += 1
                    continue
                restart = True
                break
            if passed < args.segment:
                continue
            expected += driver.run(step)
        payload = {"expected": expected, "restart": restart}
        Path(args.result).write_text(json.dumps(payload, ensure_ascii=False), encoding="utf-8")
        if restart:  # captures and session cookies survive the restart (never part of the fixture)
            Path(args.state_out).write_text(json.dumps({"captures": driver.captures, "sessions": driver.sessions}, ensure_ascii=False), encoding="utf-8")
        return 0
    except Exception:  # noqa: BLE001 — the driver reports the traceback
        traceback.print_exc()
        return 1
    finally:
        if driver:
            for stub in driver.stubs.values():
                stub.stop()
        if server:
            server.stop()


# ---------------------------------------------------------------------------
# Driver: run every case twice on fresh state, compare, write
# ---------------------------------------------------------------------------

def run_segment(case, segment, data_dir, state_in):
    result = data_dir / f"result-{segment}.json"
    state_out = data_dir / f"state-{segment}.json"
    cmd = [sys.executable, str(Path(__file__).resolve()), "--worker", case.name, "--segment", str(segment), "--data-dir", str(data_dir), "--result", str(result), "--state-out", str(state_out)]
    if state_in:
        cmd += ["--state-in", str(state_in)]
    proc = subprocess.run(cmd, cwd=str(BACKEND), capture_output=True, text=True, timeout=900, check=False)  # fixed argv, no shell
    if proc.returncode != 0:
        raise RuntimeError(f"worker failed ({case.name}, segment {segment}):\n{proc.stderr[-6000:]}")
    return json.loads(result.read_text(encoding="utf-8"))


def run_case(case) -> list:
    """One full run of a case on fresh state; returns the normalized expected entries."""
    data_dir = Path(tempfile.mkdtemp(prefix=f"aas-rest-{case.name}-"))
    expected, state_in, segment = [], None, 0
    try:
        while True:
            payload = run_segment(case, segment, data_dir, state_in)
            expected += payload["expected"]
            if not payload["restart"]:
                return expected
            state_in, segment = data_dir / f"state-{segment}.json", segment + 1
    finally:
        shutil.rmtree(data_dir, ignore_errors=True)


def describe_difference(name, runs):
    a, b = (json.dumps(sorted_keys(run), ensure_ascii=False, indent=1).splitlines() for run in runs[:2])
    diff = list(difflib.unified_diff(a, b, "run 1", "run 2", n=2, lineterm=""))
    return f"{name}: the two runs differ\n" + "\n".join(diff[:80])


def fixture_doc(case, expected) -> dict:
    doc = {"module": MODULE, "case": case.name, "description": case.description}
    if case.finding:
        doc["finding"] = case.finding
    doc.update({"fixed_now": FIXED_NOW, "principals": case.principals, "rules": case.rules.as_dict(), "steps": public_steps(case.steps), "expected": expected})
    return doc


def main(argv=None) -> int:
    parser = argparse.ArgumentParser(description="Generate golden REST fixtures from the frozen Python reference.")
    parser.add_argument("--worker", help=argparse.SUPPRESS)
    parser.add_argument("--segment", type=int, default=0, help=argparse.SUPPRESS)
    parser.add_argument("--data-dir", help=argparse.SUPPRESS)
    parser.add_argument("--result", help=argparse.SUPPRESS)
    parser.add_argument("--state-in", help=argparse.SUPPRESS)
    parser.add_argument("--state-out", help=argparse.SUPPRESS)
    parser.add_argument("--only", help="run only cases whose name contains this text (no stale-file cleanup)")
    parser.add_argument("--jobs", type=int, default=min(4, os.cpu_count() or 1), help="parallel worker processes")
    parser.add_argument("--runs", type=int, default=2, help="runs per case on fresh state (compared)")
    parser.add_argument("--out", default=str(OUT), help="output directory")
    parser.add_argument("--list", action="store_true", help="print the case names and exit")
    args = parser.parse_args(argv)
    if args.worker:
        return run_worker(args)

    cases = all_cases()
    names = [case.name for case in cases]
    if len(set(names)) != len(names):
        raise SystemExit(f"duplicate case names: {sorted({n for n in names if names.count(n) > 1})}")
    if args.list:
        print("\n".join(names))
        return 0
    if args.only:
        cases = [c for c in cases if args.only in c.name]
        if not cases:
            raise SystemExit(f"no case matches --only {args.only!r}")

    out = Path(args.out)
    out.mkdir(parents=True, exist_ok=True)
    started = time.time()
    failures, documents = [], {}

    def capture(case):
        try:
            runs = [run_case(case) for _ in range(args.runs)]
        except Exception as exc:  # noqa: BLE001 — reported per case below
            return case, None, f"{type(exc).__name__}: {exc}"
        first = json.dumps(sorted_keys(runs[0]), ensure_ascii=False)
        for other in runs[1:]:
            if json.dumps(sorted_keys(other), ensure_ascii=False) != first:
                return case, None, describe_difference(case.name, runs)
        return case, runs[0], None

    parallel = [case for case in cases if not case.exclusive]
    if parallel:
        with concurrent.futures.ThreadPoolExecutor(max_workers=max(1, args.jobs)) as pool:
            results = list(pool.map(capture, parallel))
    else:
        results = []
    results += [capture(case) for case in cases if case.exclusive]  # a fixed-port stub must run alone

    for case, expected, problem in results:
        if problem:
            failures.append((case.name, problem))
            continue
        documents[case.name] = fixture_doc(case, expected)
    for name, doc in sorted(documents.items()):
        (out / f"{name}.json").write_text(json.dumps(doc, ensure_ascii=False, indent=1) + "\n", encoding="utf-8")
    if not args.only:
        for stale in sorted(out.glob("*.json")):
            if stale.stem not in documents:
                stale.unlink()

    steps = sum(len(list(case.iter_steps())) for case in cases if case.name in documents)
    assertions = sum(len(documents[name]["expected"]) for name in documents)
    print(f"rest fixtures: {len(documents)} cases, {steps} steps, {assertions} expected responses; {len(failures)} failed; {time.time() - started:.0f}s")
    for name, problem in failures:
        print(f"\nFAILED {problem}", file=sys.stderr)
    return 1 if failures else 0


if __name__ == "__main__":
    sys.exit(main())
