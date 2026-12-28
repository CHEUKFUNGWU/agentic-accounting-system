# Cross-requirement planning

Maintain the problem space, module map, and cross-requirement decision records. Keep individual requirement definitions in `05-requirements/`.

## Current planning drafts

- [Product roadmap](product-roadmap.md): Mainland China → Hong Kong → Australia → North America, external MCP agents, controlled automatic posting, version goals and acceptance gates.
- [Accounting control matrix](accounting-control-matrix.md): invariants, policy conditions, economic scenarios and failure cases.
- [UX workflow blueprint](ux-workflow-blueprint.md): role-based tasks, review, reconciliation, close and usability acceptance.
- [ADR-0001: Agent-first MCP architecture](adr-0001-agent-first-mcp-architecture.md): domain-only MCP access, OAuth for MCP connections, tenant × entity × position identity, tiered autonomy, standard Postgres with Supabase optional. Direction (D1–D6) accepted by the owner on 2026-10-21 and autonomy thresholds set; license (O1), O3 and O4 remain open ([SRC-0017](../01-inputs/2026-10-21-agent-first-mcp-architecture-request.md)).
- [Monolith statements from the backend (BL-15, BL-16, BL-19)](2026-12-28-monolith-statements-bl15-bl16-bl19.md): remediation plan for the three frontend findings; decisions D1–D4 accepted by the owner on 2026-12-28 ([SRC-0034](../01-inputs/2026-12-28-bl15-bl16-bl19-req-0037-design-request.md)).

The owner confirmed the market sequence and agent model in [SRC-0005](../01-inputs/2026-10-18-roadmap-request.md). Detailed scope, estimates and gates remain proposals. Requirement status is maintained only in the [pool](../04-requirement-pool/requirement-pool.md).
