# REQ-0035 P6 cutover approval

- Source ID: SRC-0031
- Received: 2026-12-25 (times are the owner's time zone, UTC+08:00)
- Provider: repository owner via chat
- Scope: the REQ-0035 P6 cutover to the Go backend after the [P6 phase evidence](../07-reviews/2026-12-24-req-0035-p6-phase-evidence.md) was presented in PR #8

## Original messages

The assistant's question is preserved as shown to the owner; the owner's replies are preserved verbatim.

1. 02:24. The assistant reported that P6 acceptance was complete and recommended: merge PR #8, then open a new PR that deletes `backend/`, renames `backend-go` to `backend`, and updates AGENTS.md, docs and deployment documents, asking again before merging that PR. Its question:

   > 可以按建议切换吗？

   Owner, choosing the option labelled 按建议切换:

   > 按建议切换

2. 02:25. Owner:

   > 做完直接合併，無需問我

## Decisions

Observed, from the replies above:

- Cutover approved: the Go backend becomes the only backend. This is the owner's approval of cutover and decommissioning named in the ADR-0002 §3 P6 gate.
- Delete the Python reference `backend/` (the destructive step ADR-0002 and the work order reserve for the owner's confirmation at the time).
- Rename `backend-go/` to `backend/` (ADR-0002 D5 left the name to the owner at P6).
- PR #8 merges, and the cutover PR merges when its checks pass, without a further question to the owner.

These decisions do not change REQ-0035's status in the requirement pool, approve REQ-0037, or schedule BL-15, BL-16 and BL-19.
