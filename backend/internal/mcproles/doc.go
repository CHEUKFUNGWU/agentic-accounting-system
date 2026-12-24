// Package mcproles mounts one streamable-HTTP MCP server per position at
// /mcp/<role>, mirroring backend/app/mcp_roles.py.
//
// P4 (ADR-0002 §3). Everything an agent can touch hides behind the mount:
// tool visibility per position, aas1. Bearer credential resolution with
// argon2 verification, the human-only tool wall (control O2-g: no review,
// sign-off or pack-lock tool is registered on ANY surface, and every
// aas1. credential belongs to an agent — a credential resolving to a human
// principal gets no session), per-call audit, and position-scoped
// projections on every response. The exception queue's resolve_exception
// stays on FINANCE_MANAGER exactly as the reference registers it — O2-g
// scopes "close" to proposals and periods, not the exceptions queue.
//
// Absorbed here: BL-07 (scoped projections everywhere) and BL-08 (evidence
// scope + active-evidence checks). BL-06/BL-31 land with the review
// DECISION path (P5's human REST flow) — P4's share is that no agent
// surface admits a review decision anywhere, and the pending-review queue
// reads the single P1 policy (positions.MayReview/RequiredReviewer).
package mcproles
