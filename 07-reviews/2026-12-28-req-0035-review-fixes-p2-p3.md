# REQ-0035 code review fixes: P2 and P3

Date: 2026-12-28, branch `req-0035/review-fixes-p2-p3` from `main` after the P0 and P1 fixes ([review fixes, P0 and P1](2026-12-27-req-0035-review-fixes.md)). Fixes for the P2 and P3 findings of the REQ-0035 code review of 2026-12-24. The owner's decisions on P2-4, P2-5, P2-10, P2-13 and P2-22 are in [SRC-0033](../01-inputs/2026-12-27-req-0035-review-owner-decisions.md).

Each fix has a test that fails without the fix, except where the table says the test pins the outcome only. The full suite passes on SQLite, on PostgreSQL 16 and under `go test -race`.

## P2 fixes

| Finding | Fix | Test |
| --- | --- | --- |
| P2-1 chain verifier and allocator disagreed | `VerifyHashChain` reads POSTED and REVERSED entries in `block_index` order | storetest reversal pin |
| P2-2 control allocations did not accumulate | A receivable is checked against its cumulative allocation; a bill allocated twice is refused | `review_p22_test.go`, `TestReviewP22MonolithAllocationsAccumulate` |
| P2-3 posting did not hold the entry invariants | `checkRowInvariants` refuses one-sided, negative, unbalanced or header-mismatched entries (`UNBALANCED_ENTRY`) | `TestReviewP23PlanHoldsTheEntryInvariants` |
| P2-4 a missing period counted as OPEN; soft close took any posting | Owner decision. Posting needs a stored period (`PERIOD_NOT_OPENED`); a `SOFT_CLOSE` period takes only an adjusting entry (`AJE_MONTH_END`, `RJE_RECLASS`) that a person prepared (`PERIOD_SOFT_CLOSED`). A person opens a period with `POST /api/v1/entities/{entity}/periods` | `TestReviewP24PostingNeedsAnOpenedPeriod`, storetest `PostNeedsAnOpenedPeriod`, `TestReviewP24APersonOpensAPeriod` |
| P2-5 profit and loss carried across years | Owner decision. Seed adds 3200 Retained Earnings; balances fold prior-year P&L into 3200's opening by fiscal year | `TestReviewP25ProfitAndLossRollsIntoRetainedEarnings` |
| P2-6 tax schedule fabricated output tax | Output-tax boxes read 0 with `OUTPUT_TAX_PENDING_TRANSACTION_DERIVATION`; AU G1 is total revenue | `bl20_test`, recordings |
| P2-7, P2-8 agents ticked close steps; overrides recorded the wrong actor | `close.checklist` needs a person; an override records the acting principal | `TestReviewP27CloseChecklistIsAPersons`, `TestReviewP28DuplicateOverrideRecordsTheActor` |
| P2-9 bill approval with an unknown creator | A bill stores its creator; approval refuses `SOD_CREATOR_UNKNOWN` when neither the bill nor the audit trail names one | `TestReviewP29BillApprovalNeedsAKnownCreator` |
| P2-10 expense split skipped scope and took fake evidence | Evidence must be an uploaded document of the entity (`EVIDENCE_NOT_FOUND`). Owner decision: the payables accountant's scope gains 2190 and 1110 for the split only, and the split's lines are checked (`ACCOUNT_OUT_OF_SCOPE`) | `TestReviewP210SplitNeedsRealEvidence`, `TestReviewP210ExpenseSplitScope` |
| P2-11 a panic in a write leaked the transaction | Both `withWrite` roll back and release on panic | storetest `PanicInWriteReleasesTheTransaction` |
| P2-12 restore replaced before verifying | Restore stages and verifies (integrity, document hashes, chain) before replacing, removes stale `-wal`/`-shm`, refuses the open database | storetest backup round trip |
| P2-13 identical commands were silently merged | Owner decision. Deduplication only with an `Idempotency-Key`; the same key with another payload answers `IDEMPOTENCY_KEY_REUSED` | `TestReviewP213IdempotencyKeyDecidesReplays` |
| P2-14 posting raced the sign-off | Posting reads `reporting_status` under the entity lock | storetest `PostAfterSignOffRefuses` |
| P2-15 a chain position could be taken twice | Migration `0011`: unique `(entity_code, block_index)` for sealed entries | storetest `ChainBlockIsUnique` |
| P2-16 a stale delivery outcome overwrote a newer one | Outcomes are fenced by lease; crashed attempts count, and a row fails after five | storetest `P5OutboxLeaseFencing` (pins the outcome) |
| P2-17 corrupt Monolith receipts were ignored | Commands refuse `WORKSPACE_RECEIPTS_CORRUPT` | `TestReviewP217CorruptReceiptsFailClosed` |
| P2-18 human-only positions had MCP surfaces | They are not mounted, and their credentials never resolve | `TestReviewP218HumanOnlyPositionNeverResolves`, `TestWallDenyShapes` |
| P2-19 MCP write retries duplicated drafts | `create_voucher`, `reverse_voucher` and `raise_exception` take an optional `idempotency_key` | `TestReviewP219WriteToolsHonourIdempotencyKeys`, storetest `RaiseExceptionReceiptReplays` |
| P2-20 new agents vanished from review queues | Positions come from the principals table first | `TestReviewP220NewAgentsVouchersReachTheReviewQueue` |
| P2-21 MCP arguments unvalidated | Checked against the served schema (`INVALID_ARGUMENTS`); unknown arguments still ignored | `TestReviewP221ArgumentsMeetTheSchema` |
| P2-22 agents closed the human exception queue | Owner decision. `resolve_exception` records a proposal (migration `0012`, `exception_proposals`); a person closes the exception at `POST /api/v1/exceptions/{id}/resolve`, listed by `GET /api/v1/exceptions` | `TestReviewP222OnlyAPersonClosesAnException`, storetest `ExceptionProposalsWaitForAPerson` |
| P2-23 REST review routes lacked an agent guard | `enforceAccess` refuses agents with `HUMAN_REVIEWER_REQUIRED` | `TestReviewP223ReviewingAgentsCannotApproveOverREST` |
| P2-24 failed reads failed open | Control accounts and entity reads return errors (404/500) | `TestReviewP224FailedReadsFailClosed` |
| P2-25 uploads uncapped and parsed before the owner check | `MaxBytesReader` caps the body; attachments check owner first | `TestReviewP225UploadsAreCappedAndOwnerChecked` |
| P2-26 event streams polled every 15ms and held shutdown | 250ms poll, bounded seen set, credential recheck each second, `CloseStreams` on shutdown | `TestReviewP226EventStreamsEnd` |
| P2-27 delivery worker not waited for at shutdown | `startDeliveryWorker`: nudged by writes, stopped and waited for before the store closes, errors logged | `TestReviewP227WorkerFinishesItsDispatchBeforeStopping` |
| P2-28 auth CLI | reset-password is one transaction; Windows warns before a visible prompt; directories 0700, files 0600 | storetest `ResetPasswordIsOneTransaction`, `TestReviewP228FilesAreOwnerOnly` |

