# REQ-0035 P5 phase evidence: REST/SSE adapters, durable outbox dispatcher and finding closeout

Date: 2026-12-19. Phase evidence for [ADR-0002 §3 P5](../03-planning/adr-0002-backend-golang-migration.md) — "`api_auth`、`api_monolith`、`api_documents`、`api_vouchers`、`event_bus`、SSE 推送" and absorbing the P5 findings. Branch `req-0035/p5`; base `e8e571a` (P4 merge). Commits: `8062bc1` (P5 implementation and fixtures), `ee336aa` (three-axis / code-review fixes), followed by the documentation and `go.mod` direct-dependency commit. This is engineering evidence, not release approval; formal status remains in the [requirement pool](../04-requirement-pool/requirement-pool.md).

## Gate (ADR-0002 §3 P5)

| Gate item | Requirement | Evidence | Result |
| --- | --- | --- | --- |
| `/api/v1` 契約 golden 一致 | Frozen REST/SSE routes and response shapes match the Python reference fixtures | 50 method/path routes registered in `internal/api/routes.go`; 51 recorded REST cases under `fixtures/rest/` replayed by `internal/api/apitest`; `go test ./internal/api -run TestRESTGolden -count=1` PASS. 32 cases replay byte-canonically; 19 finding reproduction cases are excluded by the bounded registry (17 `module: rest` entries added in `fixtures/divergences.yaml`, plus BL-07 / BL-17 alternate-surface cases already registered under MCP and skipped through the finding-level registry check). SSE two cases (`sse_basic`, `sse_two_frames`) replay frames byte-canonically | PASS |
| 前端 build:web 後完成完整操作流程 | Browser frontend build and end-to-end flow against the Go backend | Backend flow is pinned by the REST golden suite (login, auth/me, reference data, split/AJE, voucher create/attach/submit/review/post/reverse/void, documents, reporting pack/lock gate, monolith workspace/trial balance, SSE) and by `TestPostgresAPIFlow`; CORS preflight + credentialed allow-origin are pinned by `TestCORSAllowsBrowserPreflight`; `aasd` built and served `/api/v1` auth/404 in a smoke run. `frontend/node_modules` is absent and the module proxy was unreachable, so `npm run build:web` and a real browser session were **not** run | UNVERIFIED (frontend build/browser) |
| P5 findings BL-24, BL-26 | Durable transactional outbox and failed-delivery retry state; no event loss on restart | Migration 0009 `outbox_events`/`outbox_deliveries` (both dialects); events enlisted inside `SaveJournal`/`PostVoucher` transactions; `internal/orchestrator` dispatcher requires HTTP 2xx, records failed attempts, leases due rows and retries with backoff; `TestBL24FailedDeliveryStaysPendingAndRetries` and `TestBL26OutboxSurvivesRestart` pass; POST/PUT/DELETE REST mutations dispatch committed events. BL-24/26 checkboxes ticked in the [business logic audit](2026-10-21-business-logic-audit.md) with the P5 table | PASS |
| Standing gate | `go build`, `go vet`, `gofmt`, full suite on SQLite and PostgreSQL | `gofmt -l .` prints nothing; `go vet ./...` and `go build ./...` PASS; `go test ./... -count=1` PASS on SQLite; `AAS_TEST_PG_DSN='postgres://localhost/aas_req0035_test?sslmode=disable' go test ./... -count=1` PASS on local PostgreSQL (all packages ok; api golden SQLite suite and PostgreSQL API smoke both pass) | PASS |

## Delivered

