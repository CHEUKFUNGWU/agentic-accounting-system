package mcpserver

// The read tools: identity, scope-bounded reads (BL-07), the reporting
// pack, and the audit/queue views. Each ports one _-prefixed implementation
// of mcp_roles.py function by function; refusals are ToolErrors carrying
// the reference's exact message prefixes.

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/ledger"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/positions"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/reporting"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/voucher"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/money"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
)

// whoami ports _whoami.
func whoami(ctx context.Context, d *Dependencies, args map[string]json.RawMessage) (any, error) {
	sess, err := CurrentSession(ctx)
	if err != nil {
		return nil, err
	}
	p := sess.Position
	reviewsRequiredFrom := any(nil)
	if p.CanPrepare {
		reviewsRequiredFrom = positions.RequiredReviewer(p).PositionID
	}
	scope := append([]string{}, p.AccountScope...)
	sort.Strings(scope)
	return NewObj(
		"position", p.PositionID,
		"title_zh", p.TitleZh,
		"title_en", p.TitleEn,
		"principal_key", sess.PrincipalKey,
		"principal_id", sess.PrincipalID,
		"account_scope", scope,
		"can_prepare", p.CanPrepare,
		"can_review", p.CanReview,
		"cash_custody", p.CashCustody,
		"review_level", p.ReviewLevel,
		"read_all_accounts", p.ReadAllAccounts,
		"mandate_zh", p.MandateZh,
		"mandate_en", p.MandateEn,
		"reviews_required_from", reviewsRequiredFrom,
	), nil
}

// accountMap ports _accounts_by_code: the trial-balance-derived account
// dicts, keyed by code, in the store's account_code order.
func (d *Dependencies) accountMap(ctx context.Context, entityCode string) ([]store.TrialBalanceRow, map[string]*Obj, error) {
	rows, err := d.Store.TrialBalance(ctx, entityCode)
	if err != nil {
		return nil, nil, err
	}
	dicts := AccountDicts(rows)
	byCode := map[string]*Obj{}
	for _, a := range dicts {
		code, _ := a.Get("account_code")
		byCode[code.(string)] = a
	}
	return rows, byCode, nil
}

// list_accounts ports _list_accounts: the position-scoped projection is the
// whole point of the tool (BL-07).
func list_accounts(ctx context.Context, d *Dependencies, args map[string]json.RawMessage) (any, error) {
	sess, err := CurrentSession(ctx)
	if err != nil {
		return nil, err
	}
	entityCode := argString(args, "entity_code", DefaultEntity)
	_, accounts, err := d.accountMap(ctx, entityCode)
	if err != nil {
		return nil, err
	}
	codes := make([]string, 0, len(accounts))
	for code := range accounts {
		codes = append(codes, code)
	}
	visible := positions.VisibleAccounts(sess.Position, codes)
	sort.Strings(visible)
	out := make([]any, 0, len(visible))
	scope := "accounts within your position"
	if sess.Position.ReadAllAccounts {
		scope = "all accounts"
	}
	for _, code := range visible {
		out = append(out, accounts[code])
	}
	return NewObj(
		"scope", scope,
		"accounts", out,
	), nil
}

