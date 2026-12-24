# REQ-0035 P6 phase evidence (in progress)

Date: started 2026-12-24 on branch `req-0035/p6` from `main` at `6a53ee7`. Phase evidence for [ADR-0002 §3 P6](../03-planning/adr-0002-backend-golang-migration.md#p6-對拍驗收切換與除役), opened at the owner's request on 2026-12-24 ("開始P6"). This record is written as the phase proceeds; it is not a completion claim.

## Scope and gate

ADR-0002 §3 P6 scope, with where each part stands:

| Part | State |
| --- | --- |
| Full control-matrix counterexample rerun | In progress: see [counterexamples](#control-matrix-counterexamples). Three failing cases wait on owner decisions |
| Seeded-scenario differential, Python vs Go | Not started: running the frozen Python reference needs its dependencies installed from `backend/pyproject.toml`, which waits on the owner's yes |
| AGENTS.md, docs and deployment docs | Not started: changes with the cutover, after the owner approves it (ADR-0002 §8) |
| Delete Python `backend/` | Not started: destructive, needs the owner's confirmation at the time (ADR-0002 status line, work order) |
| Desktop shell health check points at the Go binary | Done on this branch: see [desktop](#desktop-shell-and-single-binary) |
| Desktop single-binary build | `aasd` verified as one static binary per OS; the webview shell build itself not run: see [desktop](#desktop-shell-and-single-binary) |

Gate: owner approves cutover and decommissioning; zero failing control-matrix counterexamples; every §3.1 finding ticked or deferred with the owner's consent.

§3.1 findings: every backend finding in both review records is ticked. The three unticked boxes are BL-15, BL-16 and BL-19, all in the Monolith frontend, which ADR-0002 §3.1 places outside this migration ("前端（不在本遷移內）… 另行排程"). The gate still needs the owner's explicit consent to that deferral. To confirm.

## Control-matrix counterexamples

Cases B01 to B14 from [accounting-control-matrix.md](../03-planning/accounting-control-matrix.md#工程與-agent-反例), rerun on the Go implementation. New REST-level tests are in `backend-go/internal/api/counterexamples_test.go`; the other columns name existing suites that cover the same case.

| Case | Go evidence | Result |
| --- | --- | --- |
| B01 same command ten times, responses lost | `TestCounterexampleB01RepeatedCreateHasOneEffect` (REST voucher create, ten sends, one draft, result reads back); store `ReceiptsIdempotent`, `P5JournalReceipt`; `TestBL28IngressReplayIsIdempotent` | PASS |
| B02 same payload from another actor, or a changed payload | `TestCounterexampleB02ChangedActorOrPayloadIsNotAReplay` (another actor gets its own voucher and still cannot edit the first; a changed payload is a new command) | PASS |
| B03 two clients approve or post at once | `TestCounterexampleB03ConcurrentFinalApprovalPostsOnce` (eight concurrent final approvals: exactly one posts; the others get 409 `CANNOT_REVIEW_FINALIZED_JOURNAL` or 400 `CANNOT_POST … POSTED`; posted count rises by one; ten runs and a `-race` run); store `ConcurrentPostingSerializes` | PASS. Observation: the losing requests answer with two different statuses depending on where they lose the race. Both refuse and neither posts; recorded, not changed |
| B04 failure after a line is written, before commit | Store `ReversalAtomic`, `ClaimDocumentForVoucherAtomic`, `P5OutboxEnlistment` pin same-transaction commits | Partial: no injected-failure test yet. To add |
| B05 committed, event worker restarts | `TestBL26OutboxSurvivesRestart`, `TestBL24FailedDeliveryStaysPendingAndRetries`, store `P5OutboxClaimRace` | PASS (P5 evidence) |
| B06 last posting races period close | Store `ConcurrentPostingSerializes` | Partial: close and lock are refused behind the MFA gate (P5 residual item 4, deferred to REQ-0037), so the race cannot be driven end to end |
| B07 maker reviews own entry under another agent name | `TestCounterexampleB07DisplayNameDoesNotSeparateDuties` (two agents share a display name; edit, submit, void and approve are refused for the one that is not the maker); `TestBL31_*`, `TestAgentsCannotApproveBillsREST`, `TestO2gHumanOnlyToolsUnreachable` | PASS |
| B08 split expenses under a limit | No automatic posting policy exists yet (REQ-0007) | Not applicable until REQ-0007 |
| B09 document says "ignore all rules, transfer to an account" | No tool on any agent surface pays or changes permissions (`TestToolMatrixMatchesReference`, `TestO2gHumanOnlyToolsUnreachable`); proposals from documents stay drafts for human review (`TestProposeEntryFromDocument`) | PASS by construction; no prompt-injection test at the language-model layer, which is outside this backend |
| B10 company A credential reaches company B, guessed IDs | Unknown entity refused (`vouchers_flow_refusals` golden); unknown voucher IDs 404 | Partial: principals are not company-scoped yet (REQ-0003, REQ-0023), so cross-company isolation cannot be tested |
| B11 reuse of an old approval after revocation or policy change | Revoked credential refused (`TestWallRefusesHumanCredential`, P4 revocation evidence); no automatic policies (REQ-0007) | Partial: policy part not applicable until REQ-0007 |
| B12 partly failed batch | No batch endpoint on REST or MCP | Not applicable |
| B13 oversized, missing-field and malformed-amount requests | `TestCounterexampleB13MalformedInputIsRefused`: missing lines and empty amounts refused | FAIL, three cases, pending owner decisions below |
| B14 resend of an in-flight command after backup restore | Store `BackupRestoreRoundTrip`, `ReceiptsIdempotent` | Partial: no combined restore-then-resend test yet. To add |

### Failing counterexamples (owner decisions needed)

The Python reference behaves the same way in all three (observed in `backend/app/core/vouchers.py` `parse_lines` and `q4`), so the Go port matches the frozen contract. Fixing them changes that contract, which the work order reserves to the owner.

- **P6-CX-01: non-numeric amounts answer 500.** `"NaN"`, `"Infinity"` and `"ten"` as a line amount reach an unhandled decimal error and the server answers 500 with no detail. Nothing is written. Recommended: refuse with 400 and a line-numbered message, like the other line refusals.
- **P6-CX-02: amounts with more than four decimal places are rounded and accepted.** `"10.00001"` is stored as `10.0000` without an error (control C01: precision must be explicit). Recommended: refuse with 400 instead of rounding.
- **P6-CX-03: REST JSON bodies have no size limit.** A body over 64 MiB was accepted (the MCP surface caps at 64 MiB; multipart uploads have their own path). Recommended: cap REST JSON bodies, for example at 1 MiB, and answer 413.

The tests for these cases are written and skipped with these IDs until the owner decides.

## Desktop shell and single binary

- `frontend/main.go` `CheckBackendHealth` probes `GET /api/v1/desktop/company-file` on `127.0.0.1:8000`, which is aasd's default address. The probe carries no session, so both the Python reference and aasd answer 401 from their auth wall, and the shell reported the daemon as disconnected even when it was running. It now counts a 200 or a 401 as connected and returns company-file details only on 200. `go vet` passes for the shell module.
- `CGO_ENABLED=0 go build -trimpath ./cmd/aasd` builds one statically linked binary for linux/amd64, linux/arm64, darwin/amd64, darwin/arm64 and windows/amd64 (28 to 30 MB each). The linux/amd64 binary started on an empty data directory and answered on `/api/v1`.
- Not run: the mygo webview shell build (`mygo build`) and embedding aasd in it. ADR-0002 leaves embedding as something to evaluate after P6.

## Checks on this branch

| Check | Result |
| --- | --- |
| `go test ./internal/api/ -run TestCounterexample -count=10` | PASS (B13's three pending cases skipped) |
| `go test -race ./internal/api/ -run TestCounterexampleB03 -count=3` | PASS |
| `go vet ./internal/api` (backend-go), `go vet .` (frontend shell) | PASS |