- **HTTP/REST surface** (`internal/api`): chi router and thin adapters for auth (`/auth/login`, `/auth/me`, `/auth/logout`, `/admin/overview`), system/audit/desktop/mcp reads, entities/chart/accounts/tax codes/counterparties/periods/trial-balance proof, ledger trial balance/account/cash-flow/journals, reporting pack, AJE and personal-split ingress, voucher CRUD + submit/approve/reject/void/reverse + attachments, documents list/upload/to-voucher/void/file, pending/review queues, monolith workspace/commands/trial-balance, and `/events/stream`. Route shapes mirror the reference's 50 method/path pairs; CORS matches the reference's credentialed allow-list and preflight.
- **Auth and view translation**: session cookies with CSRF validation, bearer `aas1.` credentials resolved through the store's credential wall (agents only; human credentials refused), access-matrix enforcement, admin overview, no-store headers, FastAPI-shaped validation errors and 422 query validation on required parameters.
- **P5 store commands** (migrations 0007–0009, both SQLite and PostgreSQL adapters + shared suite): auth sessions/throttle/admin, monolith workspace CAS, reference-data upserts, legacy logs, BL-28 command receipts and the two legacy proposal transactions, BL-26 transactional outbox enlistment, BL-24 per-subscriber deliveries/claims/record, and journal-receipt idempotency (`SaveJournalCommand.Receipt`).
- **Orchestrator** (`internal/orchestrator`): durable-then-dispatch webhook dispatcher with the reference's five subscriptions, lease/claim, 2xx-only success, failed-attempt state, retry backoff and unknown-subscription refusal. `cmd/aasd` is the composition root: SQLite/PostgreSQL selection, migrations, seed-before/after ordering, REST handler, MCP role mounts and the retry worker.
- **REST golden harness**: `internal/api/apitest` (fixture loading, ordered JSON, normalizer, HTTP/SSE/stub/restart replay) and `tools/gen_rest_fixtures.py`; 51 REST fixtures and `TestRESTGolden`. Expected-divergence registry adds 17 REST entries (BL-08/09/10/11/14/20/21/24/26/27/28/30/32/33/34/35/36); BL-07 and BL-17 REST cases are alternate-surface reproduction cases of findings already registered under MCP.
- **P1–P4 findings enforced at the REST entrances**: active-evidence submit (BL-08), matched bank-exception candidates (BL-09), control-account allocation rejection (BL-10), capitalization gate (BL-11), period-window P&L bands (BL-14), fail-closed tax boxes (BL-20), frozen provision inputs (BL-21), exact-decimal money (BL-27), principal/entity/payload ingress replay (BL-28), lookup-only counterparties (BL-30), duplicate-bill refusal with override, bill void/reject reversal link (BL-32/33), supplied document dates, query-time-derived aging (BL-34/35), draft-id vs posting-time voucher numbers (BL-36). Regression tests: `internal/api/findings_test.go`, `internal/api/pg_api_test.go`, `internal/orchestrator/orchestrator_test.go`, plus the P1/P2 domain/store tests named in the audit records.
- **Review-fix hardening**: agents cannot approve or resolve bills on the monolith REST path; non-solo creator self-approval is refused (solo self-approval is flagged); voucher creation is idempotent through an atomic principal/entity/payload receipt in `SaveJournal` (sequential replay and concurrent same-key race pinned in `storetest`); journal cache hydrates persisted journals before fresh seed writes and is mutex-protected/ordered; required query parameters validate; MCP request bodies are capped; credential-touch failures return 500 instead of 401; internal cache-skip state no longer travels as a response header; dead helpers and the empty stub file were removed.

## Reviews executed (work order rule 6)