// get_account_ledger ports _get_account_ledger with the BL-17 fix: the
// account-ledger projection includes a REVERSED original alongside its
// posted reversal, so a reversed entry's two halves net to zero instead of
// the reference's -100. The response shape is the frozen surface's; only
// the included journals differ (the fix). Opening is the legacy trial
// balance's seeded opening position.
func get_account_ledger(ctx context.Context, d *Dependencies, args map[string]json.RawMessage) (any, error) {
	sess, err := CurrentSession(ctx)
	if err != nil {
		return nil, err
	}
	accountCode := argString(args, "account_code", "")
	entityCode := argString(args, "entity_code", DefaultEntity)

	if !positions.InScope(sess.Position, accountCode) && !sess.Position.ReadAllAccounts {
		scope := append([]string{}, sess.Position.AccountScope...)
		sort.Strings(scope)
		shown := strings.Join(scope, ", ")
		if shown == "" {
			shown = "無"
		}
		return nil, toolerrf(CodeAccountOutOfScope, "%s 不在 %s 的負責範圍（%s）。",
			accountCode, sess.Position.TitleZh, shown)
	}

	_, accounts, err := d.accountMap(ctx, entityCode)
	if err != nil {
		return nil, err
	}
	account, ok := accounts[accountCode]
	if !ok {
		// vouchers.account_ledger answers a plain ERROR dict; the tool turns
		// it into the refusal (led["reason"] = "COA_MISSING_ACCOUNT: 'x'").
		return nil, toolerrf(CodeCOAMissingAccount, "'%s'", accountCode)
	}
	normalBalance, _ := account.Get("normal_balance")

	tbRows, err := d.Store.TrialBalance(ctx, entityCode)
	if err != nil {
		return nil, err
	}
	opening := moneyZero()
	for _, r := range tbRows {
		if r.AccountCode == accountCode {
			// The reference fails loud on an unparseable balance
			// (q4(tb_row.opening_balance) raises): a silently-zero opening
			// would render a wrong ledger.
			m, err := money.Parse(r.OpeningBalance)
			if err != nil {
				return nil, err
			}
			opening = m
			break
		}
	}
	debitNature := normalBalance == "DEBIT"
	// Sign convention: positive running balance always means "on the
	// account's normal side" (the reference's comment, verbatim).
	running := opening
	if !debitNature {
		running = opening.Neg()
	}

	journals, err := d.Store.Journals(ctx, store.JournalsQuery{EntityCode: entityCode})
	if err != nil {
		return nil, err
	}
	type posted struct {
		snap voucher.Snapshot
		date string
		idx  int64
	}
	var postedJournals []posted
	for _, j := range journals {
		status := snapString(j, "status")
		// BL-17: a REVERSED original remains a posting of its period.
		if status != "POSTED" && status != "REVERSED" {
			continue
		}
		date := snapString(j, "accounting_date")
		idx := int64(0)
		if raw, ok := j["block_index"]; ok && string(raw) != "null" {
			var n json.Number
			if err := json.Unmarshal(raw, &n); err == nil {
				if v, err := n.Int64(); err == nil {
					idx = v
				}
			}
		}
		postedJournals = append(postedJournals, posted{snap: j, date: date, idx: idx})
	}
	sort.SliceStable(postedJournals, func(i, k int) bool {
		a, b := postedJournals[i], postedJournals[k]
		if a.date != b.date {
			return a.date < b.date
		}
		return a.idx < b.idx
	})

	totalDR, totalCR := moneyZero(), moneyZero()
	movements := []any{}
	side := func(v money.Money) string {
		if v.Cmp(moneyZero()) >= 0 {
			return normalBalance.(string)
		}
		if debitNature {
			return "CREDIT"
		}
		return "DEBIT"
	}
	openingSide := side(opening)
	for _, pj := range postedJournals {
		lines, _ := snapRaw(pj.snap, "lines").([]any)
		for _, raw := range lines {
			line, ok := raw.(map[string]any)
			if !ok || strOf(line["account_code"]) != accountCode {
				continue
			}
			dr, err1 := q4Of(line["debit"])
			cr, err2 := q4Of(line["credit"])
			if err1 != nil {
				return nil, err1
			}
			if err2 != nil {
				return nil, err2
			}
			totalDR = totalDR.Add(dr)
			totalCR = totalCR.Add(cr)
			if debitNature {
				running = running.Add(dr.Sub(cr))
			} else {
				running = running.Add(cr.Sub(dr))
			}
			// The voucher's own memo fills a blank line memo only for a
			// voucher this session may open (REQ-0035 review P3-9).
			memo := strOf(line["memo"])
			if memo == "" && voucherVisible(sess, pj.snap) {
				memo = snapString(pj.snap, "memo")
			}
			movements = append(movements, NewObj(
				"date", pj.date,
				"voucher_no", snapOptString(pj.snap, "voucher_no"),
				"journal_id", snapOptString(pj.snap, "journal_id"),
				"memo", memo,
				"counterparty", strOf(line["counterparty"]),
				"debit", dr.String(),
				"credit", cr.String(),
				"balance", running.String(),
				"balance_side", side(running),
				"entry_hash", snapOptString(pj.snap, "entry_hash"),
			))
		}
	}
	closingSide := side(running)
	return NewObj(
		"status", "SUCCESS",
		"account", account,
		"opening_balance", opening.String(),
		"opening_side", openingSide,
		"total_debit", totalDR.String(),
		"total_credit", totalCR.String(),
		"closing_balance", running.String(),
		"closing_side", closingSide,
		"movements", movements,
	), nil
}

