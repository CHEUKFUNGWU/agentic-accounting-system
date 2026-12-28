package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/app"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/ledger"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/localization"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/positions"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/money"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
)

type stringFieldSpec struct {
	key      string
	required bool
	def      string
}

// parseStringModel mirrors a Pydantic model made only of str fields:
// required fields report missing/string_type in declaration order while
// optional fields fall back to their defaults only when absent (an explicit
// null is a string_type error). Unknown inputs are ignored.
func parseStringModel(body map[string]any, specs []stringFieldSpec, input any) (map[string]string, []any) {
	out := map[string]string{}
	var details []any
	for _, spec := range specs {
		v, present := body[spec.key]
		if !present {
			if spec.required {
				details = append(details, validationEntry([]any{"body", spec.key}, "Field required", "missing", input, nil))
				continue
			}
			out[spec.key] = spec.def
			continue
		}
		s, ok := v.(string)
		if !ok {
			details = append(details, validationEntry([]any{"body", spec.key}, "Input should be a valid string", "string_type", v, nil))
			continue
		}
		out[spec.key] = s
	}
	if len(details) > 0 {
		return nil, details
	}
	return out, nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func compactMapJSON(m map[string]any) []byte {
	b, err := json.Marshal(m)
	if err != nil {
		panic("api: compact map JSON: " + err.Error())
	}
	return b
}

// q4 parses a decimal string and applies the reference's four-place
// ROUND_HALF_UP quantization.
func q4(s string) (money.Money, error) {
	m, err := money.Parse(s)
	if err != nil {
		return money.Money{}, err
	}
	return localization.Q4(m)
}

func (s *Server) reportPackMap(ctx context.Context, entity, period string) (any, *apiError) {
	res, err := app.GenerateReport(ctx, s.deps.Store, entity, period)
	if err != nil {
		return nil, errDetail(500, err.Error())
	}
	if res.Status == "ERROR" {
		return nil, errDetail(404, res.Reason)
	}
	return res.Pack, nil
}

func (s *Server) handleReportingAJE(w http.ResponseWriter, r *http.Request) {
	body, _, ae := decodeJSONObject(w, r)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	vals, details := parseStringModel(body, []stringFieldSpec{
		{"entity_code", false, "AU-OPC-01"},
		// The period the adjustment books into, required: the entrance used
		// to book every AJE into 2026-10 (REQ-0037 gap 2, decision E4).
		{"period", true, ""},
		{"accounting_date", false, ""},
		{"debit_account_code", true, ""},
		{"credit_account_code", true, ""},
		{"amount", true, ""},
		{"memo", true, ""},
		{"statement_ref", false, "AP"},
	}, map[string]any(body))
	if len(details) > 0 {
		writeAPIError(w, errValidation(details))
		return
	}
	p := principalFromContext(r.Context())
	if p == nil {
		writeAPIError(w, unauthorized())
		return
	}
	entityCode := vals["entity_code"]
	if apiErr := checkEntity(principalFromContext(r.Context()), entityCode); apiErr != nil {
		writeAPIError(w, apiErr)
		return
	}
	entity, err := s.deps.Store.Entity(r.Context(), entityCode)
	if err != nil {
		if store.KindOf(err) == store.KindEntityNotFound {
			writeDetail(w, 400, "Unknown entity_code: "+entityCode)
			return
		}
		internalServerError(w)
		return
	}
	periodCode := vals["period"]
	span, err := ledger.PeriodBounds(periodCode)
	if err != nil {
		writeDetail(w, 400, ledgerErrorMessage(err))
		return
	}
	// A month-end adjustment lands on the period's last day unless the
	// request names a day inside the period.
	accountingDate := vals["accounting_date"]
	if accountingDate == "" {
		accountingDate = span.End
	}
	if _, err := ledger.ValidatePostingDate(accountingDate, &periodCode); err != nil {
		writeDetail(w, 400, ledgerErrorMessage(err))
		return
	}
	if entity.ReportingStatus == "REVIEWED_AND_LOCKED" {
		writeDetail(w, 400, "PERIOD_CUTOFF_VIOLATION: Cannot post AJE to entity '"+entityCode+"' in REVIEWED_AND_LOCKED status.")
		return
	}
	chart, err := s.deps.Store.Chart(r.Context(), entityCode, true)
	if err != nil {
		internalServerError(w)
		return
	}
	debit := ledger.AccountByCode(chart, vals["debit_account_code"])
	if debit == nil {
		writeDetail(w, 400, "COA_MISSING_ACCOUNT: Debit account '"+vals["debit_account_code"]+"' does not exist.")
		return
	}
	credit := ledger.AccountByCode(chart, vals["credit_account_code"])
	if credit == nil {
		writeDetail(w, 400, "COA_MISSING_ACCOUNT: Credit account '"+vals["credit_account_code"]+"' does not exist.")
		return
	}
	ownerPosition, hasOwner := positions.PositionForAccounts([]string{vals["debit_account_code"], vals["credit_account_code"]})
	makerKey := p.Row.PrincipalKey
	role := roleForPosition(p.Position.PositionID)
	if !strings.HasPrefix(role, "MAKER_") {
		writeDetail(w, 400, "SOD_ROLE_VIOLATION: Principal '"+makerKey+"' is not authorized to create AJE proposals.")
		return
	}
	if hasOwner && p.Position.PositionID != ownerPosition.PositionID {
		writeDetail(w, 400, fmt.Sprintf(
			"ACCOUNT_OUT_OF_SCOPE: 這張調整分錄涉及 %s/%s，屬於 %s（%s）的範圍，不由 %s 編制。",
			vals["debit_account_code"], vals["credit_account_code"],
			ownerPosition.TitleZh, ownerPosition.PositionID, makerKey))
		return
	}
	amt, err := q4(vals["amount"])
	if err != nil {
		writeDetail(w, 400, "Invalid amount: "+err.Error())
		return
	}
	zero, _ := money.Parse("0")
	if amt.Cmp(zero) <= 0 {
		writeDetail(w, 400, "AJE amount must be strictly positive.")
		return
	}
	if vals["debit_account_code"] == vals["credit_account_code"] {
		writeDetail(w, 400, "Debit and credit accounts must differ.")
		return
	}
	// The posting gate's period rule, checked before the proposal is saved:
	// a soft-closed month takes a person's adjustment and refuses an
	// agent's (REQ-0037 gap 3, REQ-0035 review P2-4).
	if !s.assertDraftPostable(w, r.Context(), entityCode, periodCode, accountingDate, p.Row.IsHuman) {
		return
	}
	now := s.deps.now()
	uuid := s.deps.newID()
	ajeID := "AJE-" + strings.ToUpper(strings.ReplaceAll(uuid, "-", ""))[:8]
	ajeRecord := map[string]any{
		"aje_id": ajeID, "entity_code": entityCode,
		"debit_account_code":  vals["debit_account_code"],
		"credit_account_code": vals["credit_account_code"],
		"amount":              amt.String(), "statement_ref": vals["statement_ref"],
		"memo": vals["memo"], "created_by": p.Row.DisplayName,
		"maker_principal_key": makerKey,
		"owner_position": func() any {
			if hasOwner {
				return ownerPosition.PositionID
			}
			return nil
		}(),
		"created_at": pyISO(now),
	}
	journalID := s.deps.newID()
	lines := []any{
		map[string]any{"line_number": 1, "account_code": vals["debit_account_code"], "account_name": debit.AccountName,
			"debit": amt.String(), "credit": "0.0000", "memo": vals["memo"], "statement_ref": vals["statement_ref"], "counterparty": "", "tax_code": ""},
		map[string]any{"line_number": 2, "account_code": vals["credit_account_code"], "account_name": credit.AccountName,
			"debit": "0.0000", "credit": amt.String(), "memo": vals["memo"], "statement_ref": vals["statement_ref"], "counterparty": "", "tax_code": ""},
	}
	evidence := []any{map[string]any{
		"kind": "statement_reference", "name": vals["statement_ref"], "stored_name": vals["statement_ref"],
		"mime": "application/vnd.agentic-accounting.statement-schedule", "size": 0, "sha256": "",
		"uploaded_by": makerKey, "uploaded_at": pyISO(now),
	}}
	entry := map[string]json.RawMessage{
		"journal_id": rawJSONV(journalID), "entity_code": rawJSONV(entityCode),
		"period": rawJSONV(periodCode), "accounting_date": rawJSONV(accountingDate),
		"currency": rawJSONV(entity.Currency), "status": rawJSONV("PENDING_CHECKER"),
		"source_module": rawJSONV("AJE"), "entry_layer": rawJSONV("AJE_MONTH_END"),
		"basis": rawJSONV("JUDGEMENT"), "memo": rawJSONV(vals["memo"]),
		"total_debit": rawJSONV(amt.String()), "total_credit": rawJSONV(amt.String()),
		"lines": rawJSONV(lines), "evidence_uris": rawJSONV(evidence),
		"created_by_principal_key":  rawJSONV(makerKey),
		"created_by_principal_id":   rawJSONV(p.Row.PrincipalID),
		"approved_by_principal_key": nil, "approved_by_principal_id": nil,
		"ai_confidence_score":  rawJSONV("1.0000"),
		"ai_reasoning_summary": rawJSONV("Month-end adjusting entry (" + vals["statement_ref"] + "). Awaiting review."),
	}
	outcome := map[string]any{
		"status": "AJE_PENDING_REVIEW", "aje": ajeRecord, "journal_id": journalID,
		"voucher_no": nil, "entry_layer": "AJE_MONTH_END",
		"note": "調整分錄現在是一張憑證，需要複核後才會進到調整分錄欄位並反映在報表。",
	}
	payloadHash := sha256Hex(compactMapJSON(map[string]any{
		"entity_code": entityCode, "period": periodCode, "accounting_date": accountingDate,
		"debit_account_code":  vals["debit_account_code"],
		"credit_account_code": vals["credit_account_code"], "amount": vals["amount"],
		"memo": vals["memo"], "statement_ref": vals["statement_ref"],
	}))
	event := store.OutboxEvent{
		EventID: s.deps.newID(), EventType: "adjustment.proposed", EntityCode: entityCode,
		AggregateID: ajeID, Payload: compactMapJSON(ajeRecord), CreatedAt: pyISO(now),
	}
	res, err := s.deps.Store.ProposeAJE(r.Context(), store.ProposeAJECommand{
		ReceiptKey: s.receiptFor(r, makerKey, entityCode),
		Entry:      entry, LogRow: compactMapJSON(ajeRecord), Event: &event,
		Outcome: compactMapJSON(withPayloadHash(outcome, payloadHash)), At: pyISO(now),
	})
	if err != nil {
		storeErrorResponse(w, err)
		return
	}
	var storedOutcome map[string]any
	if err := json.Unmarshal(res.Outcome, &storedOutcome); err != nil {
		internalServerError(w)
		return
	}
	if ae := checkReplay(res.Replayed, storedOutcome, payloadHash); ae != nil {
		writeAPIError(w, ae)
		return
	}
	resp := map[string]any{"aje_result": storedOutcome}
	if p.Position.ReadAllAccounts {
		// The pack of the period the adjustment books into.
		pack, ae := s.reportPackMap(r.Context(), entityCode, periodCode)
		if ae != nil {
			writeAPIError(w, ae)
			return
		}
		resp["reporting_pack"] = pack
	}
	writeJSON(w, 200, resp)
}

func wholePercentString(m money.Money) string {
	f, err := money.Parse(m.String())
	if err != nil {
		return "0"
	}
	// Python's f"{biz_pct * 100:.0f}%" on the fixture percentages.
	bits := f.String()
	var neg bool
	if strings.HasPrefix(bits, "-") {
		neg = true
		bits = bits[1:]
	}
	parts := strings.SplitN(bits, ".", 2)
	whole := parts[0]
	frac := ""
	if len(parts) == 2 {
		frac = parts[1]
	}
	for len(frac) < 4 {
		frac += "0"
	}
	first := frac[0] - '0'
	restNonZero := strings.Trim(frac[1:], "0") != ""
	out := whole
	if first > '5' || (first == '5' && restNonZero) {
		out = addOneDecimalString(whole)
	} else if first == '5' && !restNonZero {
		// round half to even
		last := whole[len(whole)-1]
		if (last-'0')%2 == 1 {
			out = addOneDecimalString(whole)
		}
	}
	if neg && out != "0" {
		out = "-" + out
	}
	return out
}

func addOneDecimalString(s string) string {
	b := []byte(s)
	for i := len(b) - 1; i >= 0; i-- {
		if b[i] < '9' {
			b[i]++
			return string(b)
		}
		b[i] = '0'
	}
	return "1" + string(b)
}

func (s *Server) handlePersonalExpenseSplit(w http.ResponseWriter, r *http.Request) {
	body, _, ae := decodeJSONObject(w, r)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	vals, details := parseStringModel(body, []stringFieldSpec{
		{"entity_code", false, "AU-OPC-01"},
		{"expense_description", false, "Founder Home Office Fibre, Mobile & AI Cloud Workstation"},
		{"gross_amount_paid", false, "2200.0000"},
		{"tax_rate", false, "0.10"},
		{"business_use_pct", false, "0.70"},
		// No default evidence: the reference defaulted to a sample URI, so a
		// request with no receipt passed the evidence rule (REQ-0035 review
		// P2-10).
		{"evidence_uri", false, ""},
	}, map[string]any(body))
	if len(details) > 0 {
		writeAPIError(w, errValidation(details))
		return
	}
	p := principalFromContext(r.Context())
	if p == nil {
		writeAPIError(w, unauthorized())
		return
	}
	entityCode := vals["entity_code"]
	if apiErr := checkEntity(principalFromContext(r.Context()), entityCode); apiErr != nil {
		writeAPIError(w, apiErr)
		return
	}
	makerKey := p.Row.PrincipalKey
	role := roleForPosition(p.Position.PositionID)
	if !strings.HasPrefix(role, "MAKER_") {
		writeDetail(w, 400, "INVALID_MAKER_ROLE: SOD_ROLE_VIOLATION: Principal '"+p.Row.DisplayName+"' with role '"+role+"' cannot create proposals.")
		return
	}
	entity, err := s.deps.Store.Entity(r.Context(), entityCode)
	if err != nil {
		if store.KindOf(err) == store.KindEntityNotFound {
			writeDetail(w, 400, "Unknown entity_code: "+entityCode)
			return
		}
		internalServerError(w)
		return
	}
	if entity.ReportingStatus == "REVIEWED_AND_LOCKED" {
		writeDetail(w, 400, "PERIOD_CUTOFF_VIOLATION: Cannot propose expenses for entity '"+entityCode+"' in REVIEWED_AND_LOCKED status.")
		return
	}
	gross, err := q4(vals["gross_amount_paid"])
	if err != nil {
		writeDetail(w, 400, "Invalid gross_amount_paid: "+err.Error())
		return
	}
	zero, _ := money.Parse("0")
	if gross.Cmp(zero) <= 0 {
		writeDetail(w, 400, "Gross amount paid must be greater than 0.0000")
		return
	}
	bizPct, err := money.Parse(vals["business_use_pct"])
	if err != nil {
		writeDetail(w, 400, "Invalid business_use_pct: "+err.Error())
		return
	}
	one, _ := money.Parse("1")
	if bizPct.Cmp(zero) < 0 || bizPct.Cmp(one) > 0 {
		writeDetail(w, 400, "business_use_pct must be between 0.00 and 1.00 (inclusive)")
		return
	}
	rate, err := money.Parse(vals["tax_rate"])
	if err != nil {
		writeDetail(w, 400, "Invalid tax_rate: "+err.Error())
		return
	}
	half, _ := money.Parse("0.5")
	if rate.Cmp(zero) < 0 || rate.Cmp(half) > 0 {
		writeDetail(w, 400, "tax_rate must be between 0.00 and 0.50")
		return
	}
	if vals["evidence_uri"] == "" {
		writeDetail(w, 400, "EVIDENCE_REQUIRED_VIOLATION: Every agentic journal proposal must include at least one immutable evidence URI.")
		return
	}
	// The evidence must be a document uploaded to this entity, not free
	// text (REQ-0035 review P2-10).
	if doc, err := s.deps.Store.Document(r.Context(), vals["evidence_uri"]); err != nil ||
		doc.EntityCode != entityCode || strings.HasPrefix(doc.Status, "VOID") {
		writeDetail(w, 400, "EVIDENCE_NOT_FOUND: evidence_uri must name a document uploaded to "+entityCode+".")
		return
	}
	onePointZero, _ := money.Parse("1.0000")
	divisor := onePointZero.Add(rate)
	quotient, err := gross.Div(divisor)
	if err != nil {
		internalServerError(w)
		return
	}
	totalNet, err := localization.Q4(quotient)
	if err != nil {
		internalServerError(w)
		return
	}
	totalTax, err := localization.Q4(gross.Sub(totalNet))
	if err != nil {
		internalServerError(w)
		return
	}
	bizExpense, err := localization.Q4(totalNet.Mul(bizPct))
	if err != nil {
		internalServerError(w)
		return
	}
	bizRecoverable, err := localization.Q4(totalTax.Mul(bizPct))
	if err != nil {
		internalServerError(w)
		return
	}
	personal, err := localization.Q4(gross.Sub(bizExpense).Sub(bizRecoverable))
	if err != nil {
		internalServerError(w)
		return
	}
	chart, err := s.deps.Store.Chart(r.Context(), entityCode, true)
	if err != nil {
		internalServerError(w)
		return
	}
	for _, acc := range []string{"1110", "6100", "1420", "2190"} {
		if ledger.AccountByCode(chart, acc) == nil {
			writeDetail(w, 400, "COA_MISSING_ACCOUNT: Account '"+acc+"' does not exist in entity CoA.")
			return
		}
	}
	var rawLines []map[string]any
	lineNo := 1
	pctText := wholePercentString(bizPct.Mul(oneHundred())) + "%"
	if bizExpense.Cmp(zero) > 0 {
		rawLines = append(rawLines, map[string]any{"line_number": lineNo, "account_code": "6100", "debit": bizExpense.String(), "credit": "0.0000", "memo": "Business portion (" + pctText + ")"})
		lineNo++
	}
	if bizRecoverable.Cmp(zero) > 0 {
		rawLines = append(rawLines, map[string]any{"line_number": lineNo, "account_code": "1420", "debit": bizRecoverable.String(), "credit": "0.0000", "memo": "Recoverable Input GST/VAT"})
		lineNo++
	}
	if personal.Cmp(zero) > 0 {
		rawLines = append(rawLines, map[string]any{"line_number": lineNo, "account_code": "2190", "debit": personal.String(), "credit": "0.0000", "memo": "Personal portion routed to Director Loan / Drawings [DD]"})
		lineNo++
	}
	rawLines = append(rawLines, map[string]any{"line_number": lineNo, "account_code": "1110", "debit": "0.0000", "credit": gross.String(), "memo": "Paid from Business Bank Account"})
	proposed := make([]positions.ProposedLine, 0, len(rawLines))
	for _, l := range rawLines {
		code, _ := l["account_code"].(string)
		dr, _ := money.Parse(fmt.Sprint(l["debit"]))
		cr, _ := money.Parse(fmt.Sprint(l["credit"]))
		proposed = append(proposed, positions.ProposedLine{
			LineNumber: l["line_number"].(int), AccountCode: code,
			IsControlAccount: code == "1110" || code == "1210" || code == "2110",
			TxDebit:          dr, TxCredit: cr, FuncDebit: dr, FuncCredit: cr,
			Memo: fmt.Sprint(l["memo"]),
		})
	}
	// Every line must sit in what the caller may write through the split
	// (REQ-0035 review P2-10, SRC-0033): the payables accountant's scope plus
	// 2190 and 1110 for this entry, or a position whose scope covers all.
	splitCodes := make([]string, 0, len(proposed))
	for _, l := range proposed {
		splitCodes = append(splitCodes, l.AccountCode)
	}
	if outside := positions.ExpenseSplitOutOfScope(p.Position, splitCodes); len(outside) > 0 {
		writeDetail(w, 403, "ACCOUNT_OUT_OF_SCOPE: "+strings.Join(outside, ", ")+" is outside "+p.Position.PositionID+"'s scope for the expense split.")
		return
	}
	maker, ae := s.makerIdentity(r.Context(), p)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	confidence, _ := money.Parse("0.9700")
	if err := positions.ValidateProposalSubmission(maker, "EXPENSE_SPLIT", positions.PeriodOpen,
		proposed, []string{vals["evidence_uri"]}, confidence); err != nil {
		writeDetail(w, 400, err.Error())
		return
	}
	now := s.deps.now()
	accountingDate := formatISODate(now)
	periodCode, err := ledger.ValidatePostingDate(accountingDate, nil)
	if err != nil {
		writeDetail(w, 400, ledgerErrorMessage(err))
		return
	}
	periods, err := s.deps.Store.Periods(r.Context(), entityCode)
	if err != nil {
		internalServerError(w)
		return
	}
	if _, err := ledger.AssertWritable(entityCode, periodCode, &accountingDate, periods); err != nil {
		writeDetail(w, 400, ledgerErrorMessage(err))
		return
	}
	journalID := s.deps.newID()
	splitEntry := map[string]any{
		"journal_id": journalID, "entity_code": entityCode,
		"description": vals["expense_description"], "gross_amount": gross.String(),
		"business_use_pct": pctText, "business_expense_debit": bizExpense.String(),
		"recoverable_tax_debit": bizRecoverable.String(), "personal_amount": personal.String(),
		"evidence_uri": vals["evidence_uri"], "created_by": p.Row.DisplayName,
	}
	reasoning := "Mixed Expense Apportionment (" + pctText + " Business): " + vals["expense_description"] +
		". Personal portion (" + entity.Currency + " " + personal.String() + ") routed to DD (Director Loan / Owner Drawings)."
	warning := "Personal split of " + entity.Currency + " " + personal.String() + " charged to DD (2190)."
	baseJournal := map[string]any{
		"journal_id": journalID, "entity_code": entityCode,
		"book_scope": "PRIMARY_STANDALONE", "source_module": "EXPENSE_SPLIT",
		"status": "PENDING_CHECKER", "accounting_date": accountingDate,
		"period": periodCode, "currency": entity.Currency,
		"total_debit": gross.String(), "total_credit": gross.String(),
		"created_by_principal_key": makerKey, "created_by_principal_id": p.Row.PrincipalID,
		"approved_by_principal_key": nil, "approved_by_principal_id": nil,
		"ai_confidence_score": "0.9700", "ai_reasoning_summary": reasoning,
		"evidence_uris":          []any{vals["evidence_uri"]},
		"compliance_warnings":    []any{warning},
		"statutory_return_boxes": map[string]any{"RECOVERABLE_INPUT_TAX": bizRecoverable.String()},
		"lines":                  rawLines,
	}
	outJournal := make(map[string]any, len(baseJournal)+1)
	for k, v := range baseJournal {
		outJournal[k] = v
	}
	outJournal["revision"] = int64(0)
	entry := map[string]json.RawMessage{}
	for k, v := range baseJournal {
		if k == "book_scope" || k == "compliance_warnings" || k == "statutory_return_boxes" {
			continue
		}
		entry[k] = rawJSONV(v)
	}
	outcome := map[string]any{
		"status": "PROPOSED_AWAITING_REVIEW", "journal_id": journalID,
		"split_entry": splitEntry, "journal": outJournal,
	}
	payloadHash := sha256Hex(compactMapJSON(map[string]any{
		"entity_code": entityCode, "expense_description": vals["expense_description"],
		"gross_amount_paid": vals["gross_amount_paid"], "tax_rate": vals["tax_rate"],
		"business_use_pct": vals["business_use_pct"], "evidence_uri": vals["evidence_uri"],
	}))
	event := store.OutboxEvent{
		EventID: s.deps.newID(), EventType: "adjustment.personal_split_proposed", EntityCode: entityCode,
		AggregateID: journalID, Payload: compactMapJSON(splitEntry), CreatedAt: pyISO(now),
	}
	res, err := s.deps.Store.ProposePersonalSplit(r.Context(), store.ProposePersonalSplitCommand{
		ReceiptKey: s.receiptFor(r, makerKey, entityCode),
		Entry:      entry, LogRow: compactMapJSON(splitEntry), Event: &event,
		Outcome: compactMapJSON(withPayloadHash(outcome, payloadHash)), At: pyISO(now),
	})
	if err != nil {
		storeErrorResponse(w, err)
		return
	}
	var storedOutcome map[string]any
	if err := json.Unmarshal(res.Outcome, &storedOutcome); err != nil {
		internalServerError(w)
		return
	}
	if ae := checkReplay(res.Replayed, storedOutcome, payloadHash); ae != nil {
		writeAPIError(w, ae)
		return
	}
	resp := map[string]any{"maker_result": storedOutcome}
	if p.Position.ReadAllAccounts {
		// The pack of the split's own period, which a replay reads from the
		// stored journal (REQ-0037 decision E3).
		splitPeriod := periodCode
		if j, ok := storedOutcome["journal"].(map[string]any); ok {
			if stored, ok := j["period"].(string); ok && stored != "" {
				splitPeriod = stored
			}
		}
		pack, ae := s.reportPackMap(r.Context(), entityCode, splitPeriod)
		if ae != nil {
			writeAPIError(w, ae)
			return
		}
		resp["reporting_pack"] = pack
	}
	writeJSON(w, 200, resp)
}

func oneHundred() money.Money {
	m, _ := money.Parse("100")
	return m
}