| Axis | Result | Disposition |
| --- | --- | --- |
| Spec (independent sub-agent) | FAIL → fixed | Missing P5 evidence and BL-24/26 ticks fixed (this record, audit tables/boxes); CORS missing fixed with middleware + tests; journal-cache hydration/race fixed + tests; required query validation fixed + tests; P4 deferred items: MaxBytesReader and dead `flushed` fixed, Touch-failure corrected, required-argument schema validation left as residual; `internal/app` layout, `/healthz` scope creep and `X-AAS-Skip-No-Store` leakage fixed (health route removed, marker internal, `internal/app` recorded as owner-ratification deviation); PostgreSQL API golden replaced with a dedicated PostgreSQL API smoke test because timestamp rendering is dialect-specific (golden fixtures are SQLite-recorded) |
| Standards (independent sub-agent) | 3 hard violations, smells | Orchestrator construction moved out of `api.New` to the composition root/tests; dead `var _` helpers and `fail` middle-man removed; duplicate auth bearer chain, 70-method Store seam, 2,062-line monolith `applyCommand` and cross-package imports remain recorded debt requiring a dedicated refactor (not control-weakness fixes) |
| Controls (independent sub-agent) | P0/P1 fixed; P2/P3 recorded | P0 agent bill approval fixed with human gate + maker-checker + tests; P1 REST voucher create receipt fixed atomically for SQLite/PostgreSQL + concurrent race test; P2 SSE baseline raised to 1,000 and remaining REST audit/outbox event gaps / AJE fixed-period defaults recorded below; P3 lock-unreachable / reverse-update locked-entity residual recorded |
| `/code-review` Standards | Same smell set | Actions above; remaining debt recorded |
| `/code-review` Spec | Same spec gaps | Actions above; remaining residuals recorded |

## Owner-ratification / residual items

1. **`internal/app` package**: P5 wires services (`monolith`, `review`, `report`, `seed`, `auth`) in an `internal/app` package not present in the design.md module map. It centralizes real behavior but also leaves a large map-shaped monolith command dispatcher; a follow-up refactor should fold its rules onto `domain/workflow` and update the design map. It is recorded, not silently treated as approved design.
2. **Finding-level cross-surface exclusion**: `fixtures/divergences.yaml` allows one entry per finding. BL-07 and BL-17 REST cases are alternate reproductions of MCP-registered findings; `apitest.Replay` excludes them through the existing `findingDivergence` lookup rather than adding duplicate entries. The BL-07 REST pack-leak fix and both regression suites are in place; owner should confirm this reading of the bounded registry.
3. **REST voucher create idempotency**: `POST /api/v1/vouchers` now replays on the same principal/entity/payload hash, piggybacking on BL-28 receipts. This is a deliberate control-strengthening divergence from the reference's duplicate-draft behavior (no golden case replays identical create payloads for one principal).
4. **Remaining P2/P3 control gaps (not fixed in P5)**: REST voucher writes other than create do not emit new outbox/audit events because the frozen SSE/recent-events golden fixtures would change (submit emits no `proposal.pending_checker`); AJE default period/date stay `2026-10`/`2026-10-28` per the frozen ingress contract; reverse/update paths rely on the posting gate for closed periods rather than an early entity-lock read; the lock decision remains unreachable behind the MFA gate. These require owner decisions to change the frozen contracts.
5. **BL-34 REST compatibility**: supplied `billDate`/`issueDate`/`date` values are retained, while an omitted document date still falls back to today so the frozen legacy workspace flows stay golden-identical. Full late-document correction routing is implemented and pinned in `domain/workflow` tests, not wired into the legacy REST adapter.
6. **P4 deferred polish**: `DecodeArgs` required-argument schema self-validation was not implemented; the existing tool fast paths refuse missing inputs with reference texts, and write-path tools remain unit-pinned. P4's `cmd/aasd` MCP mount wiring is delivered.
7. **Unverified**: `frontend npm run build:web` and a real browser end-to-end run (no `node_modules`, module proxy unreachable); live browser CORS session; operator `pg_dump` restore flow; REQ-0011+ capabilities and statutory rule packs remain out of scope.

## Follow-up verification run (2026-12-19, Linux cloud environment)

Dependencies were downloaded from `backend-go/go.mod` and `frontend/package-lock.json` (`go mod download`, `npm ci`) on Linux (go1.27.5, Node 22), then the standing gate and the open frontend gate were re-run.

