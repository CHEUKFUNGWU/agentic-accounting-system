package mcpserver

import (
	"bytes"
	"encoding/json"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/domain/voucher"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/store"
)

// The read views of the frozen surface: vouchers.summarise and the
// trial-balance account dicts of vouchers.chart_of_accounts, over the
// store's wire forms. Key order mirrors the reference's dict literals.

// snapString reads one snapshot field as a string (absent/null → ""; the
// reference's falsy read).
func snapString(snap voucher.Snapshot, key string) string {
	raw, ok := snap[key]
	if !ok || len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return ""
	}
	return s
}

// snapOptString renders a nullable string field: nil for absent/null, the
// value otherwise.
func snapOptString(snap voucher.Snapshot, key string) any {
	raw, ok := snap[key]
	if !ok || len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil
	}
	return s
}

// snapRaw passes a snapshot field through verbatim (lists and dicts whose
// inner shape the view does not interpret: lines, evidence_uris,
// proposal_json decode).
func snapRaw(snap voucher.Snapshot, key string) any {
	raw, ok := snap[key]
	if !ok || len(raw) == 0 {
		return nil
	}
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return nil
	}
	return v
}

// snapInt reads one numeric snapshot field as an integer (block_index).
func snapInt(snap voucher.Snapshot, key string) any {
	raw, ok := snap[key]
	if !ok || len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(raw, &n); err != nil {
		return nil
	}
	return n
}

// Summarise mirrors vouchers.summarise: the list-row view of one journal
// dict.
func Summarise(snap voucher.Snapshot) (*Obj, error) {
	lines, _ := snapRaw(snap, "lines").([]any)
	memo := snapString(snap, "memo")
	if memo == "" && len(lines) > 0 {
		if first, ok := lines[0].(map[string]any); ok {
			if m, ok := first["memo"].(string); ok {
				memo = m
			}
		}
	}
	evidence, _ := snapRaw(snap, "evidence_uris").([]any)
	return NewObj(
		"journal_id", snapOptString(snap, "journal_id"),
		"revision", snapInt(snap, "revision"),
		"voucher_no", snapOptString(snap, "voucher_no"),
		"entity_code", snapOptString(snap, "entity_code"),
		"period", snapOptString(snap, "period"),
		"accounting_date", snapOptString(snap, "accounting_date"),
		"currency", snapOptString(snap, "currency"),
		"status", snapOptString(snap, "status"),
		"source_module", snapOptString(snap, "source_module"),
		"memo", memo,
		"total_debit", snapOptString(snap, "total_debit"),
		"total_credit", snapOptString(snap, "total_credit"),
		"line_count", len(lines),
		"attachment_count", len(evidence),
		"created_by_principal_key", snapOptString(snap, "created_by_principal_key"),
		"approved_by_principal_key", snapOptString(snap, "approved_by_principal_key"),
		"submitted_at", snapOptString(snap, "submitted_at"),
		"posted_at", snapOptString(snap, "posted_at"),
		"reject_reason", snapOptString(snap, "reject_reason"),
		"entry_hash", snapOptString(snap, "entry_hash"),
		"prev_entry_hash", snapOptString(snap, "prev_entry_hash"),
		"block_index", snapInt(snap, "block_index"),
		"reversal_of_journal_id", snapOptString(snap, "reversal_of_journal_id"),
		"ai_confidence_score", snapOptString(snap, "ai_confidence_score"),
		"ai_reasoning_summary", snapOptString(snap, "ai_reasoning_summary"),
	), nil
}

// AccountDicts mirrors vouchers.chart_of_accounts: the account view derived
// from the legacy trial-balance rows (normal_balance and the control flag
// are derivations, is_active is always true).
func AccountDicts(rows []store.TrialBalanceRow) []*Obj {
	out := make([]*Obj, 0, len(rows))
	for _, r := range rows {
		out = append(out, NewObj(
			"account_code", r.AccountCode,
			"account_name", r.AccountName,
			"account_type", r.AccountType,
			"fs_category", r.FSCategory,
			"statement_ref", r.StatementRef,
			"normal_balance", voucher.NormalBalance(r.AccountType, r.FSCategory),
			"is_control_account", voucher.IsControlFSCategory(r.FSCategory),
			"is_active", true,
		))
	}
	return out
}
