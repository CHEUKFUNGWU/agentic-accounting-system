# REQ-0035 P4 phase evidence: the MCP enforcement wall

Date: 2026-11-18. Phase evidence for [ADR-0002 §3 P4](../03-planning/adr-0002-backend-golang-migration.md) — "mcp_server 工具實作、mcp_roles 岗位分流（go-sdk 每崗位一 server）、aas1. Bearer 憑證解析與 argon2 驗證、每次 tools/call 審計紀錄、結構化錯誤；閘門：go-sdk 客戶端對兩個實現交叉呼叫回應一致；人類-only 工具對 agent 憑證全部拒絕（O2-g）" — continuing [P3](2026-10-31-req-0035-p3-phase-evidence.md). Executed on local branch `req-0035/p0-scaffold`; pushed as PR #5, branch `req-0035/p4` (carrying P2–P4). P4 commits: d153395 (the phase's single implementation commit, 88 files — migrations 0008, store seam additions, mcproles wall, mcpserver 18 tools, 47 fixtures — which already carries the three-axis review fixes: the reviewers audited the uncommitted work and the fixes landed before that commit was made) and 43cd1da (the completion commit: /code-review fixes, the checkboxes, this record). Not a release approval; formal status stays in the [requirement pool](../04-requirement-pool/requirement-pool.md).

## Gate (ADR-0002 §3 P4)