## P3 fixes

| Finding | Fix | Test |
| --- | --- | --- |
| P3-1 SaveJournal could insert POSTED rows | Inserts take only pre-posting states without seal fields; the claimed draft must match the document's entity | storetest `InsertStartsBeforePosting` |
| P3-2 posting locked the caller's entity | Fixed with P2-14: the stored entity is locked | storetest `PostAfterSignOffRefuses` |
| P3-4 migration stamp not atomic; no lock | Stamp in one transaction; PostgreSQL `Migrate` under an advisory lock | `TestReviewP34ConcurrentMigrateTakesTurns` (pins the outcome; it also passed without the lock) |
| P3-5 lock event for a missing entity; concatenated JSON | `ENTITY_NOT_FOUND` (with P2-14); payload marshalled | `TestReviewP35LockEventPayloadIsMarshalled` |
| P3-6 backup deleted the old copy first; no fsync | With P2-12: write to `.partial`, fsync, rename | storetest backup round trip |
| P3-7 `receiptsMissing` matched too much | SQLSTATE 42P01 on `command_receipts` (PG); the exact table name (SQLite) | `TestReviewP37ReceiptsMissingIsExact` |
| P3-8 `reverse_voucher` hid the new draft | The answer leads with the draft's `journal_id` | `TestReverseVoucherRules` |
| P3-9 MCP reads failed open | Empty vouchers are the creator's only; ledger memos only from openable vouchers; activity capped at 500; audit rows name the written entity | `TestReviewP39ReadsFailClosed` |
| P3-10 login timing and lockout | Dummy argon2id check for missing accounts; account bucket keyed by account and address | `TestReviewP310LoginThrottleAndTiming` |
| P3-11 internal 5xx text, rebound Host, cookie clear | Coded refusals only on 5xx; same-host origin only for loopback; cookie cleared with its set attributes | `TestReviewP311ErrorsOriginsCookies` |
| P3-12 server timeouts; plain HTTP | Read and idle timeouts; warning beyond loopback | `TestReviewP312PlainHTTPWarning` |
| P3-13 close-period check | Needs a person with review authority; no nil dereference | `TestReviewP313ClosePeriodNeedsAReviewingPerson` |
| P3-14 pack claimed opex included custom AJEs | Note reads "From the posted ledger (N custom AJE(s) logged)" | recordings |
| P3-15 net profit check was a tautology | Balance-sheet-implied profit compared with P&L profit | `pack_us_margin` recording |
| P3-17 Monolith and provisioning edges | Amortization once per period; missing preferences map created; provisioning checks the position | `TestReviewP317MonolithEdges`, `TestReviewP317ProvisionChecksThePosition` |

