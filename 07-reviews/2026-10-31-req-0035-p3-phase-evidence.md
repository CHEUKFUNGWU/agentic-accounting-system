# REQ-0035 P3 phase evidence: the full reporting pack and its lock

Date: 2026-10-31. Phase evidence for [ADR-0002 §3 P3](../03-planning/adr-0002-backend-golang-migration.md) — "reporting 三表產生、鎖定與簽章 pack;閘門:與 Python 輸出 golden 一致,簽章 pack 位元組相同" — continuing [P2](2026-10-31-req-0035-p2-phase-evidence.md) under the [work order](../05-requirements/req-0035-backend-go-migration/work-order.md). Executed on local branch `req-0035/p0-scaffold`; pushed as PR #5, branch `req-0035/p4` (carrying P2–P4); P3 commits 38e54b7 (pack port, lock decision, 13 fixtures), 7319ea9 (three-axis fixes), and the completion commit carrying this record. Not a release approval; formal status stays in the [requirement pool](../04-requirement-pool/requirement-pool.md).

## Gate (ADR-0002 §3 P3)

| Gate item | Requirement | Evidence | Result |
| --- | --- | --- | --- |
| 與 Python 輸出 golden 一致 | The COMPLETE pack replays byte-identically | `gen_pack.py` drives the frozen reference's `StandaloneWorkingPaperEngine.generate_reporting_pack` and records the whole dataclass — all 19 top-level fields, the 12 detail-schedule keys (9 schedules + the PL-10/20/40 aliases), the checklist, compliance checks, consistency proofs and KPI. 8 pack cases (AU/CN/HK/SG/US/EU × OPC/company/sole-proprietor × ready/locked × director-loan debit/credit × personal splits) replay byte-identically through `TestGoldenFixtures`; the spec axis additionally re-drove all 13 committed fixtures against the reference in isolation — 0 mismatches | PASS |
| 簽章 pack 位元組相同 | The lock decision and the sealed pack are byte-identical | 7 lock cases drive the reference's own `lock_and_sign_reporting_pack` with only its storage seams stubbed (pack provider, status write, event publish — captured, never executed): the unauthorized-signer refusal, all five proof-failure refusals in gate order (variance interpolation pinned with "-12.5000"/"3.0000"), and the success effects (`REVIEWED_AND_LOCKED` + the `period.reviewed_and_locked` event with `aggregate_id` "DEMO-2026-10" and `signed_by` "Griffin (CPA / External Reviewer)" — the reference's real `agent_name`). The sealed pack's own bytes are pinned by `pack_au_opc_locked.json` (checklist step 6 COMPLETED) | PASS |
| Suite-wide gate (standing) | `go build/vet/gofmt` clean; `go test ./...` green on SQLite and PostgreSQL | Full suite re-run green after every review round; `go test -count=1` fresh on both dialects at completion | PASS |

## Delivered

