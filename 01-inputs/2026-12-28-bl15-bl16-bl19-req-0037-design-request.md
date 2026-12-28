# Design request: frontend findings BL-15, BL-16, BL-19 and REQ-0037

- Source ID: SRC-0034
- Received: 2026-12-28, 13:20 (owner's time zone, UTC+08:00)
- Provider: repository owner via chat
- Scope: remediation design for the three open frontend findings of the [business logic audit](../07-reviews/2026-10-21-business-logic-audit.md) and for candidate [REQ-0037](../04-requirement-pool/requirement-pool.md)

## Original messages

The assistant's message is preserved as shown to the owner; the owner's reply is preserved verbatim.

1. 13:20. Assistant (summary of what is still open, as shown):

   > BL-15、16、19 是 10 月業務邏輯審計找到的三個前端問題，REQ-0037 是 Go 遷移留下的 REST 控制缺口。

2. 13:20. Owner:

   > 由你來設計方案

## Reading

Observed: the owner asked the assistant to design the remediation. The request does not approve implementation, a status transition for REQ-0037, a change to the frozen REST/SSE contracts, or the decisions the design lists. Those wait for the owner.

## Outputs

- [BL-15, BL-16, BL-19 remediation plan](../03-planning/2026-12-28-monolith-statements-bl15-bl16-bl19.md)
- [REQ-0037 work package](../05-requirements/req-0037-rest-control-gaps/README.md) and its [design](../05-requirements/req-0037-rest-control-gaps/design.md)
