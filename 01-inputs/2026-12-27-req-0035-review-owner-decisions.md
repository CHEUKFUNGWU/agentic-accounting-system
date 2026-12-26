# REQ-0035 code review: owner decisions

- Source ID: SRC-0033
- Received: 2026-12-27 (times are the owner's time zone, UTC+08:00)
- Provider: repository owner via chat
- Scope: the decisions the REQ-0035 code review (P0–P3 findings, 2026-12-24) left to the owner: P1-1, P1-2 and P1-6, P2-22, and the instruction to fix the findings and merge the fixes. Evidence: [review fixes](../07-reviews/2026-12-27-req-0035-review-fixes.md)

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

## Decisions

Observed, from the replies above:

- Fix both P0s and the P1s, then the P2s and P3s.
- P1-1: every posting command from a non-human actor in the Monolith lands as a draft for human review.
- P1-2: FINANCE_MANAGER's Monolith commands are split so recording a bill is held apart from paying and reconciling, and the split is enforced when a command runs.
- P1-6: voucher numbers carry the month: `JV-<year>-<month>-NNNN`, for example `JV-2026-10-0001`.
- P2-22: only people close items in the human exception queue; an agent may at most propose a resolution that a person confirms.
- The fixes are merged without a further owner review of the pull requests.

Inferred by the assistant, not stated by the owner:

- P1-2 names no role for recording bills. The assistant gave `bill.create` to the payables accountant agent (AP_CLERK), which reaches the Monolith only through a payables view; the alternative was to leave payments and reconciliation to the founder.
- P1-13 names entity isolation for every principal. Because the reviewing CPA reads every entity of the group, the fix holds agents to `AU-OPC-01` and leaves people's access to every entity until REQ-0003.

These decisions do not change REQ-0035's status.
