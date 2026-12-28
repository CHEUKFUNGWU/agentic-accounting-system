# REQ-0035 code review: owner decisions

- Source ID: SRC-0033
- Received: 2026-12-27 and 2026-12-28 (times are the owner's time zone, UTC+08:00)
- Provider: repository owner via chat
- Scope: the decisions the REQ-0035 code review (P0–P3 findings, 2026-12-24) left to the owner: P1-1, P1-2 and P1-6, P2-4, P2-5, P2-10, P2-13 and P2-22, and the instructions to fix the findings and merge the fixes. Evidence: [review fixes, P0 and P1](../07-reviews/2026-12-27-req-0035-review-fixes.md), [review fixes, P2 and P3](../07-reviews/2026-12-28-req-0035-review-fixes-p2-p3.md)

## Original messages

The assistant's messages are preserved as shown to the owner; the owner's replies are preserved verbatim.

1. 00:15. Owner:

   > 對了，agentic accounting是不是有對findings還沒修復

   The assistant listed the open findings and recommended a task to fix the two P0s and the P1s that need no owner decision. Owner, 00:18:

   > 先修 P0 和 P1

2. 00:20. Owner:

   > 啥需要我定

   Assistant:

   > 有三件要你定，都跟財務經理代理的權限和憑證號有關。
   >
   > 1. **P1-1 代理能不能直接過帳：** 現在財務經理代理（不是人）可以直接付款、開發票、銀行批次等，全部直接記成 Posted，等於繞過人工核准。我建議代理的過帳指令一律先落成草稿等人審；最少先把 bill.pay、bank.exception、bank.batch 加進人工門檻。
   > 2. **P1-2 職責分離：** 同一個財務經理同時能建帳單、付款、對帳，規則寫了但沒執行。我建議把財務經理的指令拆開，比如建帳單一個角色、付款和對帳另一個，然後在執行時強制檢查。
   > 3. **P1-6 憑證號格式：** 現在是 JV-2026-0001，但序號每月重置，所以每個月都有一張 JV-2026-0001。我建議改成 JV-2026-10-0001（帶月份）；另一個選擇是按會計年度連號。
   >
   > P1-6 其他部分（沖銷後重複發號、加唯一索引）不用你定，任務照修。另外 P2-22（代理能關閉人工例外佇列，包括自己提出的）也要你定，不過這次只修 P0 和 P1，可以之後再說。
   >
   > 三項都照我建議嗎？

   Owner, 00:21:

   > 都照你建議

3. 00:29. Owner:

   > 直接merge就好

4. 00:30. Owner:

   > 搞完這個就修P2P3

   Owner, 00:31, when the assistant said it would ask about P2-22 first:

   > 先問

   Assistant:

   > P2-22：財務經理代理現在可以關閉人工例外佇列裏的項目，包括它自己提出的那些，等於自己舉報再自己結案。Python 版也是這樣。
   >
   > 我建議只讓人類關閉例外；如果代理要參與，最多讓它提出處理建議，由人確認後才結案。
   >
   > 照這個做嗎？

   Owner, 00:31:

   > 照你建議

5. 01:33. Assistant:

   > P2 和 P3 裏有兩項牽涉會計或產品規則，要你定。其他項我會照修。
   >
   > 1. **P2-5 跨年度損益：** 損益科目的餘額會一直累積到下一年，去年的收入在試算表上變成今年的期初。科目表裏沒有保留盈餘科目。我建議每家公司加一個保留盈餘科目，試算表按 fiscal_periods 的會計年度，把以前年度的損益淨額併入它的期初。這樣不會產生過帳分錄。
   > 2. **P2-13 重複憑證：** 現在用內容雜湊去重，同一人建兩張內容完全一樣的憑證，第二張會被悄悄吞掉。我建議改成客戶端帶 Idempotency-Key 才去重，沒帶就照建。代價是 B01 反例測試要改成用 key 重送。
   >
   > 要照我的建議修這兩項，還是先跳過？

   Owner, 02:00:

   > 都照你建議

6. 02:32. Owner:

   > 修到P2-17先停下來

7. 2026-12-27 23:28. Owner, after the report that P2-1 to P2-17 were fixed:

   > 繼續

   Owner, 23:30:

   > 修完P2-18到P2-28先

8. 2026-12-28 00:05. Assistant, after the report that P2-18 to P2-28 were fixed:

   > P2-4 和 P2-10 還等你定：沒建會計期間就拒絕過帳、軟關帳只讓人做調整；2190 和 1110 加進建這筆分錄的角色範圍再強制檢查。兩項都照建議，接着修其餘 P3 嗎？

   Owner, 02:05:

   > 照建議，繼續 P3

   Owner, 02:05:

   > P2-4 和 P2-10 還等你定：沒建會計期間就拒絕過帳、軟關帳只讓人做調整；2190 和 1110 加進建這筆分錄的角色範圍再強制檢查。兩項都照建議

   Owner, 02:06:

   > 修完就merge

9. 2026-12-28 02:52. Assistant, after the P2/P3 pull request was merged:

   > 我建議先做建立會計期間的指令，因為種子資料只建到 2026-12，1 月 1 日起所有過帳都會被拒絕。

   Owner, 02:53:

   > 做會計期間的指令

## Decisions

Observed, from the replies above:

- Fix both P0s and the P1s, then the P2s and P3s.
- P1-1: every posting command from a non-human actor in the Monolith lands as a draft for human review.
- P1-2: FINANCE_MANAGER's Monolith commands are split so recording a bill is held apart from paying and reconciling, and the split is enforced when a command runs.
- P1-6: voucher numbers carry the month: `JV-<year>-<month>-NNNN`, for example `JV-2026-10-0001`.
- P2-22: only people close items in the human exception queue; an agent may at most propose a resolution that a person confirms.
- The fixes are merged without a further owner review of the pull requests.
- P2-5: each entity has a retained earnings account (3200); the trial balance folds prior fiscal years' profit and loss into its opening, with no posting.
- P2-13: commands are deduplicated only when the client sends an Idempotency-Key; without one every command runs.
- P2-4: posting into a period that has not been created is refused; a soft-closed period takes only adjustments made by a person.
- P2-10: 2190 and 1110 are added to the scope of the role that records the personal expense split, and the split's scope is enforced.
- The P2 and P3 work paused after P2-17 and after P2-28 at the owner's word, and the P2/P3 pull request is merged once the rest of P3 is fixed.
- P2-4 follow-up: a command opens accounting periods, since the seed stops at 2026-12.

Inferred by the assistant, not stated by the owner:

- P1-2 names no role for recording bills. The assistant gave `bill.create` to the payables accountant agent (AP_CLERK), which reaches the Monolith only through a payables view; the alternative was to leave payments and reconciliation to the founder.
- P1-13 names entity isolation for every principal. Because the reviewing CPA reads every entity of the group, the fix holds agents to `AU-OPC-01` and leaves people's access to every entity until REQ-0003.
- P2-4 says "adjustments made by a person". The assistant reads an adjustment as an entry in the `AJE_MONTH_END` or `RJE_RECLASS` layer whose creator's principal row is a person, and added an endpoint for a person to open a period, since posting now needs one.
- P2-10 says "the role that records the entry". The assistant gave 2190 and 1110 to the payables accountant for the split only, leaving its scope for other vouchers unchanged, so the bank account stays with the cashier elsewhere.

- The period command (`aasd periods open`) opens months only, at most 12 in one run, never opens future months by itself, and leaves a stored period of any status as it is, and refuses a new month behind a period that is no longer OPEN. The REST endpoint for one month keeps its earlier behaviour. Like `aasd auth` it is a local operator command with no principal of its own; agents have no route to it. The owner named none of these limits.

These decisions do not change REQ-0035's status.