| Check | Command | Result |
| --- | --- | --- |
| Formatting, vet, build | `gofmt -l .`, `go vet ./...`, `go build ./...` | PASS |
| Go suite, SQLite | `go test ./... -count=1` | First run FAIL: `TestRESTGolden/legacy_flow_desktop`, three steps differ only in `app_platform` (`linux` served, `darwin` recorded). The handler reports the host OS, as the reference's `sys.platform` does, so the value is an environment property, not a contract. Fixed by normalizer rule R8 (`app_platform` → `<platform>`) in both `internal/api/apitest/normalize.go` and `tools/gen_rest_fixtures.py`, and the three recorded values in `fixtures/rest/legacy_flow_desktop.json` re-normalized. Re-run PASS |
| Go suite, PostgreSQL | `AAS_TEST_PG_DSN=… go test ./... -count=1` against a local PostgreSQL | PASS (all packages) |
| Frontend unit tests | `npm run test:monolith` | PASS (21/21) |
| Frontend build | `npm run build:web` | FAIL, 76 TypeScript errors, all caused by one missing directory: `frontend/src/lib/` (`utils`, `format`, `labels`, `terms`, imported by 70+ components) was never committed, because the root `.gitignore` Python rule `lib/` also matches `frontend/src/lib/`. The same failure exists on `main`; it is not a P5 regression. `.gitignore` now un-ignores `frontend/src/lib/`; the files themselves exist only in the owner's local checkout and must be added from there |
| Browser end-to-end flow | `aasd` + `vite` + browser | NOT RUN: blocked by the frontend build failure above |
| Static route parity | every `/api/v1` path in `frontend/src/api/client.ts` and `frontend/src/monolith/auth.ts` against `internal/api/routes.go`; `aasd` default `127.0.0.1:8000` against `client.ts` and the vite proxy | PASS |

The "前端 build:web 後完成完整操作流程" gate stays UNVERIFIED until `frontend/src/lib/` is committed and the build and browser flow are re-run.

## Follow-up run 2 (2026-12-19, after `frontend/src/lib/` was committed in `7495033`)

| Check | Command | Result |
| --- | --- | --- |
| Frontend unit tests | `npm ci`, `npm run test:monolith` | PASS (21/21) |
| Frontend build | `npm run build:web` (`tsc && vite build`) | PASS (only the existing >500 kB chunk-size warning for `connected`) |
| Built UI against the Go backend | `aasd` (SQLite, fresh data dir) + `vite preview --port 5173`, every request through the vite `/api` proxy with the browser's `Origin` | PASS: index and all entry assets 200; anonymous `/auth/me` 401; `/auth/login` as `cpa-griffin` 200 with session cookie and CSRF token; `/monolith/workspace` 200 (19 accounts, 5 journals); `/monolith/commands` `preferences.update` 403 without CSRF, 200 with CSRF (revision 0 → 1), and the reload shows the change; `/admin/overview` 403 `ADMIN_REQUIRED` for this non-admin principal; `/auth/logout` 200, then `/auth/me` 401 |
| Real browser session | headless browser | NOT RUN: no browser is installed in the cloud environment. The HTTP flow above follows the same calls `src/monolith/auth.ts` and `src/monolith/api.ts` make, but rendering and client-side behaviour are not covered |

Observation for the owner: a fresh `aasd` seeds human principals (`cpa-griffin`, `founder-director-01`) with no password, and `aasd` has no flag or command to set the first one, so nobody can sign in to a fresh install from the browser. The run above set a test password directly in its throwaway database. How the first password is issued is an owner decision and is not changed here.

The "前端 build:web 後完成完整操作流程" gate is now verified at the build and HTTP-flow level; a real browser session is still outstanding.

## Follow-up run 3 (2026-12-24): first password on a fresh install

Run 2's observation (a fresh `aasd` seeds `cpa-griffin` and `founder-director-01` with no password and offers no way to set one) was decided by the owner on 2026-12-24: add a way to set the first password. The real-browser session is recorded as unverified by the same owner decision.

