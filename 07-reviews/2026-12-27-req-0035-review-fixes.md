# REQ-0035 code review fixes: P0 and P1

Date: 2026-12-27, branch `req-0035/review-fixes` from `main`. Fixes for the two P0 and thirteen P1 findings of the REQ-0035 code review of 2026-12-24 (P0–P3 findings, written in Traditional Chinese). The owner's decisions are in [SRC-0033](../01-inputs/2026-12-27-req-0035-review-owner-decisions.md). The P2 and P3 findings follow in a separate pull request.

Every fix has a test that fails on `main` and passes on this branch. The full suite passes on SQLite, on PostgreSQL 16 and under `go test -race ./internal/...`.

## Fixes

| Finding | Fix | Test |
| --- | --- | --- |
| P0-1 posting a Monolith draft dropped its control allocation | `appendEntry` keeps each line's `allocation`; `journal.review` revalidates and applies it | `TestReviewP01DraftSettlementKeepsAllocation`, `TestReviewP01ReviewRevalidatesAllocation` |
| P0-2 uploaded HTML evidence served as a page | Only PDF, PNG and JPEG display inline; everything else downloads as `application/octet-stream`. Every evidence download sends `nosniff`, `Content-Security-Policy: default-src 'none'` (with `sandbox` except for PDF) and `Cross-Origin-Resource-Policy: same-origin` | `TestReviewP02AgentEvidenceIsNotServedAsPage` |
| P1-1 agent Monolith commands posted directly | A non-human actor's command is dry-run; if it would post, it lands as a draft with source `Agent Proposal` that a person posts with `journal.review`. The person's post reruns the command as its maker and refuses `PROPOSAL_CHANGED` when the lines differ | `TestReviewP11AgentPostingBecomesProposal`, `TestReviewP11InvoiceProposal`, `TestReviewP11StaleProposalIsRefused` |
| P1-2 separation of duties not enforced in the Monolith | `bill.create` moves from FINANCE_MANAGER to AP_CLERK; `Execute` runs `ValidateDutySeparation` and answers 403. AP_CLERK reaches the Monolith through a payables-only workspace view | `TestReviewP12MonolithCommandSetsSeparateDuties`, `TestReviewP12PayablesAccountantRecordsBills`, `TestReviewP12ReceivablesAndPayablesFlow` |
| P1-3 bill void reversed the wrong entry | A bill stores its posting's id; void reverses only that entry, which must be posted, unreversed and credit 2010 with the bill amount | `TestReviewP13VoidReversesItsOwnEntry` |
| P1-4 bank exception settled any same-amount document | It settles only the document whose counterparty the movement names; otherwise `COUNTERPARTY_UNMATCHED` | domain `review_p14_test.go`, `TestReviewP14BankExceptionNeedsTheCounterparty` |
| P1-5 escalated voucher approved without the CPA | A non-CPA approval of an `AWAITING_CPA` voucher answers 403 `CPA_REVIEW_REQUIRED`; a missing confidence score counts as 0 | `TestReviewP15EscalatedVoucherNeedsTheCPA` |
| P1-6 voucher numbers repeated each month and after a reversal | `JV-<year>-<month>-NNNN` (SRC-0033); the sequence counts reversed vouchers; migration `0010` adds a unique index on `(entity_code, voucher_no)` | storetest `VoucherNumberSurvivesReversal`, vouchers fixtures |
| P1-7, P1-8 MCP audit could be hidden or lost | The audit row is built from the tool the SDK ran, not a second parse of the body; JSON batches are refused; a write's audit row commits in the write's transaction | `internal/mcproles/review_audit_test.go` |
| P1-9 any principal attached evidence to another's draft | `attach_evidence` refuses `NOT_YOUR_VOUCHER` after the scope check | `TestReviewP19AttachEvidenceNeedsThePreparer` |
| P1-10 chart of accounts changed by an agent, unguarded | Only a person changes the chart; the entity must exist; an account with posted lines keeps its type, normal balance and control flag (`ACCOUNT_IN_USE`); the change is audited with before and after | `TestReviewP110ChartChangesArePersonsAndGuarded` |
| P1-11 pack cash flow and breakdown were derived, not actual | Both read the cash lines' counterparts through `ClassifyCashFlows` | `internal/core/domain/reporting/review_p111_test.go` |
| P1-12 Monolith findings untested on REST | BL-11, BL-32 and BL-35 pinned on the Monolith REST surface | `TestReviewP112MonolithFindingsOnTheRESTSurface` |
| P1-13 no entity isolation | Agents are held to `AU-OPC-01` on MCP and REST: another entity in a path, query or body is refused (`ENTITY_OUT_OF_SCOPE`), unfiltered lists are narrowed, and records addressed by id must belong to it. People keep access to every entity | `TestReviewP113ToolsStayInTheDefaultEntity`, `TestReviewP113AgentsStayInTheirEntity` |

