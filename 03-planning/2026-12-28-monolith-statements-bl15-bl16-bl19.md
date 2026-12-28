# Plan: Monolith statements from the backend (BL-15, BL-16, BL-19)

- Date: 2026-12-28. Decisions D1–D4 accepted by the owner on 2026-12-28 ([SRC-0034](../01-inputs/2026-12-28-bl15-bl16-bl19-req-0037-design-request.md#decisions-2026-12-28)). Not implemented yet.
- Request: [SRC-0034](../01-inputs/2026-12-28-bl15-bl16-bl19-req-0037-design-request.md)
- Findings: [business logic audit](../07-reviews/2026-10-21-business-logic-audit.md) BL-15, BL-16, BL-19 (SRC-0016). Deferred out of REQ-0035 with consent ([SRC-0030](../01-inputs/2026-12-24-req-0035-p6-owner-decisions.md)); [ADR-0002](adr-0002-backend-golang-migration.md) §3.1 names the durable direction: the frontend consumes backend reporting.
- Playbook: Bug fix for each finding ([engineering workflow](../00-rules/engineering-workflow.md#bug-fix)). The fix adds one read route, so the change counts as Medium: spec and design here, no tickets.
- Controls: C15 (reports), with C01 (exact decimal) on the new route ([control matrix](accounting-control-matrix.md)).
- Code baseline: `main` at `af87974`. Line numbers below refer to that commit.

## 1. Root causes

### BL-15: cash reconciliation passes because two errors cancel

Observed, `frontend/src/monolith/utils/accountingLogic.ts`, `computeFinancialStatements` (line 1002):

- Net income (line 1023) is built from each P&L account's `endingBalance`. The workspace seeds P&L accounts with year-to-date opening balances (`backend/internal/app/seeddata/monolith_seed.json`), so net income is year-to-date (466,200 before any entry), while the cash flow statement is meant to cover the period.
- Beginning cash is the literal `1853500` (line 1106). Actual opening cash is 1010 + 1020 = 1,469,700 + 850,000 = 2,319,700.
- 2,319,700 − 1,853,500 = 466,200, so `isCashReconciled` (line 1136) is true exactly because the second error cancels the first.

Reproduced on `af87974` with Node 22 against the file as committed: with no entries, operating cash 466,200, beginning 1,853,500, ending 2,319,700, reconciled `true`. The existing test `computeFinancialStatements satisfies … Cash Flow reconciliation` (`accountingLogic.test.ts:120`) pins the wrong figures (operating 487,200).

### BL-16: investing and financing are not derived from cash

Observed, same function:

- Investing is the constant `0` (line 1092), with a placeholder 1020 row.
- Financing is the change in 3010 (line 1094), whatever the counter-account. Reproduced: a noncash transfer of 100 from 3200 to 3010 reports financing inflow 100 and leaves the statement unreconciled.
- No line looks at the cash legs of an entry, which is what the backend fixed for the regional ledger in BL-12 and BL-18 (`backend/internal/core/domain/reporting/cashflow.go`, `ClassifyCashFlows`, line 116).

### BL-19: the statements page shows a fixed cash diagram

Observed, `frontend/src/monolith/components/FinancialStatementsModule.tsx:30`: the cash flow tab draws `SANKEY_DATASETS['Q4-2026']`, a seeded constant. The P&L diagram on the same page is already live. The overview page (`OverviewModule.tsx:58,63`) draws the live diagrams for Q4 2026 and the seeded constants for the other periods it offers, with no label saying they are illustrations.

### Why "use the backend reporting pack" cannot be done literally yet

Observed: the Monolith workspace is its own book. Its accounts and journals live in one JSON aggregate (`monolith_workspaces`, `internal/app/monolith.go`), not in `journal_entries`. The reporting pack (`GET /api/v1/reporting/{entity}/{period}`) reports a regional entity such as AU-OPC-01 in AUD; the Monolith workspace is a USD demonstration book. Pointing the Monolith page at the pack would show another company's numbers. One book for both is [REQ-0002](../04-requirement-pool/requirement-pool.md), still a candidate.

Observed: the backend already holds what the fix needs. `trialBalance` (`internal/app/monolith.go:2371`) computes the workspace's balances in exact decimal from the same aggregate, and `ClassifyCashFlows` classifies cash flows from actual cash legs.

## 2. Options

| Option | What changes | For | Against |
| --- | --- | --- | --- |
| **A. Backend computes the Monolith statements (recommended)** | New read route over the workspace; the backend reuses `domain/reporting`'s cash classification; the frontend only renders | One set of reporting rules, in Go, already tested for BL-12/13/18; exact decimal; the response can take the pack's statement shape, so REQ-0002 later swaps the source, not the page | A Monolith chart mapping is needed, and the mapping gains two categories (version bump, owner review per `categories.go`) |
| B. Wait for REQ-0002 | Nothing now; later the page reads the pack | No interim code | Two high findings stay open for as long as REQ-0002 takes; the default UI keeps showing wrong cash |
| C. Fix in TypeScript | Correct `computeFinancialStatements` in place | Smallest change | A second copy of the cash rules in another language, the duplication ADR-0002 §3.1 rules out as the durable fix; floats in a money path |

## 3. Proposed fix (option A)

### Backend

- **Route:** `GET /api/v1/monolith/financial-statements`. Same authorization as `GET /api/v1/monolith/workspace`. Additive: no frozen route or fixture changes.
- **Window:** the workspace has one open period (`state.period`, enforced by `parseWSDate`). Period activity is every Posted journal; opening balances are the accounts' `openingBalance`. Draft and flagged journals stay out, as in `trialBalance`.
- **Mapping:** a versioned table from each Monolith account to an `fs_category`, kept beside the workspace service. Proposed: 1010 and 1020 `CASH` (decision D2), 1100 `AR`, 1400 `PREPAID`, 2010 `AP_ACCRUAL`, 2150 `TAX_PAYABLE`, 2400 `DEFERRED_REVENUE`, 3010 and 3200 `EQUITY`, 4xxx `REVENUE`, 5010 `COGS`, 6xxx `OPEX` except 6800 `TAX_EXPENSE` and 6900 `DEPRECIATION`, 1590 `CONTRA_ASSET`. `PREPAID` and `DEFERRED_REVENUE` are new categories, both balance sheet and operating: a mapping version bump in `domain/reporting/categories.go`. An account with no mapping blocks the response (BL-13 behaviour): 409 `UNMAPPED_ACCOUNTS` naming the accounts, never a silent zero.
- **Cash flow:** opening balances enter as one synthetic balanced opening entry dated the day before the period, so `ClassifyCashFlows` and `WindowRows` see the window exactly as they do for the regional ledger. `WindowRows` already treats the pre-window balance as a balance-sheet opening and never as P&L input, which is the period basis D3 recommends. Beginning cash is the opening balance of the `CASH` accounts; ending cash is the trial balance's; the net increase is the classified net, so the reconciliation holds by construction and a failure is a real error.
- **P&L:** period column (activity only) and year-to-date column (opening plus activity), decision D3.
- **Response:** `{workspaceId, period, revision, currency, mappingVersion, incomeStatement{period, yearToDate}, balanceSheet, cashFlowStatement, cashFlowDiagram, checks}`. `cashFlowStatement` uses the pack's `CashFlowStatementReport` JSON shape. `cashFlowDiagram` is nodes and links built from the classified flows (operating, investing and financing in and out, opening and ending cash). Money is decimal strings.

### Frontend

- `api.ts` gains `loadStatements()`. `FinancialStatementsModule` and `OverviewModule` read it and reload it when the workspace revision changes.
- `computeFinancialStatements`'s cash flow block, the literal beginning cash and the hard-coded investing row are deleted. The P&L and balance sheet views render the response. Formatting stays in the frontend.
- BL-19: the cash tab draws `cashFlowDiagram`. The overview's seeded Q3 2026 and FY datasets go (decision D4), with the period selector, since the workspace holds one period.
- The test at `accountingLogic.test.ts:120` that pins the old figures is replaced, not kept.

## 4. Tests

Each finding gets a failing test at the highest seam first (Bug fix playbook step 2).

| Test | Seam | Expected, from an independent worked example |
| --- | --- | --- |
| `TestBL15MonolithStatementsUseOpeningCash` | REST, seeded workspace with its journals removed | Operating 0, investing 0, financing 0, beginning 2,319,700, ending 2,319,700, reconciled |
| `TestBL15MonolithPeriodProfitIsPeriodActivity` | REST, seeded workspace | Period net income equals the posted journals' P&L activity; YTD equals opening plus activity (466,200 plus activity) |
| `TestBL16CashEquipmentPurchaseIsInvesting` | REST, workspace with a 1500 equipment account | Dr 1500 / Cr 1010 5,000 → investing −5,000; operating unchanged |
| `TestBL16NoncashEquityTransferIsNotFinancing` | REST | Dr 3200 / Cr 3010 100 → financing 0, disclosed as noncash 100 |
| `TestBL16CreditPurchaseHasNoCashFlow` | REST | Dr 1500 / Cr 2010 → no flow, noncash disclosure (the BL-12 case on this book) |
| `TestMonolithStatementsBlockUnmappedAccount` | REST | 409 `UNMAPPED_ACCOUNTS` naming the account |
| `TestMonolithStatementsTreasurySweepIsNotACashFlow` | REST | Dr 1020 / Cr 1010 → no flow (under D2 = cash equivalent) |
| Frontend `statements render the backend response` | `node --test` on the mapping from response to view rows | Rows and totals match the response; no figure computed in the browser |
| Frontend BL-19 | same | The cash diagram changes after a posted cash entry |

Then the full suites: `go test ./...` on SQLite and PostgreSQL, `npm run build:web`, `npm run test:monolith`, and the browser check of the statements page against a running `aasd` (browser session unverified so far by owner decision, SRC-0029). The three boxes in the audit record are ticked only with these test names and the commit.

## 5. Order of work

One branch and one pull request after REQ-0037's first two tickets (see the [REQ-0037 design](../05-requirements/req-0037-rest-control-gaps/design.md#order-of-work)); it touches none of the same files, so it can also run in parallel.

1. Mapping version bump and its category tests.
2. Backend route with the BL-15 and BL-16 tests, test-first.
3. Frontend switch and BL-19.
4. Full checks, three-axis review, evidence in `07-reviews/`, audit boxes ticked.

## 6. Decisions for the owner

| ID | Question | Recommendation |
| --- | --- | --- |
| D1 | Where the Monolith statements are computed | A: the backend, reusing the regional cash classification, with the mapping version bump that adds `PREPAID` and `DEFERRED_REVENUE` |
| D2 | Is 1020 Treasury Sweep cash? | Yes, a cash equivalent: the page already counts it in ending cash, and a sweep between 1010 and 1020 is not a cash flow. If it is an investment instead, sweeps become investing flows and ending cash is 1010 alone |
| D3 | Statement basis | Period figures, with a year-to-date P&L column beside them |
| D4 | The overview's seeded Q3 2026 and FY diagrams | Remove them with the period selector. The alternative is to keep them under an "Illustration" label |

## 7. Not covered

- One book for the Monolith page and the regional ledger (REQ-0002).
- Multi-period history for the Monolith workspace: it holds one period, so comparative periods need stored history first.
- Budgeting and forecasting figures other than their starting cash.
