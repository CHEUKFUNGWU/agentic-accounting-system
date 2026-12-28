# REQ-0037 design

- Date: 2026-12-28. Decisions E1–E6 accepted by the owner on 2026-12-28 ([SRC-0034](../../01-inputs/2026-12-28-bl15-bl16-bl19-req-0037-design-request.md#decisions-2026-12-28)); nothing here is implemented yet.
- Work package: [README](README.md). Request: [SRC-0034](../../01-inputs/2026-12-28-bl15-bl16-bl19-req-0037-design-request.md).
- Code baseline: `main` at `af87974` (after PR #12 and PR #13). File and line references are to that commit, under `backend/`.
- Labels follow [source-of-truth](../../00-rules/source-of-truth.md#reference-rules): Observed (read in the code or a fixture), Inferred, To confirm.

## Gap 1: audit and outbox events for REST voucher writes

### Root cause

- Observed: `internal/api/vouchers.go` saves update (line 435), submit (565), void (778), reverse (826), attachment upload (992) and removal (1042) with `SaveJournalCommand{Entry, At}` only. No `Audit` row, no `Events`. Create (205) passes a receipt but no audit row or event either.
- Observed: approve and reject go through `app.ReviewService` (`internal/app/review.go:223,284`), which emits `proposal.rejected`, `proposal.awaiting_cpa` and, through `PostedEventBy`, `journal.posted`. REST writes have no audit row there either.
- Observed: the store already supports both in one transaction: `SaveJournalCommand.Audit` and `.Events` (`internal/core/store/store.go:434–445`, C07, review P1-8).
- Observed: `proposal.pending_checker` is subscribed by the controller-reviewer agent (`internal/orchestrator/orchestrator.go:33`) and documented as emitted on save (`docs/UML.md:210`), but no code emits it. MCP's `submit_voucher` (`internal/mcpserver/tools_write.go:481`) does not emit it either; MCP writes do get one `mcp_audit_logs` row per `tools/call`.
- Observed in the frozen fixture `rest/vouchers_flow_review_post`: the agent `ap-clerk-01` creates, attaches and submits over REST, and `GET /api/v1/audit/agent-activity` then returns `{"activity": [], "count": 0}`; the outbox shows only `proposal.awaiting_cpa` and `journal.posted`.

### Proposed fix

- Every REST voucher write builds one `AuditRecord` (`Tool` named `rest.voucher.create`, `rest.voucher.update`, `rest.voucher.submit`, `rest.voucher.void`, `rest.voucher.reverse`, `rest.voucher.attach`, `rest.voucher.detach`, `rest.voucher.approve`, `rest.voucher.reject`) and passes it in the same `SaveJournalCommand`. A refused write is audited as `REFUSED` with its error code through `AppendAudit`, as MCP does; nothing else is written.
- Lifecycle transitions also enlist an outbox event in the same command: submit → `proposal.pending_checker`, void → `proposal.voided`, reverse → `reversal.drafted`. Payloads carry ids, the voucher number and the actor's display name, never line amounts beyond the totals (the SSE stream is entity-scoped, `inAgentScope`).
- Reuse `mcp_audit_logs` with the `rest.` prefix instead of a new table or column: the activity view (`handleAgentActivity`) shows REST writes at once and no migration is needed. The table name stays as it is; renaming it is a separate refactor.
- If decision E2 includes MCP, `submit_voucher`, `void_voucher` and `reverse_voucher` enlist the same events, so the event follows the domain command and not the entrance (C08).

### Contract and fixture changes

- SSE: `rest/sse_basic` gains a `proposal.pending_checker` frame before `journal.posted`; `rest/sse_two_frames` gains two. These are flow changes: register them in `fixtures/divergences.yaml` under this requirement.
- `GET /api/v1/ledger/journals` (`recent_outbox_events`): `vouchers_flow_review_post`, `vouchers_flow_reverse`, `bl24_webhook_500_marked_dispatched`, `bl26_events_lost_after_restart` show the new events. In `bl24` and `bl26` the dispatcher also delivers `proposal.pending_checker` to the controller-reviewer subscription, so delivery counts change.
- `GET /api/v1/audit/agent-activity`: `vouchers_flow_review_post` returns the REST rows instead of zero.
- Inferred: MCP fixtures change only where a recorded call reads the outbox afterwards; the run settles it.

### Tests

- `TestREQ0037RESTWritesAreAudited`: each REST write by an agent and by a person leaves one row with tool, outcome, entity and journal id; a refused write leaves one `REFUSED` row and no state change.
- `TestREQ0037SubmitWakesTheChecker`: submit enlists `proposal.pending_checker`; the dispatcher delivers it to the controller-reviewer subscription.
- `TestREQ0037EventAndWriteCommitTogether`: with the store's failure hook (the B04 hook from P6), a failed save leaves neither the event nor the audit row (C07, B04).
- Store suite: none needed, the fields exist; the B04 case is rerun on both databases.

## Gap 2: AJE default period and date

### Root cause

- Observed: `handleReportingAJE` (`internal/api/legacy.go:90`) sets `periodCode := "2026-10"` (line 127), dates the entry on the 28th (line 134, the reference's day-28 convention) and returns the 2026-10 pack (line 271). The request has no period field.
- Observed: since P2-4 (SRC-0033) a soft-closed period takes only adjustments a person made, and posting needs a stored period. An October-only AJE entrance cannot serve any later month-end.

### Options

| Option | Behaviour | For | Against |
| --- | --- | --- | --- |
| **A. `period` required (recommended)** | `period` (YYYY-MM) required; `accounting_date` optional, default the period's last day; a missing period is 422 naming the field | No silent default, as C04 asks; the month-end entry lands on month-end | Every caller must send the period; six fixtures change their request |
| B. `period` optional | A missing period means the current month by the server clock | Existing callers keep working; fewer fixture inputs change | A December adjustment entered on 3 January books into January without a word |
| C. `period` optional, smarter default | A missing period means the earliest soft-closed period | Fits the close workflow | Still a guess, and undefined when none or several are soft-closed |

### Contract and fixture changes (option A)

- Request: `period` required, `accounting_date` optional; the date must fall in the period (`ValidatePostingDate`) and pass gap 3's draft check (`AssertPostable`, with `byPerson` set from the maker's principal row, so a soft-closed period takes a person's AJE and refuses an agent's).
- Response: `aje_result` unchanged; `reporting_pack` is the AJE's period.
- Fixtures re-recorded with `"period": "2026-10"` in the request: `legacy_flow_aje`, `bl07_ap_clerk_reporting_pack`, `bl28_ingress_replay_duplicates`, `legacy_flow_review_gates`, `access_matrix_write`, `validation_errors`. The default date moves from 2026-10-28 to 2026-10-31 wherever a recording shows it.

### Tests

- `TestREQ0037AJEBooksIntoTheNamedPeriod`: an AJE for 2026-11 lands in 2026-11 on 2026-11-30 and returns the November pack.
- `TestREQ0037AJEWithoutPeriodIsRefused`: 422 naming `period`.
- `TestREQ0037AJEIntoALockedPeriodIsRefused`: the existing `PERIOD_LOCKED` refusal, now reachable for any month.

## Gap 3: early closed-period refusal on update and reverse

### Root cause

- Observed: create (`vouchers.go:233–252`) reads the entity's reporting status and runs `ledger.AssertWritable` before it saves. That is the lock rule only; the posting gate's `ledger.AssertPostable` (`domain/ledger/periods.go`, P2-4) also refuses a month nobody opened and an agent's entry in a soft-closed month.
- Observed: update (`vouchers.go:435`) runs only `ValidatePostingDate`; it never reads periods or the entity lock, so a draft can be moved into a locked month. Reverse (826) runs `AssertWritable` for today's period but does not read the entity lock.
- Observed: posting is still safe, because the posting gate reads `reporting_status` under the entity lock (P2-14, `store/sqlite/journals.go:457`, `store/pgx/journals.go:452`). The gap is a late refusal, not a bypass.

### Proposed fix

One helper, `assertDraftPostable(entity, period, date, byPerson)`, used by create, update and reverse: the entity lock read (after gap 4, the period's sign-off) and `ledger.AssertPostable`, the posting gate's own rule (stored period, lock overlap, soft close takes only a person's adjustment; P2-4). Create moves from `AssertWritable` to it, so a draft in a month nobody opened is refused at once instead of at posting. Update calls it when the date or lines change; reverse calls it before it builds the reversal lines. Refusals reuse the existing texts (`PERIOD_LOCKED`, `PERIOD_NOT_OPENED`, `PERIOD_SOFT_CLOSED`), so no new error code.

### Contract and fixture changes

- Inferred: none. The seed opens 2026-09 to 2026-12, every fixture writes inside that range, and none edits or reverses into a locked period; the run confirms.

### Tests

- `TestREQ0037UpdateIntoALockedPeriodIsRefused`, `TestREQ0037ReverseOnALockedEntityIsRefused` and `TestREQ0037DraftInAnUnopenedMonthIsRefused` at the REST seam, on both databases.

## Gap 4: close and sign-off behind the MFA gate

### Root cause

- Observed: the auth guard refuses every POST whose path ends in `/lock` or `/close` with `MFA_REQUIRED` (`internal/api/auth.go:201–203`) before the handler runs.
- Observed: `handleClosePeriod` (`internal/api/ledger.go:380`) answers 500 by design: the store has no close command. The pure rules exist (`domain/ledger/carryforward.go`, `ClosePeriod`: unposted vouchers and an unbalanced trial balance refuse; success sets the period `LOCKED`).
- Observed: `handleReportingLock` (`ledger.go:415`) sets the **entity's** `reporting_status` to `REVIEWED_AND_LOCKED` (`ledger.go:451`). Create, submit, AJE, the expense split and posting all refuse on that entity status (`vouchers.go:236,622`, `legacy.go:139,380`, `app/review.go:210`, both stores' `journals.go`). Inferred: signing October's pack would therefore stop every later month of that company.
- Observed: in the same handler, the unauthorized branch reads `p.Row` when `p` is nil (`ledger.go:419–427`). The guard keeps `p` set today, so this is latent.

### Options for who may close and sign, and how they prove it (decision E5)

| Option | How | For | Against |
| --- | --- | --- | --- |
| **A. Operator commands with the person's password (recommended)** | `aasd periods close <entity> <period> -as <principal>` and `aasd reporting sign <entity> <period> -as <principal>`, on the host, prompting for that person's password (argon2 check against `principal_secrets`); REST stays behind the MFA gate | Follows the `aasd periods open` and `aasd auth` pattern the owner accepted; needs host access and the password; no REST contract change | Not usable from the browser; no second factor beyond host access |
| B. Real MFA now | TOTP enrollment and step-up on REST, then open the two routes | The intended end state | It is REQ-0003's scope and much larger; REQ-0037 would wait on it |
| C. Password re-entry on REST | The routes take a fresh password in the request; the MFA gate is removed | Works in the browser | Removes a documented gate for a weaker check; a stolen session plus a phished password signs |

### Options for what sign-off locks (decision E6)

| Option | Behaviour | For | Against |
| --- | --- | --- | --- |
| **A. The period (recommended)** | Close sets the fiscal period `LOCKED`; sign-off requires a closed period and records the signature for that period (new `reporting_signoffs` row: entity, period, signer, time, pack hash, event id); entity-wide checks become period checks through `AssertPostable` | Next month keeps working; the signature binds one period's figures | A migration step for any entity already `REVIEWED_AND_LOCKED`; pack fixtures that show `reporting_status` may change |
| B. The entity (status quo) | As today | No change | The first sign-off freezes the company's books |

### Proposed fix (E5 A, E6 A)

- Store: `ClosePeriod` (period to `LOCKED` with closer and time, under the entity lock that posting takes, so the B06 race serializes) and `SignReportingPack` (sign-off row and `period.reviewed_and_locked` event in one transaction), both on SQLite and PostgreSQL; migration `0013` adds `reporting_signoffs`.
- Domain: `ClosePeriod` unchanged; `EvaluatePackLock` keeps its gates and gains "the period is closed".
- Operator commands in `cmd/aasd`, refusing agent principals and suspended persons, each writing an `auth_events` row and an audit row. A wrong password counts toward that account's login throttle, as at `POST /api/v1/auth/login`.
- The posting gate reads the period's status and sign-off inside its own transaction under the entity lock, as it reads `reporting_status` today (P2-14), so a posting cannot slip past a close or a sign-off that commits first.
- Entity-wide reads of `REVIEWED_AND_LOCKED` move to the period check. An entity already locked entity-wide converts to a sign-off for the period named in its last `period.reviewed_and_locked` event; if none is found it stays locked and the command reports it (To confirm against real ledger files before the migration is written).
- The nil-principal read in `handleReportingLock` is fixed in passing.

### Contract and fixture changes

- REST: none under E5 A; `access_matrix_write` and `validation_errors` keep `MFA_REQUIRED`.
- To confirm: reporting fixtures that print `reporting_status` for a period, once sign-off is per period.

### Tests

- Store suite: `ClosePeriodLocksTheMonth`, `ClosePeriodRefusesUnpostedVouchers`, `SignOffNeedsAClosedPeriod`, `SignOffLocksOnlyThatPeriod`, and B06 end to end: `LastPostingRacesClose` (exactly one of the two wins; the signed snapshot includes the posting or the posting is refused).
- `cmd/aasd`: wrong password, agent principal, suspended person and unknown period all refuse and write nothing but the refusal's audit row.
- REST: `TestREQ0037NextMonthPostsAfterOctoberIsSigned`.

## Order of work

1. Gap 3 (no contract change) and gap 2 (one request field), one PR.
2. Gap 1, one PR, with the fixture re-baseline and the divergence entries.
3. The [BL-15/16/19 plan](../../03-planning/2026-12-28-monolith-statements-bl15-bl16-bl19.md), its own PR; it touches none of the files above and can run in parallel.
4. Gap 4, last and largest, after E5 and E6 are decided.

Each PR runs `gofmt -l`, `go vet`, `go test ./...` on SQLite and PostgreSQL, the three-axis review, and records evidence in `07-reviews/`.

## Decisions for the owner

| ID | Question | Recommendation |
| --- | --- | --- |
| E1 | Which REST writes publish an event | Submit, void and reverse publish; every write, refusals included, is audited |
| E2 | Does MCP get the same events | Yes: the event follows the command, not the entrance |
| E3 | Fix the expense split's fixed 2026-10 pack too | Yes, in the gap 2 PR; it is the same defect one route over |
| E4 | AJE period | Required `period`; the date defaults to the period's last day |
| E5 | Who closes and signs, and how | Operator commands with the person's password now; REST opens when REQ-0003 brings MFA |
| E6 | What sign-off locks | The signed period only |

Also the owner's: approving this definition and REQ-0037's status ([status gates](../../00-rules/status-and-gates.md)), and the decision record that allows the frozen fixtures above to change.