// voucherVisible implements the BL-07 gate: a scoped position (no
// read_all_accounts) sees a voucher only when every account it touches is
// inside the position's prepare scope. A voucher with no lines fails
// closed: only its creator sees it (REQ-0035 review P3-9; its memo and
// evidence still say what it is).
func voucherVisible(sess Session, snap voucher.Snapshot) bool {
	if sess.Position.ReadAllAccounts {
		return true
	}
	lines, _ := snapRaw(snap, "lines").([]any)
	if len(lines) == 0 {
		return snapString(snap, "created_by_principal_key") == sess.PrincipalKey
	}
	codes := make([]string, 0, len(lines))
	for _, raw := range lines {
		if line, ok := raw.(map[string]any); ok {
			codes = append(codes, strOf(line["account_code"]))
		}
	}
	return len(positions.OutOfScope(sess.Position, codes)) == 0
}

// list_vouchers ports _list_vouchers with the BL-07 gate: a scoped
// position's list contains only vouchers it could open.
func list_vouchers(ctx context.Context, d *Dependencies, args map[string]json.RawMessage) (any, error) {
	sess, err := CurrentSession(ctx)
	if err != nil {
		return nil, err
	}
	status := argString(args, "status", "")
	entityCode := argString(args, "entity_code", DefaultEntity)
	journals, err := d.Store.Journals(ctx, store.JournalsQuery{EntityCode: entityCode, Status: status})
	if err != nil {
		return nil, err
	}
	type row struct {
		snap voucher.Snapshot
		date string
		no   string
	}
	rows := make([]row, 0, len(journals))
	for _, j := range journals {
		if !voucherVisible(sess, j) {
			continue // BL-07: out-of-scope vouchers are invisible, not redacted
		}
		rows = append(rows, row{snap: j, date: snapString(j, "accounting_date"), no: snapString(j, "voucher_no")})
	}
	sort.SliceStable(rows, func(i, k int) bool {
		a, b := rows[i], rows[k]
		if a.date != b.date {
			return a.date < b.date
		}
		return a.no < b.no
	})
	out := make([]any, 0, len(rows))
	for _, r := range rows {
		s, err := Summarise(r.snap)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return NewObj("count", len(out), "vouchers", out), nil
}

// get_voucher ports _get_voucher with the BL-07 gate: an out-of-scope
// voucher refuses instead of serving its lines (the audit's leakage
// scenario: an AP clerk reading a bank/equity voucher's details).
func get_voucher(ctx context.Context, d *Dependencies, args map[string]json.RawMessage) (any, error) {
	sess, err := CurrentSession(ctx)
	if err != nil {
		return nil, err
	}
	journalID := argString(args, "journal_id", "")
	snap, err := d.scopedJournal(ctx, journalID)
	if err != nil {
		if store.KindOf(err) == store.KindVoucherNotFound {
			return nil, toolerrf(CodeVoucherNotFound, "'%s'", journalID)
		}
		return nil, err
	}
	if !voucherVisible(sess, snap) {
		return nil, toolerrf(CodeAccountOutOfScope,
			"這張憑證涉及 %s 崗位範圍外的科目，不可讀取。請交對應崗位處理。", sess.Position.TitleZh)
	}
	detail, err := Summarise(snap)
	if err != nil {
		return nil, err
	}
	detail.Set("lines", snapRaw(snap, "lines"))
	detail.Set("evidence_uris", snapRaw(snap, "evidence_uris"))
	detail.Set("review_notes", snapOptString(snap, "review_notes"))
	// proposal_json is stored as a JSON string; the view decodes it to the
	// object the reference serves (null when absent).
	proposalRaw := snapString(snap, "proposal_json")
	var proposal any
	if proposalRaw != "" {
		dec := json.NewDecoder(strings.NewReader(proposalRaw))
		dec.UseNumber()
		if err := dec.Decode(&proposal); err != nil {
			proposal = nil
		}
	}
	detail.Set("proposal", proposal)
	preparerKey := snapString(snap, "created_by_principal_key")
	preparer, hasPreparer := d.positionForPrincipal(ctx, preparerKey)
	preparedBy := any(nil)
	reviewRequiredFrom := any(nil)
	if hasPreparer {
		preparedBy = preparer.PositionID
		reviewRequiredFrom = positions.RequiredReviewer(preparer).PositionID
	}
	detail.Set("prepared_by_position", preparedBy)
	detail.Set("review_required_from", reviewRequiredFrom)
	return detail, nil
}

// get_reporting_pack ports _get_reporting_pack: the three-statement pack
// the P3 port assembles, over the same ledger projection the reference's
// trial_balance_from_ledger derives (chart + lines, opening carried
// forward, adjustment layers split).
func get_reporting_pack(ctx context.Context, d *Dependencies, args map[string]json.RawMessage) (any, error) {
	_, err := CurrentSession(ctx)
	if err != nil {
		return nil, err
	}
	entityCode := argString(args, "entity_code", DefaultEntity)
	period := argString(args, "period", "")
	if period == "" {
		return NewObj("status", "ERROR", "reason",
			fmt.Sprintf("Unknown period: %s", period)), nil
	}
	entity, err := d.Store.Entity(ctx, entityCode)
	if err != nil {
		if store.KindOf(err) == store.KindEntityNotFound {
			// The reference answers {"status": "ERROR", "reason": ...} as a
			// successful tool result here, not a refusal — mirrored.
			return NewObj("status", "ERROR", "reason",
				fmt.Sprintf("Unknown entity_code: %s", entityCode)), nil
		}
		return nil, err
	}
	structure, err := reporting.ParseLegalStructure(entity.EntityStructure)
	if err != nil {
		return nil, err
	}
	chart, err := d.Store.Chart(ctx, entityCode, true)
	if err != nil {
		return nil, err
	}
	lines, err := d.storeLines(ctx, entityCode)
	if err != nil {
		return nil, err
	}
	bounds, err := ledger.PeriodBounds(period)
	if err != nil {
		return nil, err
	}
	rows, err := reporting.WindowRows(chart, lines, bounds.Start, bounds.End)
	if err != nil {
		return nil, err
	}
	pack, err := reporting.GeneratePack(reporting.PackInput{
		EntityCode:      entityCode,
		LegalName:       entity.LegalName,
		Structure:       structure,
		Jurisdiction:    entity.Jurisdiction,
		Standard:        entity.AccountingStandard,
		Currency:        entity.Currency,
		Period:          period,
		ReportingStatus: entity.ReportingStatus,
		Rows:            rows,
		CashFlow:        &reporting.PackCashFlowSource{Chart: chart, Lines: lines, Start: bounds.Start, End: bounds.End},
	})
	if err != nil {
		return nil, err
	}
	return pack, nil
}

// get_pending_reviews ports _get_pending_reviews: the position's queue, in
// may_review order, never including the reviewer's own work. No review
// decision exists here — review_voucher is deliberately not on any surface
// (O2-g); the decision path with the BL-06 single policy and the BL-31
// solo-mode rule is the human REST flow (P5), whose authorizer wraps the
// same positions.MayReview/RequiredReviewer rules.
func get_pending_reviews(ctx context.Context, d *Dependencies, args map[string]json.RawMessage) (any, error) {
	sess, err := CurrentSession(ctx)
	if err != nil {
		return nil, err
	}
	entityCode := argString(args, "entity_code", DefaultEntity)
	journals, err := d.Store.Journals(ctx, store.JournalsQuery{EntityCode: entityCode})
	if err != nil {
		return nil, err
	}
	queue := []any{}
	for _, j := range journals {
		status := snapString(j, "status")
		if status != "PENDING_CHECKER" && status != "AWAITING_CPA" {
			continue
		}
		preparer, ok := d.positionForPrincipal(ctx, snapString(j, "created_by_principal_key"))
		if !ok || !positions.MayReview(sess.Position, preparer) {
			continue
		}
		// A reviewer never sees their own work in the queue.
		if snapString(j, "created_by_principal_id") == sess.PrincipalID {
			continue
		}
		row, err := Summarise(j)
		if err != nil {
			return nil, err
		}
		row.Set("prepared_by_position", preparer.PositionID)
		// A reviewer needs to know how much the proposer was unsure about
		// before opening anything (the reference's comment).
		if proposalRaw := snapString(j, "proposal_json"); proposalRaw != "" {
			var proposal struct {
				Uncertain []any `json:"uncertain"`
			}
			if err := json.Unmarshal([]byte(proposalRaw), &proposal); err == nil {
				row.Set("proposal_uncertain_count", len(proposal.Uncertain))
			} else {
				row.Set("proposal_uncertain_count", nil)
			}
		}
		queue = append(queue, row)
	}
	return NewObj("count", len(queue), "queue", queue), nil
}

// get_agent_activity ports _get_agent_activity: the audit trail rendered
// with decoded params and document hashes.
func get_agent_activity(ctx context.Context, d *Dependencies, args map[string]json.RawMessage) (any, error) {
	_, err := CurrentSession(ctx)
	if err != nil {
		return nil, err
	}
	entityCode := argString(args, "entity_code", DefaultEntity)
	tool := argString(args, "tool", "")
	principalKey := argString(args, "principal_key", "")
	limit := 50
	if raw, ok := args["limit"]; ok && string(raw) != "null" {
		var n json.Number
		if err := json.Unmarshal(raw, &n); err == nil {
			if v, err := n.Int64(); err == nil && v > 0 {
				limit = int(v)
			}
			// One read returns at most maxActivityRows (REQ-0035 review P3-9).
			if limit > maxActivityRows {
				limit = maxActivityRows
			}
		}
	}
	rows, err := d.Store.AuditLogs(ctx, store.AuditQuery{
		EntityCode: entityCode, Tool: tool, PrincipalKey: principalKey, Limit: limit,
	})
	if err != nil {
		return nil, err
	}
	refused := 0
	activity := make([]any, 0, len(rows))
	for _, r := range rows {
		if r.Outcome == "REFUSED" {
			refused++
		}
		activity = append(activity, auditRowView(r))
	}
	return NewObj(
		"count", len(rows),
		"refused_count", refused,
		"activity", activity,
	), nil
}

// auditRowView renders one audit record as the reference's get_audit_logs
// dict: params and document hashes decode to JSON values.
func auditRowView(r store.AuditRecord) *Obj {
	var params any
	if err := json.Unmarshal([]byte(orEmptyBraces(r.ParamsJSON)), &params); err != nil {
		params = map[string]any{}
	}
	var sha256s any
	if err := json.Unmarshal([]byte(orEmptyBrackets(r.DocumentSHA256s)), &sha256s); err != nil {
		sha256s = []any{}
	}
	errCode := any(nil)
	if r.ErrorCode != nil {
		errCode = *r.ErrorCode
	}
	errMessage := any(nil)
	if r.ErrorMessage != nil {
		errMessage = *r.ErrorMessage
	}
	entityCode := any(nil)
	if r.EntityCode != nil {
		entityCode = *r.EntityCode
	}
	journalID := any(nil)
	if r.JournalID != nil {
		journalID = *r.JournalID
	}
	duration := any(nil)
	if r.DurationMs != nil {
		duration = *r.DurationMs
	}
	createdAt := any(nil)
	if r.CreatedAt != "" {
		createdAt = r.CreatedAt
	}
	return NewObj(
		"log_id", r.LogID,
		"position", r.Position,
		"principal_key", r.PrincipalKey,
		"tool", r.Tool,
		"outcome", r.Outcome,
		"error_code", errCode,
		"error_message", errMessage,
		"entity_code", entityCode,
		"journal_id", journalID,
		"params", params,
		"document_sha256s", sha256s,
		"duration_ms", duration,
		"created_at", createdAt,
	)
}

// get_unreviewed_agent_entries ports _get_unreviewed_agent_entries: the
// auditor's first question (the reference's docstring).
func get_unreviewed_agent_entries(ctx context.Context, d *Dependencies, args map[string]json.RawMessage) (any, error) {
	_, err := CurrentSession(ctx)
	if err != nil {
		return nil, err
	}
	entityCode := argString(args, "entity_code", DefaultEntity)
	journals, err := d.Store.Journals(ctx, store.JournalsQuery{EntityCode: entityCode})
	if err != nil {
		return nil, err
	}
	rows := []any{}
	for _, j := range journals {
		status := snapString(j, "status")
		if status != "POSTED" && status != "REVERSED" {
			continue
		}
		preparer, hasPreparer := d.positionForPrincipal(ctx, snapString(j, "created_by_principal_key"))
		reviewer, hasReviewer := d.positionForPrincipal(ctx, snapString(j, "approved_by_principal_key"))
		if (hasPreparer && preparer.IsHuman) || (hasReviewer && reviewer.IsHuman) {
			continue
		}
		basis := snapString(j, "basis")
		preparedBy := any(nil)
		if hasPreparer {
			preparedBy = preparer.PositionID
		} else {
			preparedBy = snapOptString(j, "created_by_principal_key")
		}
		reviewedBy := any(nil)
		if hasReviewer {
			reviewedBy = reviewer.PositionID
		} else {
			reviewedBy = snapOptString(j, "approved_by_principal_key")
		}
		rows = append(rows, NewObj(
			"voucher_no", snapOptString(j, "voucher_no"),
			"journal_id", snapOptString(j, "journal_id"),
			"accounting_date", snapOptString(j, "accounting_date"),
			"basis", snapOptString(j, "basis"),
			"amount", snapOptString(j, "total_debit"),
			"prepared_by_position", preparedBy,
			"reviewed_by_position", reviewedBy,
			"verifiable_by_rule", basis == "TEMPLATE" || basis == "RECURRING" || basis == "MATCHED",
			"requires_human_sampling", basis == "JUDGEMENT" || basis == "EXTRACTED" || basis == "MANUAL",
		))
	}
	needsSampling := 0
	for _, raw := range rows {
		if r := raw.(*Obj); r != nil {
			if v, ok := r.Get("requires_human_sampling"); ok && v.(bool) {
				needsSampling++
			}
		}
	}
	return NewObj(
		"entity_code", entityCode,
		"fully_automated_count", len(rows),
		"needs_sampling_count", needsSampling,
		"entries", rows,
		"note", ("這份清單是「製單與複核都是代理人、過程中沒有真人」的已過賬分錄。" +
			"判定基礎為 TEMPLATE／RECURRING／MATCHED 者屬自動化的正常產出；" +
			"JUDGEMENT／EXTRACTED／MANUAL 者應安排人工抽樣覆核。"),
	), nil
}

// ---------------------------------------------------------------------------
// small value helpers
// ---------------------------------------------------------------------------

// strOf renders a decoded JSON value the way Python str() would for the
// views: strings pass, numbers keep their literal, nil is "".
func strOf(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case json.Number:
		return t.String()
	case bool:
		if t {
			return "true"
		}
		return "false"
	default:
		return ""
	}
}

