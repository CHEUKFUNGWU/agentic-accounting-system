# Design request: frontend findings BL-15, BL-16, BL-19 and REQ-0037

- Source ID: SRC-0034
- Received: 2026-12-28, 13:20 and 13:41 (owner's time zone, UTC+08:00)
- Provider: repository owner via chat
- Scope: remediation design for the three open frontend findings of the [business logic audit](../07-reviews/2026-10-21-business-logic-audit.md) and for candidate [REQ-0037](../04-requirement-pool/requirement-pool.md)

## Original messages

The assistant's message is preserved as shown to the owner; the owner's reply is preserved verbatim.

1. 13:20. Assistant (summary of what is still open, as shown):

   > BL-15、16、19 是 10 月業務邏輯審計找到的三個前端問題，REQ-0037 是 Go 遷移留下的 REST 控制缺口。

2. 13:20. Owner:

   > 由你來設計方案

3. 13:37. Assistant, after opening PR #14 (as shown; the list is condensed here to its ten items):

   > 我的十項建議：報表改在後端按工作區算，科目對照表加「預付」和「遞延收入」兩類；1020 理財戶當作約當現金；報表只算本期，損益表另加一欄年初至今；概覽寫死的 Q3 和全年圖拿掉；提交、作廢、沖銷都發事件，每次寫入都記審計；MCP 發跟 REST 一樣的事件；順便修費用拆分固定回傳 2026-10 報表的問題；調整分錄必須填期間，日期預設為期末那天；關帳和簽核先用 `aasd` 指令並輸入本人密碼，網頁入口等多重驗證做好再開；簽核只鎖簽了的那個期間。
   >
   > 合併只是定下方案，實作會另外開 PR。要照這十項建議合併 PR #14 嗎？

4. 13:41. Owner:

   > 照建議合併

## Reading

Observed: the owner asked the assistant to design the remediation (message 2), then accepted all ten recommendations and the merge of the design (message 4).

## Decisions (2026-12-28)

- D1–D4 in the [BL-15/16/19 plan](../03-planning/2026-12-28-monolith-statements-bl15-bl16-bl19.md#6-decisions-for-the-owner): accepted as recommended, including the mapping version bump that adds `PREPAID` and `DEFERRED_REVENUE`.
- E1–E6 in the [REQ-0037 design](../05-requirements/req-0037-rest-control-gaps/design.md#decisions-for-the-owner): accepted as recommended.
- The design is merged into `main` as the plan for implementation, which comes in separate pull requests.

These decisions do not record a status transition for REQ-0037, which stays as the pool shows, and do not start implementation. Changing the frozen fixtures the design lists follows from E1 and E4 and is recorded with each implementation PR's evidence.

## Outputs

- [BL-15, BL-16, BL-19 remediation plan](../03-planning/2026-12-28-monolith-statements-bl15-bl16-bl19.md)
- [REQ-0037 work package](../05-requirements/req-0037-rest-control-gaps/README.md) and its [design](../05-requirements/req-0037-rest-control-gaps/design.md)
