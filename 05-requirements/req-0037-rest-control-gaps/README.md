# REQ-0037: REST control gaps left by the Go migration

- Requirement: REQ-0037 ([pool entry](../../04-requirement-pool/requirement-pool.md)). Current status is kept only there; this work package does not change it.
- Work package: drafted 2026-12-28 at the owner's request ([SRC-0034](../../01-inputs/2026-12-28-bl15-bl16-bl19-req-0037-design-request.md)). The owner accepted the design's decisions E1–E6 on 2026-12-28 ([SRC-0034](../../01-inputs/2026-12-28-bl15-bl16-bl19-req-0037-design-request.md#decisions-2026-12-28)). REQ-0037's status is unchanged.
- Sources: [SRC-0029](../../01-inputs/2026-12-24-req-0035-p5-owner-decisions.md) (deferral of P5 residual item 4), [P5 phase evidence, residual item 4](../../07-reviews/2026-12-19-req-0035-p5-phase-evidence.md#owner-ratification--residual-items), [P6 phase evidence](../../07-reviews/2026-12-24-req-0035-p6-phase-evidence.md) (B06 partial), [SRC-0033](../../01-inputs/2026-12-27-req-0035-review-owner-decisions.md) (P2-4 period rules)
- Constraints: [ADR-0001](../../03-planning/adr-0001-agent-first-mcp-architecture.md), [ADR-0002](../../03-planning/adr-0002-backend-golang-migration.md), [accounting control matrix](../../03-planning/accounting-control-matrix.md)
- Design: [design.md](design.md)
- Evidence: [pull request 1, gaps 2 and 3 and E3](../../07-reviews/2026-12-28-req-0037-pr1-aje-period-and-early-refusal.md) ([SRC-0035](../../01-inputs/2026-12-28-req-0037-pr1-start.md))

## Problem

Four gaps were left open in P5 because closing them changes REST/SSE outputs that the golden fixtures froze:

1. **Unaudited REST writes.** Over REST, voucher update, submit, void, reverse and attachment upload and removal write no audit row and no outbox event. Agents use REST with `aas1.` keys, so an agent's REST draft and submission leave no trace in the auditor's activity view, and the controller-reviewer agent subscribed to `proposal.pending_checker` is never woken because nothing emits it.
2. **AJE fixed to October 2026.** `POST /api/v1/reporting/aje` always books into period 2026-10 on 2026-10-28 and returns the 2026-10 pack, whatever month the books are in.
3. **Late refusal on update and reverse.** Create refuses a locked entity or a closed period at once; update and reverse do not, so a preparer can save a draft that can never post and learns it only at approval.
4. **Unreachable close and sign-off.** Every REST path ending in `/close` or `/lock` is refused with `MFA_REQUIRED` before its handler runs, and the close handler has no store command behind it. No person can close a period or sign a reporting pack, and the B06 race (last posting against close) cannot be driven end to end.

## Solution

Each REST write becomes a domain command that commits its state change, its audit row and its outbox event in one transaction (C07), the same way on REST and MCP. The AJE entrance takes the period it books into. Create, update and reverse all check the posting gate's period rules and the entity lock before they save. A person can close a period and sign its pack through a path that proves who they are, and the sign-off locks that period, not the whole entity.

## User stories

1. As the internal auditor, I want every write an agent makes over REST to appear in the activity view with its outcome, so that no entrance is unaudited (C17).
2. As the controller-reviewer agent, I want to be woken when a voucher waits for a checker, so that review does not depend on someone polling.
3. As a person watching the event stream, I want submissions, voids and reversal drafts to show up as they happen, so that the stream tells the whole lifecycle.
4. As a preparer of month-end adjustments, I want to say which period an AJE belongs to, so that December's adjustment does not land in October.
5. As a preparer, I want an edit or a reversal into a locked or closed period refused when I save it, so that I do not leave drafts that can never post.
6. As a finance lead, I want to close a period once its checks pass, so that later postings into it are refused.
7. As the external CPA, I want to sign a period's reporting pack after it is closed, so that the signed figures cannot change underneath my signature.
8. As the owner, I want sign-off to lock only the signed period, so that the books keep running in the next month.
9. As an agent, I want none of these person-only acts open to me, so that the agents-never-approve boundary stays closed.

## Implementation decisions

Summarized here; the [design](design.md) has root causes, options and tests.

- REST voucher writes pass an audit row and, for lifecycle transitions, an outbox event through the existing `SaveJournalCommand.Audit` and `.Events` fields. No new store seam.
- Event types: `proposal.pending_checker` on submit (the subscription already exists), `proposal.voided` on void, `reversal.drafted` on reverse. Drafting and editing are audited, not published (decision E1).
- One draft check, the posting gate's own period rule, runs before create, update and reverse save.
- The AJE request gains `period` (required) and `accounting_date` (optional, defaults to the period's last day) (decision E4).
- Close and sign-off get store commands and operator commands (`aasd periods close`, `aasd reporting sign`) that check the person's password; the REST routes stay behind the MFA gate until REQ-0003 delivers MFA (decision E5).
- Sign-off records a locked period, not an entity-wide status (decision E6).

## Testing decisions

The seams are the existing ones: REST tests in `internal/api` against both databases, the shared store suite in `storetest` for the new commands, and the `cmd/aasd` tests for the operator commands. Golden fixtures that change are re-baselined in place when one value changes and registered in `fixtures/divergences.yaml` when a flow changes, with this requirement's owner decision recorded in `01-inputs/`, following the REQ-0035 review-fix convention.

## Accounting controls affected

C04 (writable periods), C07 (atomic state, audit and outbox), C08 (one rule across entrances; persons approve and sign), C16 (close), C17 (audit trail). Counterexamples rerun: B03, B04, B06, B07, B10.

## Exclusions

- MFA enrollment and step-up authentication (REQ-0003).
- Delivery signing and retry backoff on the outbox dispatcher (REQ-0035 review P2-16).
- The fixed 2026-10 pack in the personal-expense-split response (`legacy.go:602`): same defect family, noted here, outside REQ-0037's registered scope unless the owner adds it (decision E3).
- The Monolith workspace's own period lock, which is a separate book (see the [BL-15/16/19 plan](../../03-planning/2026-12-28-monolith-statements-bl15-bl16-bl19.md)).

## Open questions

The design lists six decisions (E1 to E6) with recommendations. Formal approval of this definition, and REQ-0037's status, are the owner's.