## Self-review

A review of the branch on three axes (spec, standards, controls) found one issue to fix: P3-12's new `ReadTimeout` could have cut open event streams. The stream now clears its read deadline through `http.ResponseController` (`noStoreWriter` gains `Unwrap`); `TestReviewP312StreamOutlivesReadTimeout` pins the outcome, and it also passed without the change on Go 1.27. Noted, not changed: posting now needs a stored period and the seed opens 2026-09 to 2026-12, but only the REST route opens later periods; the frontend and CLI have no way yet.

## Not done

- **P3-3:** reads do not set the tenant. No policy exists and `WithTenant` has no caller; scoping reads needs every PostgreSQL read to run in a tenant transaction, which belongs with the work that adds the policies.
- **P3-7:** the frozen `0001` baseline keeps `CAST(... AS REAL)`; the empty `created_at` difference was not examined.
- **P3-11:** no Host allowlist for every request.
- **P3-16:** rounding stays as recorded: validation and reversal at four places `HALF_EVEN` (the reference's `vouchers.q4`), conversion `HALF_UP` (`localization.q4`). Amounts reach validation already at four places, so the modes cannot differ there today; unifying them is a rounding policy change, and the recordings `q4_half_even_*` pin the current rule.
- **P3-18:** module path typo, kept as recorded.
- **P2-16:** HMAC signing and Idempotency-Key headers on dispatch, retry backoff, and a configurable MCP endpoint.
- **P2-22:** the exception queue has a REST API and no frontend page yet.
- **P2-28:** typed passwords still show on Windows (hiding them needs a new dependency); existing files keep their modes until rewritten.

## Golden fixtures

A single changed value is re-baselined in place; a changed flow is registered in `fixtures/divergences.yaml`.

- Registered: `REV-P2-10` (`rest/legacy_flow_split`).
- Re-baselined for P2-5 (the 3200 row): ledger `balances_2026_10`, `balances_2027_01_carry_forward`, `close_into_locked_next_2026_10`, `close_ok_2026_12`, `ledger_4100_2026_10`, `tb_report_rows_2026_10`, `tb_rows_2026_10`; REST `access_matrix_read`, `access_matrix_write`, `bl03_second_reversal_posted`, `legacy_flow_aje`, `legacy_flow_split`, `seed_fresh_start`, `seed_reporting_packs`, `vouchers_flow_reverse`, `vouchers_flow_review_post`.
- P2-6: reporting `pack_au_opc_locked`, `pack_au_opc_ready`, `tax_au_prepay_zero`; MCP `call_*_get_reporting_pack`; REST packs.
- P2-18: REST `access_matrix_read`, `legacy_flow_desktop`, `seed_fresh_start` (surfaces list).
- P2-19: MCP `surfaces_*` (the optional argument); `schemas.go` notes the change.
- P2-4: the five `posting/post_ok_*` inputs gain the open October period they post into.
- P3-11: REST `auth_login` (logout cookie).
- P3-14: the 16 recordings that show the custom AJE note.
- P3-15: reporting `pack_us_margin` (`net_profit_flows_to_equity` false for unbalanced books).

## Behaviour changes to note

- Posting into a month with no period row is refused. The seed opens 2026-09 to 2026-12; later months need `POST /api/v1/entities/{entity}/periods`.
- Agents' ordinary entries are refused in a soft-closed period.
- The tax schedules' output-tax boxes read 0 until output tax is derived from transactions.
- Commands without an Idempotency-Key always run, including identical ones.
