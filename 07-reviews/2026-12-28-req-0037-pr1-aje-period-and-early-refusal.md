# REQ-0037 pull request 1: AJE period and early period refusal

Date: 2026-12-28, branch `req-0037/pr1-aje-period-early-refusal` from `main` at `1ab4756` (after PR #14). The first of the four pull requests in the [REQ-0037 design](../05-requirements/req-0037-rest-control-gaps/design.md#order-of-work): gap 3, gap 2 and decision E3. Request: [SRC-0035](../01-inputs/2026-12-28-req-0037-pr1-start.md); decisions E3 and E4: [SRC-0034](../01-inputs/2026-12-28-bl15-bl16-bl19-req-0037-design-request.md#decisions-2026-12-28). REQ-0037's status is unchanged.

## Changes

| Gap | Change | Test |
| --- | --- | --- |
| Gap 3 | `assertDraftPostable` runs the posting gate's period rule (`ledger.AssertPostable`) and the entity's sign-off check before a draft is saved. Create uses it instead of `AssertWritable`; update uses it when the date or the lines change; reverse uses it for the reversal's date. A draft in a month nobody opened answers `PERIOD_NOT_OPENED`, a locked period `PERIOD_LOCKED`, a soft-closed month `PERIOD_SOFT_CLOSED` unless the draft is an adjustment a person prepared | `TestREQ0037DraftInAnUnopenedMonthIsRefused`, `TestREQ0037UpdateIntoALockedPeriodIsRefused`, `TestREQ0037ReverseOnALockedEntityIsRefused`, `TestREQ0037QuarterLabelledDraftIsRefused` |
| Gap 2, E4 | `POST /api/v1/reporting/aje` requires `period` (422 naming the field when absent) and takes an optional `accounting_date`, defaulting to the period's last day. The AJE runs the same draft check, with a person's AJE allowed into a soft-closed month and an agent's refused. The idempotency payload includes the period and the date | `TestREQ0037AJEBooksIntoTheNamedPeriod`, `TestREQ0037AJEWithoutPeriodIsRefused`, `TestREQ0037AJEIntoALockedPeriodIsRefused`, `TestREQ0037SoftClosedMonthTakesAPersonsAdjustment` |
| Gap 2, E3 | The AJE answers with its own period's pack, and the expense split with its journal's period's pack, instead of always 2026-10. Both build the pack only for a position that is shown it, so a failed pack read no longer fails an AJE that was already saved | `TestREQ0037AJEReturnsItsPeriodsPack`, `TestREQ0037SplitReturnsItsPeriodsPack` |
| Caller | The Monolith dashboard sends its selected period with the AJE (`postAdjustingScheduleEntry`) | `npm run build:web` |

Each new test failed on `main` for the reason it names and passes on this branch. The refusals reuse the existing error texts; the sign-off refusal on create now reads "不可再寫入憑證" instead of "不可再新增憑證", since update and reverse share it (no recording shows that text).

The two pack tests call the handler with a principal whose position reads every account: no maker position does, so the pack is never in the AJE or split response of a real maker today.

## Golden fixtures

- Request change (E4): every AJE step gains `"period": "2026-10"` in `legacy_flow_aje`, `legacy_flow_review_gates`, `access_matrix_write`, `bl07_ap_clerk_reporting_pack` and `bl28_ingress_replay_duplicates`. The last two are registered divergences and stay skipped.
- Re-baselined in place, one value each: the AJE's `accounting_date` 2026-10-28 → 2026-10-31 in `legacy_flow_aje` (4 steps) and `legacy_flow_review_gates` (4 steps); `validation_errors` "aje missing fields" lists the missing `period` first.
- Registered: `REQ-0037-G3` for `rest/bl04_date_period_cutoff`. Its quarter-labelled draft (`2026-Q4`) is now refused at create, so the two edits after it have no draft. Observed: since REQ-0035 review P2-4 the posting gate takes only a period with a stored row, and periods are stored per month, so that draft could never post. The design expected gap 3 to change no fixture; this case shows otherwise. `internal/fixture` accepts `REQ-NNNN-Gn` IDs for requirement gaps.

## Checks

Run in this session on the branch:

- `gofmt -l .` prints nothing; `go vet ./...` passes.
- `go test ./...` on SQLite: pass.
- `AAS_TEST_PG_DSN=postgres:///aas_req0037_test?host=/var/run/postgresql go test ./...` on local PostgreSQL 16: pass, including the `postgres` half of every `TestREQ0037*` test.
- `go test -race ./...` with the PostgreSQL DSN: pass.
- `npm run build:web` and `npm run test:monolith` (21 pass).

Not run: a browser session of the Monolith dashboard's AJE form.

## Review

Spec: gap 3 covers create, update and reverse; gap 2 and E3 as decided. Gap 1 (audit and events) and gap 4 (close and sign-off) are not in this pull request.

Controls: the posting gate is unchanged and still rechecks the period, the entity lock and who prepared the entry inside its transaction; the new check only refuses earlier. No path accepts what posting would refuse. A person's AJE into a soft-closed month posts, an agent's is refused (P2-4).

## Not changed

- MCP `create_voucher` and `reverse_voucher`, the expense split and the document-to-voucher path still check only `AssertWritable` before saving; posting refuses what they let through. The design scoped gap 3 to the REST voucher routes.
- A memo-only edit of a draft in a locked or soft-closed period is still saved; the posting gate does not read the memo.
- Observed while writing the reversal test: a voucher created with `POST /api/v1/vouchers` and posted cannot be reversed over REST (`REVERSAL_INVALID: missing or inconsistent persisted line metadata.`); vouchers made from documents can. Not investigated or fixed here.
- Quarter labels can no longer hold a draft; whether a quarter should be postable is a posting-gate question outside REQ-0037.
