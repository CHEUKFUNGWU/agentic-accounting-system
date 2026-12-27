package mcproles

// The wall's visibility half: which tools a position's surface registers.
// The exposure matrix of mcp_roles.build_role_server's conditions IS the
// visibility spec (positions.py is the authority): invisibility is a
// security property — a tool that was never registered cannot be called
// even if a hostile document talks the model into trying (the package
// doc's rationale, mcp_roles.py's docstring).

import (
	"sort"
	"strings"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/positions"
)

// reviewVoucher is deliberately NEVER registered: these surfaces only admit
// agent credentials, and review decisions require a human (ADR-0001 O2-g).
// The reference keeps _review_voucher as the shared implementation guarded
// by authorize_review for any future human-authenticated session; the Go
// decision path is the REST flow (P5) over the same positions rules. The
// same holds for the human-only pack seal (lock_and_sign_reporting_pack):
// its decision rules are reporting.EvaluatePackLock (P3), whose signer is
// resolved server-side from the AUTHENTICATED principal — and no MCP
// surface carries a human credential, so no mount can seal a pack.
const reviewVoucher = "review_voucher"

// ToolNames mirrors build_role_server's registration order: the ordered
// tool list of one position's surface. Never includes a human-only tool —
// the wall refuses the human credential that could reach one, and no
// review/approve/reject/sign/close tool exists on any agent surface.
func ToolNames(position positions.Position) []string {
	var names []string

	// ---- identity & read (every position) ------------------------------
	names = append(names,
		"whoami",
		"list_accounts",
		"get_account_ledger",
		"list_vouchers",
		"get_voucher",
	)

	// ---- read, restricted ----------------------------------------------
	if position.ReadAllAccounts || position.CanReview {
		names = append(names, "get_reporting_pack")
	}

	// ---- prepare --------------------------------------------------------
	if position.CanPrepare {
		names = append(names,
			"create_voucher",
			"propose_entry_from_document",
			"attach_evidence",
		)
	}
	if position.CanPrepare && !position.CashCustody {
		names = append(names,
			"submit_voucher",
			"void_voucher",
			"reverse_voucher",
		)
	}

	// ---- review ---------------------------------------------------------
	if position.CanReview {
		// get_pending_reviews only. review_voucher is deliberately not
		// registered (the reference's comment, kept verbatim in spirit:
		// these surfaces only admit agent credentials, and review decisions
		// require a human — ADR-0001 O2-g).
		names = append(names, "get_pending_reviews")
	}

	// ---- exceptions -----------------------------------------------------
	if position.CanPrepare || position.CanReview {
		names = append(names, "raise_exception")
	}
	if position.ReadAllAccounts && (position.CanReview || position.IsHuman) {
		names = append(names,
			"get_agent_activity",
			"get_unreviewed_agent_entries",
		)
	}
	if position.PositionID == "GL_ACCOUNTANT" || position.PositionID == "FINANCE_MANAGER" || position.IsHuman {
		names = append(names, "list_exceptions")
	}
	if position.PositionID == "FINANCE_MANAGER" || position.IsHuman {
		names = append(names, "resolve_exception")
	}

	return names
}

// RolePath mirrors mcp_roles.role_path: one surface per position at
// /mcp/<role-lowercase-hyphenated>.
func RolePath(position positions.Position) string {
	return "/mcp/" + strings.ToLower(strings.ReplaceAll(position.PositionID, "_", "-"))
}

// MountedPositions lists the surfaces the reference mounts: every position
// except ADMIN (ROLE_SERVERS: pid != "ADMIN").
func MountedPositions() []positions.Position {
	var out []positions.Position
	for _, id := range positions.PositionIDs {
		// Positions that only a person may hold get no MCP endpoint: people
		// never sign in through an API credential (REQ-0035 review P2-18).
		if id == "ADMIN" || positions.POSITIONS[id].IsHuman {
			continue
		}
		out = append(out, positions.POSITIONS[id])
	}
	return out
}

// sortedToolNames is the describe_surfaces presentation form (sorted), used
// by inventories; the surface's own list order stays the reference's.
func sortedToolNames(names []string) []string {
	out := append([]string{}, names...)
	sort.Strings(out)
	return out
}