Design: port the reference's `backend/app/auth_cli.py` password paths rather than invent a new one. The reference issues the first password with `auth_cli create-user` on an existing seeded human; the Go port had the store commands (`ProvisionPrincipal`, `ResetPrincipalSecret`, `TerminateSessions`, `AppendAuthEvent`) but no operator entry point.

- `aasd auth create-user <key> -position <POSITION> [-name …]` and `aasd auth reset-password <key> -reason …`, with the server's store flags. The command opens, migrates and (on a fresh install) seeds the same store as the server, so the seeded humans exist before enrollment.
- Rules from the reference: 12–256 character passwords asked twice; an existing identity keeps its position and kind, and a second password is refused ("use reset-password"); reset revokes every session and appends `PASSWORD_RESET` with the reason. Passwords are never command-line arguments; the terminal read turns echo off (termios through the existing `golang.org/x/sys` dependency, now direct; no new module).
- No network bootstrap endpoint was added: first enrollment stays a local-operator action, so no unauthenticated request can claim an account.
- Logic in `internal/app/authcli.go`; terminal glue in `cmd/aasd/auth.go`; store opening and seeding shared by the server and the command (`openStore`, `ensureSeeded`).

| Check | Result |
| --- | --- |
| `cmd/aasd` tests (`auth_test.go`) | PASS: login refused before enrollment; create-user then login 200 and workspace 200; refusals (missing/unknown position, mismatch, short, agent seed, position change, second password) leave no password; reset-password needs a reason, refuses agents and unenrolled humans, revokes the old session, old password 401, new 200, `PRINCIPAL_PROVISIONED` and `PASSWORD_RESET` events present; piped input; PostgreSQL create-user + login |
| Built binary | `aasd auth create-user` through a pseudo-terminal: prompts shown, password not echoed; then `aasd` serves and `/auth/login` returns 200 |
| Standing gate | `gofmt -l .` empty; `go vet ./...` PASS; `go test ./... -count=1` PASS on SQLite and on local PostgreSQL |

Residual: reset-password runs its three store writes (secret, sessions, audit event) as three calls, where the reference commits them in one transaction; a failure after the first write is reported with what already changed. The other `auth_cli.py` actions (`create-agent`, `issue-key`, `revoke-key`, `suspend`, `terminate-sessions`) are not ported here.

## Owner decisions (2026-12-24)

The owner ruled on the [owner-ratification / residual items](#owner-ratification--residual-items) on 2026-12-24 ([SRC-0029](../01-inputs/2026-12-24-req-0035-p5-owner-decisions.md)), accepting the assistant's recommendation as a whole.

| Item | Decision |
| --- | --- |
| 1. `internal/app` package | Accepted for now. Folding its rules onto `domain/workflow` and updating the design map stays follow-up refactor work |
| 2. Finding-level cross-surface exclusion | Accepted: BL-07 and BL-17 REST cases are excluded through the MCP-registered findings, with no duplicate registry entries |
| 3. REST voucher create idempotency | Accepted as a deliberate control-strengthening divergence from the reference |
| 4. Remaining P2/P3 control gaps | Deferred until after P6, as its own requirement: candidate [REQ-0037](../04-requirement-pool/requirement-pool.md). The frozen contracts are unchanged in P5 |
| 5. BL-34 REST compatibility | Accepted as recorded |
| 6. P4 deferred polish | Accepted as recorded |
| 7. Unverified | Kept as recorded. `build:web` now passes (follow-up run 2); the real browser session is unverified by owner decision; the live browser CORS session and the operator `pg_dump` restore flow were not run |

PR #6 (branch `req-0035/p5`) was merged into `main` on 2026-12-24 at the owner's word (merge commit `334a358`). These decisions do not change REQ-0035's status or approve P6.
