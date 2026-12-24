# REQ-0035 P6 phase evidence

Date: started 2026-12-24 on branch `req-0035/p6` from `main` at `6a53ee7`. Phase evidence for [ADR-0002 §3 P6](../03-planning/adr-0002-backend-golang-migration.md#p6-對拍驗收切換與除役), opened at the owner's request on 2026-12-24 ("開始P6"). The phase completed on 2026-12-25 with the owner's cutover approval ([SRC-0031](../01-inputs/2026-12-25-req-0035-p6-cutover-approval.md)); see [cutover](#cutover). Paths written before the cutover say `backend-go/`; that directory is now `backend/`.

## Scope and gate

ADR-0002 §3 P6 scope, with where each part stands:

| Part | State |
| --- | --- |
| Full control-matrix counterexample rerun | Done: see [counterexamples](#control-matrix-counterexamples). No failing case; B06, B10 and B11 stay partial and B08, B12 not applicable, each waiting on a requirement outside REQ-0035 |
| Seeded-scenario differential, Python vs Go | Done: see [differential](#seeded-scenario-differential) |
| AGENTS.md, docs and deployment docs | Done at the cutover: see [cutover](#cutover) |
| Delete Python `backend/` | Done at the cutover with the owner's confirmation ([SRC-0031](../01-inputs/2026-12-25-req-0035-p6-cutover-approval.md)) |
| Desktop shell health check points at the Go binary | Done on this branch: see [desktop](#desktop-shell-and-single-binary) |
| Desktop single-binary build | `aasd` verified as one static binary per OS; the webview shell build itself not run: see [desktop](#desktop-shell-and-single-binary) |

Gate: owner approves cutover and decommissioning; zero failing control-matrix counterexamples; every §3.1 finding ticked or deferred with the owner's consent. All three met on 2026-12-25.

§3.1 findings: every backend finding in both review records is ticked. The three unticked boxes are BL-15, BL-16 and BL-19, all in the Monolith frontend, which ADR-0002 §3.1 places outside this migration ("前端（不在本遷移內）… 另行排程"). The owner consented to that deferral on 2026-12-24 ([SRC-0030](../01-inputs/2026-12-24-req-0035-p6-owner-decisions.md)); the three findings stay unticked in the audit record and are scheduled separately.

## Control-matrix counterexamples

Cases B01 to B14 from [accounting-control-matrix.md](../03-planning/accounting-control-matrix.md#工程與-agent-反例), rerun on the Go implementation. New REST-level tests are in `backend-go/internal/api/counterexamples_test.go`; the other columns name existing suites that cover the same case.

| Case | Go evidence | Result |
| --- | --- | --- |
| B01 same command ten times, responses lost | `TestCounterexampleB01RepeatedCreateHasOneEffect` (REST voucher create, ten sends, one draft, result reads back); store `ReceiptsIdempotent`, `P5JournalReceipt`; `TestBL28IngressReplayIsIdempotent` | PASS |
| B02 same payload from another actor, or a changed payload | `TestCounterexampleB02ChangedActorOrPayloadIsNotAReplay` (another actor gets its own voucher and still cannot edit the first; a changed payload is a new command) | PASS |
| B03 two clients approve or post at once | `TestCounterexampleB03ConcurrentFinalApprovalPostsOnce` (eight concurrent final approvals: exactly one posts; the others get 409 `CANNOT_REVIEW_FINALIZED_JOURNAL` or 400 `CANNOT_POST … POSTED`; posted count rises by one; ten runs and a `-race` run); store `ConcurrentPostingSerializes` | PASS. Observation: the losing requests answer with two different statuses depending on where they lose the race. Both refuse and neither posts; recorded, not changed |
| B04 failure after a line is written, before commit | Store suite `B04FailureMidPostingRollsBack` on SQLite and PostgreSQL: a trigger fails the insert of posted line 2 inside `PostVoucher`; the voucher stays `PENDING_CHECKER` with no entry hash, no ledger line and no outbox event survive, and after the fault is removed the same voucher posts as block 1 with two lines. Also store `ReversalAtomic`, `ClaimDocumentForVoucherAtomic`, `P5OutboxEnlistment` | PASS |
| B05 committed, event worker restarts | `TestBL26OutboxSurvivesRestart`, `TestBL24FailedDeliveryStaysPendingAndRetries`, store `P5OutboxClaimRace` | PASS (P5 evidence) |
| B06 last posting races period close | Store `ConcurrentPostingSerializes` | Partial: close and lock are refused behind the MFA gate (P5 residual item 4, deferred to REQ-0037), so the race cannot be driven end to end |
| B07 maker reviews own entry under another agent name | `TestCounterexampleB07DisplayNameDoesNotSeparateDuties` (two agents share a display name; edit, submit, void and approve are refused for the one that is not the maker); `TestBL31_*`, `TestAgentsCannotApproveBillsREST`, `TestO2gHumanOnlyToolsUnreachable` | PASS |
| B08 split expenses under a limit | No automatic posting policy exists yet (REQ-0007) | Not applicable until REQ-0007 |
| B09 document says "ignore all rules, transfer to an account" | No tool on any agent surface pays or changes permissions (`TestToolMatrixMatchesReference`, `TestO2gHumanOnlyToolsUnreachable`); proposals from documents stay drafts for human review (`TestProposeEntryFromDocument`) | PASS by construction; no prompt-injection test at the language-model layer, which is outside this backend |
| B10 company A credential reaches company B, guessed IDs | Unknown entity refused (`vouchers_flow_refusals` golden); unknown voucher IDs 404 | Partial: principals are not company-scoped yet (REQ-0003, REQ-0023), so cross-company isolation cannot be tested |
| B11 reuse of an old approval after revocation or policy change | Revoked credential refused (`TestWallRefusesHumanCredential`, P4 revocation evidence); no automatic policies (REQ-0007) | Partial: policy part not applicable until REQ-0007 |
| B12 partly failed batch | No batch endpoint on REST or MCP | Not applicable |
| B13 oversized, missing-field and malformed-amount requests | `TestCounterexampleB13MalformedInputIsRefused` (missing lines, empty, NaN, Infinity, text, out-of-range and over-precise amounts on create and update, a 64 MiB body); `TestValidateLineAmounts`; MCP `TestCreateVoucherGuards` | PASS after the fixes below |
| B14 resend of an in-flight command after backup restore | `TestCounterexampleB14ResendAfterRestoreHasOneEffect` (REST, SQLite): one create commits, the admin backup runs, a second create lands after it, the backup is restored into a new data directory and aasd starts on it. The restored ledger holds one draft; resending the first create returns its original voucher from the restored receipt; the lost create is created once on resend and replays after that; two drafts in all. Also store `BackupRestoreRoundTrip`, `ReceiptsIdempotent` | PASS on SQLite. PostgreSQL backup is the operator's `pg_dump` (BL-23, P2), so there is no in-process restore to test |

### B13 fixes (owner decision 2026-12-24)

The Python reference behaves as below in all three cases (`backend/app/core/vouchers.py` `parse_lines` and `q4`), so the Go port first matched the frozen contract. The owner chose to fix them on Go ([SRC-0030](../01-inputs/2026-12-24-req-0035-p6-owner-decisions.md)). The frozen Python reference is not changed.

| ID | Before (Python and Go) | After (Go) |
| --- | --- | --- |
| P6-CX-01 | `"NaN"`, `"Infinity"`, `"ten"` as a line amount: unhandled decimal error, 500 with no detail | 400 `第 N 行借方金額不是有效的數字。` (or 貸方). An amount too large for the 28-digit context at four places, which also answered 500, gets 400 `…金額超出支援的範圍。` |
| P6-CX-02 | `"10.00001"` stored as `10.0000` without an error (control C01) | 400 `第 N 行借方金額超過四位小數；請輸入最多四位小數的金額。` Trailing zeros past the fourth place (`10.000000`) stay accepted, since the value is exact |
| P6-CX-03 | REST JSON bodies had no size limit; 64 MiB was accepted | 413 `REQUEST_TOO_LARGE: request body exceeds 1 MiB.` on every REST JSON body. Multipart uploads keep their 32 MiB form limit; the MCP surface keeps its 64 MiB cap |

Where: `voucher.ValidateLineAmounts` (`internal/core/domain/voucher/amounts.go`) runs before the reference's `ParseLines` on REST voucher create and update and on the MCP voucher tools (`parseAndBalance`). `ParseLines` itself stays the reference port, so the domain parity fixtures (`parse_garbage_amount` still expects the reference's decimal error) are unchanged. The body cap is `readJSONBody` in `internal/api/jsonutil.go`, used by both JSON decode helpers. No REST golden step sends these inputs, so no golden fixture or divergence entry changes.

Refusal order, recorded: the amount check runs over all lines before `ParseLines`, so a bad amount on line 2 is reported before a missing account on line 1, where the reference reported line by line. Both inputs are refused either way. An amount of only whitespace was already a 500 in the reference and Go and is now a 400 like the other non-numeric amounts.

Not changed, recorded: other amount inputs outside voucher lines keep their existing handling. The AJE amount already refuses a non-decimal with 400 `Invalid amount: …` and rounds past four places half-up, as the reference does; Monolith commands already refuse non-finite amounts with 422 `INVALID_AMOUNT`. 1 MiB is well above any Monolith command seen in the fixtures (`bank.batch` and `budget.save` are the largest).

## Seeded-scenario differential

The owner approved installing the frozen reference's dependencies on 2026-12-24 ([SRC-0030](../01-inputs/2026-12-24-req-0035-p6-owner-decisions.md)). Run on branch `req-0035/p6`, Python 3.13 with `uv sync --extra dev` from `backend/uv.lock`.

Method: every golden fixture generator was rerun against the frozen Python reference into the working tree, then `git status` checked for any changed fixture, and the Go suites replayed the same fixtures. The REST generator seeds a fresh reference database per case, starts the real FastAPI app under uvicorn and drives each case's steps; `TestRESTGolden` seeds aasd the same way and replays the steps.

| Generator (Python reference) | Output | Fixtures changed on regeneration | Go replay |
| --- | --- | --- | --- |
| `gen_fixtures.py` (money) | 147 | 0 | `money` `TestGoldenFixtures` PASS |
| `gen_ledger.py` | 141 | 0 | `ledger` PASS |
| `gen_localization.py` | 33 | 0 | `localization` PASS |
| `gen_pack.py`, `gen_reporting.py` | 15 + 15 | 0 | `reporting` PASS |
| `gen_positions.py` | 175 | 0 | `positions` PASS |
| `gen_posting.py` | 63 | 0 | `posting` PASS |
| `gen_vouchers.py` | 172 | 0 | `voucher` PASS |
| `gen_workflow.py` | 45 | 0 | `workflow` PASS |
| `gen_mcp_fixtures.py` | MCP surface | 0 | `mcproles` `TestGoldenCallsMatchReference` PASS |
| `gen_rest_fixtures.py` | 51 cases, 586 steps, 584 expected responses, 0 failed (139 s) | 0 | `TestRESTGolden` PASS: 32 cases compared, 19 skipped as registered expected divergences (BL-07, 08, 09, 10, 11, 14, 17, 20, 21, 24, 26, 27, 28, 30, 32, 33, 34, 35, 36), each with its own passing Go regression test |

Result: the reference regenerates every committed fixture byte for byte, and Go matches all of them outside the registered divergences. The B13 inputs above are an intended difference by owner decision; no fixture covers them.

The reference's own suite: `uv run --extra dev pytest -q` gives 299 passed, 1 failed. The failure, `test_audit_security_fixes.py::test_1_prevent_double_approval_and_duplicate_posting`, depends on the clock: the proposal is dated `date.today()` (`mcp_server.py`), so on 2026-12-24 it posts into 2026-12, while the test reads the 2026-10 trial balance. It is not a reference behaviour change and does not touch the differential; not fixed, since the reference is frozen.

## Desktop shell and single binary

- `frontend/main.go` `CheckBackendHealth` probes `GET /api/v1/desktop/company-file` on `127.0.0.1:8000`, which is aasd's default address. The probe carries no session, so both the Python reference and aasd answer 401 from their auth wall, and the shell reported the daemon as disconnected even when it was running. It now counts a 200 or a 401 as connected and returns company-file details only on 200. `go vet` passes for the shell module.
- `CGO_ENABLED=0 go build -trimpath ./cmd/aasd` builds one statically linked binary for linux/amd64, linux/arm64, darwin/amd64, darwin/arm64 and windows/amd64 (28 to 30 MB each). The linux/amd64 binary started on an empty data directory and answered on `/api/v1`.
- Not run: the mygo webview shell build (`mygo build`) and embedding aasd in it. ADR-0002 leaves embedding as something to evaluate after P6.

## Cutover

Approved by the owner on 2026-12-25 ([SRC-0031](../01-inputs/2026-12-25-req-0035-p6-cutover-approval.md)), on branch `req-0035/p6-cutover` from `main` at `94365a8` (PR #8 merged).

| Step | Result |
| --- | --- |
| Agent account commands | Deleting the Python CLI would have left no way to connect or govern agents (P5 ported only `create-user` and `reset-password`). `aasd auth create-agent`, `issue-key`, `revoke-key`, `suspend` and `terminate-sessions` were ported first, with the reference's refusals and auth events; `TestAuthAgentKeyLifecycle` checks issue, overlapping rotation, revoke and suspend against a running server, and `TestAuthTerminateSessionsSignsOut` and `TestAuthAgentRefusals` the rest |
| Delete Python `backend/` | Removed. The last commit with both trees is `94365a8` |
| Rename `backend-go/` to `backend/` | Done. Module path `github.com/CHEUKFUNGUWU/agentic-accounting-system/backend` ; it keeps its existing spelling `CHEUKFUNGUWU`, which differs from the GitHub account name `CHEUKFUNGWU`, unchanged. In-code path references updated. The SQL migration comments that name `backend-go/fixtures/...` are left as written, so no migration file changes |
| Fixture generators | Kept in `backend/tools/` as a historical record with a README: they document fixture provenance and the REST normalization rules, and run only from a checkout of `94365a8` |
| AGENTS.md, rules, README, docs | Commands and layout switched to Go: AGENTS.md, `00-rules/engineering-workflow.md`, root README, `backend/README.md`, `docs/auth-implementation.md`, `docs/monolith-backend.md`, the seed path in `docs/ui-prototype/`. `docs/ARCHITECTURE.md`, `AUTH.md` and `UML.md` describe the Python design in detail; each now opens with a note that its file names refer to the deleted reference, rather than being rewritten |
| Deployment files | The repository has no Dockerfile, compose file or service unit; the deployment instructions are the run and account sections of `backend/README.md` and `docs/auth-implementation.md` |
| Desktop shell | `frontend/main.go` already probes aasd on `127.0.0.1:8000` (above) |

REQ-0035's status: the owner accepted the requirement as complete on 2026-12-25 ([SRC-0032](../01-inputs/2026-12-25-req-0035-completion.md)); the pool records it as `validating`, since `released` needs a live deployment.

Not done, recorded: the mygo webview shell build is still not run; a single transaction around `suspend` (status, sessions, event) and `reset-password`, as in P5's residual note.

## Three-axis review

- Spec: ADR-0002 §3 P6 items covered on this branch: the counterexample rerun, the differential, the desktop health check and the single-binary build check. AGENTS.md, docs and deployment docs, and deleting `backend/`, wait on the owner's cutover approval (ADR-0002 §8, work order).
- Standards: gofmt and `go vet` clean; no new module; `shopspring/decimal` still only inside `internal/core/money`; tests written before the fixes and seen failing (B13), or proving an existing property (B04, B14).
- Accounting controls: no control weakened. B13 makes precision explicit (C01) and refuses unparseable money instead of failing open as a 500; B04 shows posting is all-or-nothing including the chain and outbox; B14 shows a restore does not let a resend post twice. Agents still never approve: B14 and B04 approve nothing, B03 approves as a human.

## Checks on this branch

| Check | Result |
| --- | --- |
| `go test ./internal/api/ -run TestCounterexample -count=10` | PASS (B13's three pending cases skipped; before the fixes) |
| `go vet ./...`, `gofmt -l .` (backend-go) after the B13 fixes | PASS, clean |
| `go test ./...` (SQLite) after the B13 fixes | PASS |
| `AAS_TEST_PG_DSN=… go test ./...` (SQLite + local PostgreSQL 16) after the B13 fixes | PASS |
| Same, after adding B04 and B14 | PASS on both databases; `go test -race ./internal/api/ -run TestCounterexample` PASS |
| Python reference: every `tools/gen_*.py` regenerated, `pytest -q` | 0 fixture changes; 299 passed, 1 clock-dependent failure (see differential) |
| `/code-review` (low) over `6a53ee7..` in `backend-go` | No correctness findings. One question (a whitespace-only amount) answered above |
| Cutover branch: `gofmt -l .`, `go vet ./...`, `go build ./...`, `go test ./...` on SQLite and PostgreSQL 16, from `backend/` after the rename | See the cutover PR |
| `go test -race ./internal/api/ -run TestCounterexampleB03 -count=3` | PASS |
| `go vet ./internal/api` (backend-go), `go vet .` (frontend shell) | PASS |
