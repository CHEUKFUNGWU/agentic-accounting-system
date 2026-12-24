# REQ-0035 P6 owner decisions

- Source ID: SRC-0030
- Received: 2026-12-24 (times are the owner's time zone, UTC+08:00)
- Provider: repository owner via chat
- Scope: the three failing B13 counterexamples (P6-CX-01 to P6-CX-03), installing the frozen Python reference's dependencies for the seeded-scenario differential, and the deferral of the frontend findings BL-15, BL-16 and BL-19, as listed in the [P6 phase evidence](../07-reviews/2026-12-24-req-0035-p6-phase-evidence.md)

## Original messages

The assistant's question is preserved as shown to the owner; the owner's reply is preserved verbatim.

1. 23:59. The assistant had recommended: refuse non-numeric amounts with a line-numbered 400 (P6-CX-01), refuse amounts with more than four decimal places instead of rounding them (P6-CX-02), cap REST JSON bodies at 1 MiB with a 413 (P6-CX-03), install the Python reference's dependencies (`uv sync` in `backend/`) to run the differential, and defer BL-15, BL-16 and BL-19, which ADR-0002 §3.1 places in the Monolith frontend outside this migration. Its question:

   > 可以按建议修 B13 的三个金额和请求问题、装 Python 依赖做对比、延后前端三项发现吗？

   Owner:

   > 按建议

## Decisions

Observed, from the reply above:

- P6-CX-01, P6-CX-02, P6-CX-03: fix on the Go implementation as recommended. This changes the frozen contract for these inputs only; the frozen Python reference is not changed (ADR-0002 D3).
- Python reference dependencies: install them in the working environment to run the differential.
- BL-15, BL-16, BL-19: deferred out of REQ-0035, consenting to ADR-0002 §3.1 ("前端（不在本遷移內）… 另行排程"). They stay unticked in the business-logic audit and are scheduled separately.

These decisions do not approve the P6 cutover, the deletion of `backend/`, the directory rename or a change to REQ-0035's status.