| Gate item | Requirement | Evidence | Result |
| --- | --- | --- | --- |
| go-sdk 客戶端交叉呼叫回應一致 | Real go-sdk clients against the mounted surfaces replay the reference's responses | `gen_mcp_fixtures.py` captures `list_tools()` + `call_tool()` from the reference's OWN `build_role_server`/FastMCP (worktree `backend/` byte-verified identical to the frozen checkout) over a deterministic seed — 47 fixtures (10 surface listings, 36 calls, seed); `server_test.go` dials each mounted surface through a real go-sdk streamable client and replays them canonically, with exactly two registered expected divergences (BL-07 scoping; BL-17 reversal inclusion — both finding fixes carrying the reference's defective fixture bytes). Write-path tools (7) are pinned by Go unit tests against reference refusal texts (uuid/clock make byte fixtures non-deterministic) | PASS |
| 人類-only 工具對 agent 憑證全部拒絕（O2-g） | No review/sign-off/lock tool is reachable by an agent credential | The exposure matrix (`wall.go`) mirrors `build_role_server` condition-for-condition (pinned per position against the `surfaces_*` captures); `review_voucher`/`lock_and_sign` registered NOWHERE; unregistered names fail at protocol level ("unknown tool"); every aas1. credential resolves to an agent (the reference's is_human refusal preserved check-for-check) and a credential resolving to a human principal gets NO session — the seed deliberately carries a live unrevoked HUMAN credential so the refusal is exercised against the real counterexample; wall deny shapes (401/403 + verbatim 403 text) pinned | PASS |
| Standing gate | build/vet/gofmt clean; full suite green both dialects | `go test -count=1 ./...` green on SQLite and PostgreSQL (14 packages each) after every review round | PASS |

## Delivered

- **0008 auth tables** (both dialects): the six auth.py models (principals, principal_secrets, api_credentials, auth_sessions, auth_events, auth_throttles) — auth.py shares db.py's Base, so a real Python deployment holds them in the SAME database; the committed parity fixture lacks them only because its generator never imported the auth module. `CREATE IF NOT EXISTS` + stamp serves both adoption paths. Recorded deviation: `Numeric(18,4)`/`Numeric(5,4)` thresholds → TEXT/VARCHAR(32) exact decimal strings (README reconciliation note 5 — the reference's SQLite NUMERIC affinity stores floats, a latent imprecision on an approval-policy boundary).
- **Store seam additions**: exceptions queue (Raise/List/Resolve), `ClaimDocumentForProposal` (BL-05 atomicity for the propose path), `TrialBalance` (the legacy surface the tools read), read-only credential/principal lookups — both adapters + storetest suite.
- **mcproles**: aas1. Bearer parse (prefix, ≤200), sha256 digest lookup, argon2id PHC verification of Python-argon2-cffi hashes (x/crypto; a reference-generated hash verifies in Go, wrong secret fails, malformed/truncated/algo-mismatch input fails with distinct format errors, constant-time compare); per-position mounts at `/mcp/<role>` (go-sdk v1.7.0, json_response + stateless, `*http.ServeMux` — chi deferred to P5's router); the exposure matrix; the RequirePosition guard; per-tools/call audit into mcp_audit_logs with the reference's field-for-field capture (params clipped 4000, `document_sha256s`, refusal-code regex, redaction, `_authenticated_credential_id`) on a cancellation-proof context from a defer.
- **mcpserver**: the 18 shared tool implementations over Store + pure domain, frozen input schemas served byte-equal to the reference's FastMCP metadata, structured errors carrying the reference's exact prefixes (25 sampled verbatim).
- **Dual-writer disclosure**: the phase's implementation was executed by a delegated implementation session under the orchestrator's brief; the three-axis reviewers (spec/standards/controls) and /code-review then audited it, and the orchestrator applied every fix. Fixes of record: the reversal evidence gate (a reversal draft could never be submitted — the reversal_of record now counts as active evidence), panic-proof audit rows, the empty-extraction refusal, the fail-loud opening balance, doc-contract corrections, trim-then-default subject, redact null, the double-pgq removal, the local-date reversal.

## Reviews executed (work order rule 6)

| Axis | Verdict | Disposition |
| --- | --- | --- |
| Spec | PASS | Gate honesty verified (reference-driven fixtures; canonical compare; worktree/reference byte-identity diffed); O2-g, audit fidelity, auth check-for-check, 0008 shapes all confirmed; 1 P2 (empty extracted_fields) + P3s fixed; deferral scope (human auth surfaces, propose-split tools, aasd wiring → P5) confirmed genuinely P5 |
| Standards | PASS | 1 P2 (swallowed money parse) + 10 P3s fixed or recorded; column lists runtime-verified on both dialects; fixture regeneration byte-identical twice |
| Controls | FAIL → fixed | 2 P1 fixed (reversal submission dead-end; panic-skipped audit row); 1 P2 (doc contract) fixed; BL-06/07/08/31 verified held, the two divergences verified control-strengthening |
| /code-review Standards | — | 0 violations; 5 smells (ISO-format and clip duplication, dead `flushed` field, thin aliases) recorded — consolidation deferred with the P5 wiring |
| /code-review Spec | — | BL-06/31 landing-point + gate-form + write-path-exclusion recording (below, owner items); reversal local date fixed (reference's local `date.today()`); orphan evidence files on refused proposals and the 500-vs-401 on a Touch failure recorded as P5 hardening; BL-07/08 checkboxes ticked with this record |

## Owner-ratification items

1. **Gate form**: the cross-call gate is golden-fixture replay (reference-captured expected outputs) driven through a real go-sdk client, not a live dual-server cross-call; write-path tools pinned by Go unit tests against reference texts. ADR-0002 D3 names fixture replay as the safety net — confirm this reading.
2. **BL-06/31 landing point**: ADR §3.1 assigns both to P4; the delivered P4 portion is the MCP side (no review decision reachable by any agent surface; single-policy queue), the authorization decision path completes at P5's human REST entrance. Ticked against that reading.
3. **The write-path golden exclusion**: the 7 write tools are excluded from byte fixtures (uuid/clock) and pinned by unit tests — the divergences.yaml header says the registry is the sole exclusion mechanism; either extend the header's wording or accept the generator-docstring exclusion as recorded.
4. **0008's TEXT thresholds** (README note 5) and the adoption note: an existing Python SQLite DB stores NUMERIC-affinity floats ("0.9") — carried but unused by the P4 wall.
5. **`SQLiteToISO` naive-timestamp parity correction** touched P2-era shared code (SQLAlchemy's SQLite round-trip drops the offset); both dialect suites green.

## Deferred (recorded)

- Required-argument self-validation in `DecodeArgs` (go-sdk does not pydantic-validate; fast paths refuse with reference texts today) — P5.
- MaxBytesReader on the MCP mount, orphan evidence files on refused proposals, Touch-failure 500-vs-401, audit `params_json` key order, ISO/clip helper consolidation, `flushed` dead field — P5 hardening/polish.
- `cmd/aasd` composition wiring of `mcproles.Mount` — P5.

## Unverified items

- PostgreSQL 16+ (carried); live go-sdk client against a LIVE Python server (the envelope diff of ADR §4) — the gate compares tool-content responses captured in-process.
- argon2i non-default PHC presets (only the default argon2id vector pinned).
- The PG matrix ran against local 15.17 only.