## Self-review

A review of the pull request on three axes (spec, standards, controls) found eight issues. Fixed:

- P1-4's counterparty match compared characters, so `ACE` matched `PALACE` and `INV-1` matched `INV-12`. It now compares whole words (`TestReviewP14CounterpartyMatchesWholeWords`).
- A resolve that found no exception still committed its audit row as OK. The row now commits only with a resolve that happened (storetest `ResolveMissAuditsNothing`, both adapters).
- The cash flow breakdown classified the entity's whole history while its movement counted the period; it now classifies the period's lines only. The review's failure scenario (a line whose date does not match its period) is already refused by the line filter, so no failing test could be written for it.
- A Monolith draft saved before the P0-1 fix has no allocation and cannot be posted; its refusal now says to draft the entry again. There is no live deployment, so no such drafts are expected.
- The REST submit gate counted a missing confidence score as 1; it now counts it as 0, as at review. Vouchers created through REST always carry a score, so this has no failing test.
- A stale comment on the pack's cash flow statement.

Not changed:

- The cash flow classification matches a compound entry's cash to its counterpart lines in line order (the BL-18 design). An entry that nets receipts and payments into one cash line cannot be attributed exactly; see the P1-11 note below.
- `bank.exception` has no override for a fee that equals an open document's amount by chance; the movement is settled by hand. Left fail-closed.

## Golden fixtures

Fixtures are frozen recordings of the deleted Python reference. A fix that changes one recorded value re-baselines that value in place; a fix that changes a whole flow registers an expected divergence in `backend/fixtures/divergences.yaml`.

Registered divergence: `REV-P1-2` for `rest/monolith_flow_ar_ap`, pinned by `TestReviewP12ReceivablesAndPayablesFlow`.

Re-baselined values:

- P0-2: content type of `rest/documents_flow` "download file" and `rest/vouchers_flow_attachments` "download receipt" (now `application/octet-stream`).
- P1-2: commands of `positions/monolith_ap_clerk`, `monolith_finance_manager` and `monolith_fm_human`; `rest/access_matrix_read` "ap workspace" and "ap monolith command"; `rest/monolith_flow_errors` "m agent command".
- P1-6: `vouchers/format_number_*` (six cases).
- P1-10: `rest/access_matrix_write` "fm bot chart upsert", "chart after upsert" and "trial-balance after upsert".
- P1-11: cash flow fields of `rest/seed_reporting_packs` (seven steps), `legacy_flow_aje`, `legacy_flow_split`, and the cash flow breakdown step of `seed_fresh_start`, `vouchers_flow_reverse` and `vouchers_flow_review_post`.
- P1-13: the agent's unknown-entity refusal in `rest/documents_flow_refusals`, `legacy_flow_aje`, `legacy_flow_split` and `vouchers_flow_refusals` (now 403 `ENTITY_OUT_OF_SCOPE`).

## Behaviour changes to note

- P1-11: the seed migration posts each period as one compound entry with one net cash line. Reading actual cash attributes that net cash to the entry's first counterpart line, so the seeded 12,000 capex shows as noncash in the seed packs.
- P1-13: people are not held to one entity, because the reviewing CPA reads the group (SRC-0033, inferred). Full principal entity scopes remain REQ-0003.

## Not done

- P1-10: a maker-checker step for chart changes. A person's change applies at once and is audited.
- P1-12: converging the Monolith onto the workflow services; only the tests are added.
- Depreciation in-service date check: needs an accounting policy.
- The Monolith frontend was not run in a browser. Its command buttons follow the principal's command list, so FINANCE_MANAGER no longer offers bill recording, but the payables-only view for AP_CLERK and the P0-2 download headers were checked by tests only.