- `reporting/pack.go` — the full pack assembly in the reference's section order: trial-balance serialization (existing `CompileTrialBalance`), statements 1–2 (existing, fixture-proven), the pack's own trial-balance-delta cash flow (section 4 — a DIFFERENT derivation from the P1 transaction-level classified statement, per the reference's one cash flow), the statutory tax schedule (existing BL-20-corrected), the nine drill-down schedules with their fixed reviewer annotations and conditional lines, the six-step close checklist, the OPC/SME compliance checks, the consistency proofs, the KPI summary.
- `reporting/packlock.go` — the lock decision: HUMAN_CPA-only signer gate, five proofs in the reference's order, the stamp + event. Refusals are the frozen `{status: "ERROR", reason}` wire contract (results, not Go errors) — the strings the MCP layer will speak. Status writes and event publication are P4/P5 wiring (tracked below).
- `tools/gen_pack.py` — the generator: the pack engine driven directly; the lock driven through `mcp_server` with three monkeypatched seams and captured effects; deterministic, sorted keys, string money.

## Parity conditions (exclusions by construction, work order rule 3)

The same discipline as P1 — defect scenarios never become fixture cases; regressions pin the corrected behaviour; `divergences.yaml` stays `entries: []`:

- **BL-14** (SRC-0027, owner-confirmed): the pack's P&L bands and margins read the window's activity; the reference reads all-time adjusted endings. Fixtures seed zero P&L openings, where both coincide; where the reference keeps a cumulative figure (BS equity, consistency proof, KPI net profit) the assembly uses the cumulative chain (`AllTimeProfit`) as the reference names it. Pinned by `TestBL14_*`.
- **BL-20**: fixtures seed a zero prepayment, making the reference's fabricated input-credit boxes render "0.0000" — numerically equal to the corrected schedule, so the full pack is byte-identical by construction. The divergence appears on any non-zero prepayment in AU/CN/SG/EU — exactly the finding's reproduction scenario — and is owned on the pack surface by `TestPackZeroInputCreditsEvenWithPrepay` (real 900.0000 prepay → zero credits, jurisdiction stays AU) plus the P1 `TestBL20_*`; `TestPackJurisdictionRefusalPropagates` pins the fail-closed CA refusal through `GeneratePack`.
- **BL-12/18**: the pack's cash flow is the reference's own TB-delta derivation; the transaction-level classified statement remains the separate P1 surface. No ledger lines enter the pack fixtures.

## Reviews executed (work order rule 6)

| Axis | Verdict | Findings | Disposition |
| --- | --- | --- | --- |
| Spec | PASS | 6 P3 | All fixed or recorded: the split-sum leniency (a JSON-null personal_amount silently rendered 0.0000 where the reference raises) fixed — `PackSplit.PersonalAmount` is now `*string`, missing = "0", present-null/empty fails the pack; two scenario gaps closed (SG OPC, HK sole proprietor — 15 fixtures); the lock-effects deferral and fixture-stubbing scope recorded below. The spec axis independently re-drove all fixtures against the reference: 0 mismatches. |
| Standards | PASS | 7 P3 | Fixed: the dead `packConsistencyChecks` wrapper deleted (engineering-workflow §4); the CF line labels shared as constants by both derivations; the reviewer literals as constants; the split-sum as one helper; the boxOrder/FilingBoxes lockstep guarded by `TestFilingBoxOrderMatchesBoxes`; the zero-parse hoisted. Dismissed with reasons: `packCashFlowCore` middle-man (folded into `GeneratePack`); the boxOrder ordered-structure refactor (the sidecar is JSON-invisible, sole-writer documented, and the invariant test now pins it); triple `marginPcts` computation (cheap, pure, section independence). |
| Controls | PASS | 1 P2, 4 P3 | **P2 fixed**: the `PackLockSigner` contract is now on the exported type — the role MUST be resolved server-side from the AUTHENTICATED principal at the P4/P5 wall, never from a client-supplied field (the decision stays pure over (key, role) by design; the reference itself never authenticates — the port must not inherit that). P3s: the tax warnings' deliberate drop documented at the discard site (P5 reattaches them outside the parity surface); the jurisdiction-refusal propagation pinned (above); event-payload accountability (display-name-only, inherited) recorded as a P4/P5 audit requirement; nil-checks reads as the reference's empty proofs (first refusal). |
| /code-review Standards | — | 0 hard, 6 smells | The dead wrapper, the CF labels, the reviewer constants, the split helper, the boxOrder invariant and the test hoist — all fixed (above). `packCashFlowCore` folded. |
| /code-review Spec | — | 2 partials, 1 wrong | Lock effects deferred to P4/P5 (below); the divergence machinery never exercised end-to-end (inherited from P1 — the registry stays `entries: []` because exclusions are by construction); the split leniency fixed (above). No scope creep found. |

## Obligations carried to later phases

1. **P4**: the MCP tool layer composes `EvaluatePackLock` with the store — resolving the signer's role from the AUTHENTICATED principal (fail closed on unknown keys), writing `REVIEWED_AND_LOCKED` through the store, publishing the event through the orchestrator, and returning the regenerated pack (whose bytes the fixtures pin). The identity resolution the fixtures stub is the wall's acceptance criterion.
2. **P5**: reattach the tax schedule's warnings (input-tax pending, not filing ready) in the transport envelope, outside the parity surface; the audit record for the seal should carry the principal key/id (C17 traceability) even though the event payload stays reference-shaped.
3. **P5**: BL-28's journal-ingress duplicate controls (carried from P2).

## Owner-ratification items

1. **BL-14 inherited at pack level** — SRC-0027 window semantics apply to the pack's P&L bands and margins; fixtures seed zero P&L openings (the parity condition), pinned by `TestBL14_*`. No new decision; the inheritance is stated.
2. **BL-20 breadth at pack level** — the Go/reference pack diverges on ANY non-zero prepayment in AU/CN/SG/EU (the finding's reproduction scenario, legitimately broad); owned by the pack-surface regression + P1 regressions; interim until REQ-0014.
3. **The exclusion-by-construction reading of D3** — `divergences.yaml` stays `entries: []` because defect scenarios never become fixture cases (restated from P1 for the new surfaces).
4. **Lock fixture stubbing scope** — exactly three seams monkeypatched (pack provider, status write, event publish); the signer gate, proofs, stamp and event-argument construction ran as unmodified reference code.
5. **The `DirLoanCashImpact` fix** touched P1-frozen behaviour inside the P3 commit (raw `.Neg()` rendered "-0.0000" on zero movements; the reference's unary minus is 0−x = positive zero — verified against Python and now pinned by `pack_au_opc_ready.json`). A deliberate P1-surface correction.

## Deferred

- `marginPcts` is computed per section (income statement, schedules, KPI) — pure and cheap; consolidation belongs with any future pack refactor.
- The machine-checked exclusion manifest and generator scaffold consolidation — carried from P1/P2.

## Unverified items

- PostgreSQL 16+ (carried from P0/P2; local matrix runs 15.17).
- End-to-end pack→lock wiring (the MCP tool calling the pure decision against the real store) is untested until P4 — the lock fixtures' consistency checks are synthetic inputs by design (the reference cannot naturally produce unbalanced seeds).
- The reviewers ran the reporting suite and the full gate; the independent axes did not re-run every P1/P2 regression individually.