// q4Of ports q4(raw_line.get(key) or 0): absent/empty is zero, anything
// else must be a decimal value (numbers keep their literal text — never a
// float).
func q4Of(v any) (money.Money, error) {
	s := strOf(v)
	if s == "" {
		return moneyZero(), nil
	}
	m, err := money.Parse(s)
	if err != nil {
		return money.Money{}, err
	}
	return voucher.Q4(m.String())
}

// storeLines adapts the store's persisted rows to the ledger's Line values
// the reporting window reads (money parsed from the stored strings; no
// float ever touches a value).
func (d *Dependencies) storeLines(ctx context.Context, entityCode string) ([]ledger.Line, error) {
	rows, err := d.Store.LedgerLines(ctx, store.LedgerLinesQuery{EntityCode: entityCode})
	if err != nil {
		return nil, err
	}
	out := make([]ledger.Line, 0, len(rows))
	for _, r := range rows {
		line, err := ledgerLineOf(r)
		if err != nil {
			return nil, err
		}
		out = append(out, line)
	}
	return out, nil
}

func ledgerLineOf(r voucher.LedgerLine) (ledger.Line, error) {
	var err error
	line := ledger.Line{
		LineID:           r.LineID,
		JournalID:        r.JournalID,
		EntityCode:       r.EntityCode,
		LineNumber:       int(r.LineNumber),
		AccountCode:      r.AccountCode,
		AccountName:      r.AccountName,
		PeriodCode:       r.PeriodCode,
		EntryLayer:       r.EntryLayer,
		AccountingDate:   r.AccountingDate,
		TxCurrency:       r.TxCurrency,
		ExchangeRate:     r.ExchangeRate,
		CounterpartyID:   r.CounterpartyID,
		CounterpartyName: r.CounterpartyName,
		TaxCodeID:        r.TaxCodeID,
		BusinessUsePct:   r.BusinessUsePct,
		StatementRef:     r.StatementRef,
		Memo:             r.Memo,
	}
	if line.TxDebit, err = money.Parse(r.TxDebit); err != nil {
		return ledger.Line{}, fmt.Errorf("mcpserver: line tx_debit: %w", err)
	}
	if line.TxCredit, err = money.Parse(r.TxCredit); err != nil {
		return ledger.Line{}, fmt.Errorf("mcpserver: line tx_credit: %w", err)
	}
	if line.FuncDebit, err = money.Parse(r.FuncDebit); err != nil {
		return ledger.Line{}, fmt.Errorf("mcpserver: line func_debit: %w", err)
	}
	if line.FuncCredit, err = money.Parse(r.FuncCredit); err != nil {
		return ledger.Line{}, fmt.Errorf("mcpserver: line func_credit: %w", err)
	}
	return line, nil
}

// moneyZero is the Decimal("0") the ledger loops start from.
func moneyZero() money.Money {
	m, err := money.Parse("0")
	if err != nil {
		panic("mcpserver: zero literal is not a decimal: " + err.Error())
	}
	return m
}

func orEmptyBraces(s string) string {
	if s == "" {
		return "{}"
	}
	return s
}

func orEmptyBrackets(s string) string {
	if s == "" {
		return "[]"
	}
	return s
}

// maxActivityRows caps one get_agent_activity read.
const maxActivityRows = 500
