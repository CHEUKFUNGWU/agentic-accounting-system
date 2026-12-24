package reporting

import (
	"fmt"
)

// The pack lock (ADR-0002 §3 P3): the decision rules of the reference's
// lock_and_sign_reporting_pack — the HUMAN_CPA-only signer gate, the five
// reconciliation proofs, and the stamp the success writes (the
// REVIEWED_AND_LOCKED status plus the period.reviewed_and_locked outbox
// event). The pure surface is the DECISION; writing the entity's status
// and publishing the event are the store/orchestrator's (P4/P5 wiring).
//
// The refusal shape mirrors the reference's wire contract: a lock tool
// answers {status: "ERROR", reason: <frozen string>} rather than raising,
// so the refusals here are results, not Go errors — the strings are the
// frozen contract the MCP layer will speak.

// RoleHumanCPA is the only role allowed to seal a pack.
const RoleHumanCPA = "HUMAN_CPA"

// PackLockSigner identifies the principal attempting the seal.
//
// CONTRACT (binding on the P4/P5 enforcement wall): the Role MUST be
// resolved server-side from the AUTHENTICATED principal — the way the
// reference resolves it from its own PRINCIPALS table
// (mcp_server.py:744-745) — never accepted from a client-supplied key or
// role field. The decision here is deliberately pure over the (key, role)
// pair; authenticating the caller and resolving the role is the wall's
// job, and an unknown or non-CPA identity fails closed there before this
// function ever runs.
type PackLockSigner struct {
	PrincipalKey string
	Role         string
	// DisplayName is the principal's agent_name, recorded in the event
	// payload (the reference's cpa.agent_name).
	DisplayName string
}

// PackLockEvent is the outbox event the successful seal publishes.
type PackLockEvent struct {
	EventType   string            `json:"event_type"`
	EntityCode  string            `json:"entity_code"`
	AggregateID string            `json:"aggregate_id"`
	Payload     map[string]string `json:"payload"`
}

// PackLockResult is the lock decision: a refusal (Status "ERROR" with the
// frozen reason) or the stamp (the new reporting status and the event).
type PackLockResult struct {
	Status          string         `json:"status"`
	Reason          string         `json:"reason,omitempty"`
	ReportingStatus string         `json:"reporting_status,omitempty"`
	Event           *PackLockEvent `json:"event,omitempty"`
}

// EvaluatePackLock runs the signer gate and the reconciliation proofs in
// the reference's order, first refusal wins. checks carries the pack's
// consistency_checks (the five proofs and the two variances; the
// net-profit-flows check is not part of the lock gate — the reference
// never reads it here). A nil checks reads as the reference's empty
// proofs dict: every gate fails, the first refusal speaks.
//
// Status "LOCKED" is an internal discriminator for callers, not part of
// the reference's wire contract — the reference's success answer is the
// regenerated pack, whose bytes the golden fixtures pin (pack_*.json);
// returning that pack is the P4 tool layer's composition.
func EvaluatePackLock(checks *ConsistencyCheckReport, signer PackLockSigner, entityCode, period string) *PackLockResult {
	if checks == nil {
		checks = &ConsistencyCheckReport{}
	}
	if signer.Role != RoleHumanCPA {
		return &PackLockResult{Status: "ERROR",
			Reason: fmt.Sprintf("UNAUTHORIZED_SIGNER: Principal '%s' is not an authorized HUMAN_CPA.", signer.PrincipalKey)}
	}
	if !checks.TrialBalanceBalanced {
		return &PackLockResult{Status: "ERROR",
			Reason: "RECONCILIATION_PROOF_FAILED: Unadjusted Trial Balance is out of balance."}
	}
	if !checks.AdjustmentsBalanced {
		return &PackLockResult{Status: "ERROR",
			Reason: "RECONCILIATION_PROOF_FAILED: Adjusting Journal Entries are out of balance."}
	}
	if !checks.ReportedBalanceBalanced {
		return &PackLockResult{Status: "ERROR",
			Reason: "RECONCILIATION_PROOF_FAILED: Adjusted Trial Balance is out of balance."}
	}
	if !checks.BalanceSheetEquationBalanced {
		return &PackLockResult{Status: "ERROR",
			Reason: fmt.Sprintf("RECONCILIATION_PROOF_FAILED: Balance Sheet equation out of balance (variance: %s).",
				checks.BalanceSheetVariance.String())}
	}
	if !checks.CashFlowReconcilesToBSCash {
		return &PackLockResult{Status: "ERROR",
			Reason: fmt.Sprintf("RECONCILIATION_PROOF_FAILED: Cash Flow does not reconcile to Balance Sheet cash (variance: %s).",
				checks.CashFlowVariance.String())}
	}
	return &PackLockResult{
		Status:          "LOCKED",
		ReportingStatus: "REVIEWED_AND_LOCKED",
		Event: &PackLockEvent{
			EventType:   "period.reviewed_and_locked",
			EntityCode:  entityCode,
			AggregateID: fmt.Sprintf("%s-%s", entityCode, period),
			Payload: map[string]string{
				"signed_by": signer.DisplayName,
				"period":    period,
			},
		},
	}
}
