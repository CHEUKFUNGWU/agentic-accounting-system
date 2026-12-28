package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/app"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/ledger"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/positions"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/voucher"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/money"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/mcpserver"
)

func (s *Server) handleListVouchers(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	entity := q.Get("entity_code")
	status := q.Get("status")
	period := q.Get("period")
	journals, err := s.deps.Store.Journals(r.Context(), store.JournalsQuery{EntityCode: entity, Status: status})
	if err != nil {
		internalServerError(w)
		return
	}
	if period != "" {
		filtered := journals[:0]
		for _, j := range journals {
			if snapStr(j, "period") == period {
				filtered = append(filtered, j)
			}
		}
		journals = filtered
	}
	sort.SliceStable(journals, func(i, j int) bool {
		di, dj := snapStr(journals[i], "accounting_date"), snapStr(journals[j], "accounting_date")
		if di != dj {
			return di < dj
		}
		return snapStr(journals[i], "voucher_no") < snapStr(journals[j], "voucher_no")
	})
	counts := map[string]int{}
	vouchers := make([]any, 0, len(journals))
	for _, j := range journals {
		st := snapStr(j, "status")
		if st == "" {
			st = "UNKNOWN"
		}
		counts[st]++
		row, err := mcpserver.Summarise(j)
		if err != nil {
			internalServerError(w)
			return
		}
		vouchers = append(vouchers, row)
	}
	writeJSON(w, http.StatusOK, map[string]any{"vouchers": vouchers, "counts": counts})
}

func (s *Server) voucherDetailMap(ctx context.Context, j map[string]json.RawMessage) (map[string]any, error) {
	row, err := mcpserver.Summarise(j)
	if err != nil {
		return nil, err
	}
	raw, _ := json.Marshal(row)
	var out map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return nil, err
	}
	out["lines"] = snapshotValue(j, "lines")
	out["evidence_uris"] = snapshotValue(j, "evidence_uris")
	createdKey := snapStr(j, "created_by_principal_key")
	approvedKey := snapStr(j, "approved_by_principal_key")
	out["created_by_agent_name"] = s.displayNameOrKey(ctx, createdKey)
	if approvedKey != "" {
		if name, ok := s.principalDisplayName(ctx, approvedKey); ok {
			out["approved_by_agent_name"] = name
		} else {
			out["approved_by_agent_name"] = nil
		}
	} else {
		out["approved_by_agent_name"] = nil
	}
	return out, nil
}

func (s *Server) principalDisplayName(ctx context.Context, key string) (string, bool) {
	for _, p := range catalogPrincipalsCached {
		if p.PrincipalKey == key {
			return p.DisplayName, true
		}
	}
	p, err := s.deps.Store.PrincipalByKey(ctx, key)
	if err != nil {
		return "", false
	}
	return p.DisplayName, true
}

func (s *Server) displayNameOrKey(ctx context.Context, key string) any {
	if key == "" {
		return nil
	}
	if name, ok := s.principalDisplayName(ctx, key); ok {
		return name
	}
	return key
}

func (s *Server) loadVoucher(r *http.Request) (map[string]json.RawMessage, *apiError) {
	id := chi.URLParam(r, "journalID")
	snap, err := s.deps.Store.Journal(r.Context(), id)
	if err != nil {
		if store.KindOf(err) == store.KindVoucherNotFound {
			return nil, errDetail(http.StatusNotFound, "VOUCHER_NOT_FOUND: '"+id+"'")
		}
		return nil, errDetail(http.StatusInternalServerError, err.Error())
	}
	return snap, nil
}

func (s *Server) handleGetVoucher(w http.ResponseWriter, r *http.Request) {
	snap, ae := s.loadVoucher(r)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	detail, err := s.voucherDetailMap(r.Context(), snap)
	if err != nil {
		internalServerError(w)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"voucher": detail})
}

// ---------------------------------------------------------------------------
// Voucher create / update / lifecycle
// ---------------------------------------------------------------------------

func validateVoucherCreateBody(body map[string]any, raw map[string]json.RawMessage, today string) (map[string]string, []rawLineReq, *apiError) {
	defaults := map[string]string{
		"entity_code": "AU-OPC-01", "period": "2026-10", "accounting_date": today,
		"memo": "", "source_module": "GL_MANUAL", "ai_confidence_score": "1.0000",
		"ai_reasoning_summary": "",
	}
	order := []string{"entity_code", "period", "accounting_date", "memo", "source_module", "lines", "ai_confidence_score", "ai_reasoning_summary"}
	known := map[string]bool{"lines": true}
	for _, k := range order {
		if k != "lines" {
			known[k] = true
		}
	}
	vals := map[string]string{}
	var details []any
	for _, key := range order {
		if key == "lines" {
			continue
		}
		v, present := body[key]
		if !present || v == nil {
			if present && v == nil {
				details = append(details, validationEntry([]any{"body", key}, "Input should be a valid string", "string_type", nil, nil))
			} else {
				vals[key] = defaults[key]
			}
			continue
		}
		str, ok := v.(string)
		if !ok {
			details = append(details, validationEntry([]any{"body", key}, "Input should be a valid string", "string_type", v, nil))
			continue
		}
		vals[key] = str
	}
	var reqs []rawLineReq
	if v, present := body["lines"]; present && v != nil {
		var errs []any
		reqs, errs = validateLineItems(v, []any{"body", "lines"})
		details = append(details, errs...)
	} else if present && v == nil {
		details = append(details, validationEntry([]any{"body", "lines"}, "Input should be a valid list", "list_type", nil, nil))
	}
	for key := range raw {
		if !known[key] {
			details = append(details, validationEntry([]any{"body", key}, "Extra inputs are not permitted", "extra_forbidden", body[key], nil))
		}
	}
	if len(details) > 0 {
		return nil, nil, errValidation(details)
	}
	return vals, reqs, nil
}

func (s *Server) handleCreateVoucher(w http.ResponseWriter, r *http.Request) {
	body, raw, ae := decodeJSONObject(w, r)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	today := formatISODate(s.deps.now())
	vals, lineReqs, ae := validateVoucherCreateBody(body, raw, today)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	p := principalFromContext(r.Context())
	maker, ae := s.makerIdentity(r.Context(), p)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	if !strings.HasPrefix(string(maker.Role), "MAKER_") {
		writeDetail(w, 400, "SOD_ROLE_VIOLATION: '"+maker.AgentName+"' ("+string(maker.Role)+") 不能製單。")
		return
	}
	entityCode, period := vals["entity_code"], vals["period"]
	if apiErr := checkEntity(principalFromContext(r.Context()), entityCode); apiErr != nil {
		writeAPIError(w, apiErr)
		return
	}
	accountingDate := vals["accounting_date"]
	if _, err := ledger.ValidatePostingDate(accountingDate, &period); err != nil {
		writeDetail(w, 400, ledgerErrorMessage(err))
		return
	}
	// A REST draft is an operational entry, so a soft-closed month refuses it
	// whoever prepares it, as the posting gate would.
	if !s.assertDraftPostable(w, r.Context(), entityCode, period, accountingDate, false) {
		return
	}
	lines, err := parseVoucherLines(rawLinesFromReqs(lineReqs))
	if err != nil {
		if ae := voucherErrorDetail(err); ae != nil {
			writeAPIError(w, ae)
			return
		}
		internalServerError(w)
		return
	}
	totalDR, totalCR, err := voucher.AssertBalanced(lines)
	if err != nil {
		if ae := voucherErrorDetail(err); ae != nil {
			writeAPIError(w, ae)
			return
		}
		internalServerError(w)
		return
	}
	codes := make([]string, 0, len(lines))
	for _, l := range lines {
		codes = append(codes, l.AccountCode)
	}
	if len(positions.OutOfScope(p.Position, codes)) > 0 {
		writeDetail(w, 403, "ACCOUNT_OUT_OF_SCOPE")
		return
	}
	if ae := s.assertAccountsExist(r.Context(), entityCode, lines); ae != nil {
		writeAPIError(w, ae)
		return
	}
	if ae := fillAccountNames(r.Context(), s, entityCode, lines); ae != nil {
		writeAPIError(w, ae)
		return
	}
	ent, err := s.deps.Store.Entity(r.Context(), entityCode)
	if err != nil {
		if store.KindOf(err) == store.KindEntityNotFound {
			writeDetail(w, 404, "ENTITY_NOT_FOUND: '"+entityCode+"'")
			return
		}
		internalServerError(w)
		return
	}
	now := s.deps.now()
	journalID := s.deps.newID()
	entry := map[string]json.RawMessage{
		"journal_id": rawJSONV(journalID), "entity_code": rawJSONV(entityCode),
		"period": rawJSONV(period), "accounting_date": rawJSONV(accountingDate),
		"currency": rawJSONV(ent.Currency), "status": rawJSONV("DRAFT"),
		"source_module": rawJSONV(vals["source_module"]), "memo": rawJSONV(strings.TrimSpace(vals["memo"])),
		"total_debit": rawJSONV(totalDR.String()), "total_credit": rawJSONV(totalCR.String()),
		"lines": rawJSONV(storedLinesToAny(lines)), "evidence_uris": rawJSONV([]any{}),
		"created_by_principal_key": rawJSONV(p.Row.PrincipalKey),
		"created_by_principal_id":  rawJSONV(maker.PrincipalID),
		"ai_confidence_score":      rawJSONV(vals["ai_confidence_score"]),
		"ai_reasoning_summary":     rawJSONV(vals["ai_reasoning_summary"]),
	}
	payloadHash := sha256Hex(compactMapJSON(body))
	receiptKey := s.receiptFor(r, p.Row.PrincipalKey, entityCode)
	receiptOutcome := compactMapJSON(map[string]any{"journal_id": journalID, payloadHashKey: payloadHash})
	res, err := s.deps.Store.SaveJournal(r.Context(), store.SaveJournalCommand{
		Entry: entry, At: pyISO(now),
		Receipt: &store.SaveReceipt{Key: receiptKey, Outcome: receiptOutcome},
	})
	if err != nil {
		storeErrorResponse(w, err)
		return
	}
	if res.Replayed {
		var out map[string]any
		if err := json.Unmarshal(res.Outcome, &out); err != nil {
			internalServerError(w)
			return
		}
		if ae := checkReplay(true, out, payloadHash); ae != nil {
			writeAPIError(w, ae)
			return
		}
		jid, _ := out["journal_id"].(string)
		snap, err := s.deps.Store.Journal(r.Context(), jid)
		if err != nil {
			internalServerError(w)
			return
		}
		detail, err := s.voucherDetailMap(r.Context(), snap)
		if err != nil {
			internalServerError(w)
			return
		}
		writeJSON(w, 200, map[string]any{"status": "SUCCESS", "voucher": detail})
		return
	}
	snapPutRaw(entry, "revision", res.Revision)
	detail, err := s.voucherDetailMap(r.Context(), entry)
	if err != nil {
		internalServerError(w)
		return
	}
	writeJSON(w, 200, map[string]any{"status": "SUCCESS", "voucher": detail})
}

func rawJSONV(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic("api: raw JSON: " + err.Error())
	}
	return b
}

func storeErrorResponse(w http.ResponseWriter, err error) {
	kind := store.KindOf(err)
	msg := err.Error()
	var se *store.Error
	if errors.As(err, &se) {
		switch {
		case se.Message == se.Kind:
			msg = se.Kind
		case strings.HasPrefix(se.Message, se.Kind+":"):
			msg = se.Message
		default:
			msg = se.Kind + ": " + se.Message
		}
	}
	var ae *apiError
	switch kind {
	case store.KindVoucherNotFound, store.KindDocumentNotFound, store.KindEntityNotFound,
		store.KindAttachmentNotFound, store.KindWorkspaceNotFound:
		status := 404
		if strings.Contains(err.Error(), "Document '") || kind == store.KindDocumentNotFound {
			status = 404
		}
		_ = status
		// caller usually pre-loads; preserve the classified message.
		writeDetail(w, 404, msg)
		return
	case store.KindDocumentAlreadyUsed, store.KindDocumentLinked, store.KindAccountsRequired,
		store.KindAmountRequired, store.KindCOAMissingAccount, store.KindReasonRequired,
		store.KindVoucherCreateConflict, store.KindDocumentHashMismatch, store.KindDocumentHashRequired,
		store.KindDocumentHistoryConflict:
		ae = errDetail(400, msg)
	case "VOUCHER_REVISION_CONFLICT", "VOUCHER_STATE_CONFLICT", "VOUCHER_IMMUTABLE", "REVERSAL_CONFLICT":
		ae = errDetail(409, msg)
	case "PERIOD_LOCKED", "INVALID_PERIOD", "PERIOD_HAS_UNPOSTED_VOUCHERS", "TRIAL_BALANCE_BROKEN",
		"PERIOD_ALREADY_LOCKED", "DAILY_LIMIT":
		ae = errDetail(400, ledgerErrorMessage(err))
	default:
		if i := strings.Index(msg, ": "); i > 0 && strings.ToLower(msg[:i]) == msg[:i] && !strings.Contains(msg[:i], " ") {
			msg = msg[i+2:]
		}
		ae = errDetail(400, msg)
	}
	writeAPIError(w, ae)
}

func validateUpdateBody(body map[string]any, raw map[string]json.RawMessage) (map[string]json.RawMessage, []rawLineReq, *apiError) {
	out := map[string]json.RawMessage{}
	var details []any
	for _, key := range []string{"accounting_date", "memo"} {
		if v, present := body[key]; present && v != nil {
			if _, ok := v.(string); !ok {
				details = append(details, validationEntry([]any{"body", key}, "Input should be a valid string", "string_type", v, nil))
			} else {
				out[key] = raw[key]
			}
		}
	}
	var reqs []rawLineReq
	if v, present := body["lines"]; present && v != nil {
		var errs []any
		reqs, errs = validateLineItems(v, []any{"body", "lines"})
		details = append(details, errs...)
		if len(errs) == 0 {
			out["lines"] = raw["lines"]
		}
	}
	if len(details) > 0 {
		return nil, nil, errValidation(details)
	}
	return out, reqs, nil
}

func (s *Server) handleUpdateVoucher(w http.ResponseWriter, r *http.Request) {
	body, raw, ae := decodeJSONObject(w, r)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	updates, lineReqs, ae := validateUpdateBody(body, raw)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	snap, ae := s.loadVoucher(r)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	p := principalFromContext(r.Context())
	if snapStr(snap, "created_by_principal_key") != p.Row.PrincipalKey {
		writeDetail(w, 403, "NOT_YOUR_VOUCHER")
		return
	}
	status := snapStr(snap, "status")
	if status != "DRAFT" && status != "REJECTED" {
		writeDetail(w, 400, "VOUCHER_IMMUTABLE: 憑證 "+pyVoucherNo(snap)+" 狀態為 "+status+"，過賬後不可修改，請用沖銷分錄更正。")
		return
	}
	date := snapStr(snap, "accounting_date")
	if val, ok := updates["accounting_date"]; ok {
		_ = json.Unmarshal(val, &date)
	}
	period := snapStr(snap, "period")
	var pp *string
	if period != "" {
		pp = &period
	}
	periodCode, err := ledger.ValidatePostingDate(date, pp)
	if err != nil {
		writeDetail(w, 400, ledgerErrorMessage(err))
		return
	}
	_, dateChanges := updates["accounting_date"]
	_, linesChange := updates["lines"]
	if dateChanges || linesChange {
		adjustmentByPerson := p.Row.IsHuman && ledger.IsAdjustingLayer(snapStr(snap, "entry_layer"))
		if !s.assertDraftPostable(w, r.Context(), snapStr(snap, "entity_code"), periodCode, date, adjustmentByPerson) {
			return
		}
	}
	updated := cloneSnap(snap)
	if _, ok := updates["accounting_date"]; ok {
		snapPutRaw(updated, "accounting_date", date)
	}
	if val, ok := updates["memo"]; ok {
		var memo string
		_ = json.Unmarshal(val, &memo)
		snapPutRaw(updated, "memo", strings.TrimSpace(memo))
	}
	if len(lineReqs) > 0 || linesChange {
		lines, err := parseVoucherLines(rawLinesFromReqs(lineReqs))
		if err != nil {
			if ae := voucherErrorDetail(err); ae != nil {
				writeAPIError(w, ae)
				return
			}
			internalServerError(w)
			return
		}
		totalDR, totalCR, err := voucher.AssertBalanced(lines)
		if err != nil {
			if ae := voucherErrorDetail(err); ae != nil {
				writeAPIError(w, ae)
				return
			}
			internalServerError(w)
			return
		}
		entity := snapStr(snap, "entity_code")
		codes := make([]string, 0, len(lines))
		for _, l := range lines {
			codes = append(codes, l.AccountCode)
		}
		if len(positions.OutOfScope(p.Position, codes)) > 0 {
			writeDetail(w, 403, "ACCOUNT_OUT_OF_SCOPE")
			return
		}
		if ae := s.assertAccountsExist(r.Context(), entity, lines); ae != nil {
			writeAPIError(w, ae)
			return
		}
		if ae := fillAccountNames(r.Context(), s, entity, lines); ae != nil {
			writeAPIError(w, ae)
			return
		}
		snapPutRaw(updated, "lines", storedLinesToAny(lines))
		snapPutRaw(updated, "total_debit", totalDR.String())
		snapPutRaw(updated, "total_credit", totalCR.String())
	}
	if status == "REJECTED" {
		snapPutRaw(updated, "status", "DRAFT")
		snapPutRaw(updated, "reject_reason", nil)
	}
	res, err := s.deps.Store.SaveJournal(r.Context(), store.SaveJournalCommand{Entry: updated, At: pyISO(s.deps.now())})
	if err != nil {
		storeErrorResponse(w, err)
		return
	}
	snapPutRaw(updated, "revision", res.Revision)
	detail, err := s.voucherDetailMap(r.Context(), updated)
	if err != nil {
		internalServerError(w)
		return
	}
	writeJSON(w, 200, map[string]any{"status": "SUCCESS", "voucher": detail})
}

func validateActionBody(body map[string]any, raw map[string]json.RawMessage) (string, *apiError) {
	details := []any{}
	reason := ""
	if v, present := body["reason"]; present && v != nil {
		s, ok := v.(string)
		if !ok {
			details = append(details, validationEntry([]any{"body", "reason"}, "Input should be a valid string", "string_type", v, nil))
		} else {
			reason = s
		}
	} else if present && v == nil {
		details = append(details, validationEntry([]any{"body", "reason"}, "Input should be a valid string", "string_type", nil, nil))
	}
	for key := range raw {
		if key != "reason" {
			details = append(details, validationEntry([]any{"body", key}, "Extra inputs are not permitted", "extra_forbidden", body[key], nil))
		}
	}
	if len(details) > 0 {
		return "", errValidation(details)
	}
	return reason, nil
}

func (s *Server) handleSubmitVoucher(w http.ResponseWriter, r *http.Request) {
	body, raw, ae := decodeJSONObject(w, r)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	if _, ae := validateActionBody(body, raw); ae != nil {
		writeAPIError(w, ae)
		return
	}
	snap, ae := s.loadVoucher(r)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	p := principalFromContext(r.Context())
	if snapStr(snap, "created_by_principal_key") != p.Row.PrincipalKey {
		writeDetail(w, 403, "NOT_YOUR_VOUCHER")
		return
	}
	status := snapStr(snap, "status")
	if status != "DRAFT" && status != "REJECTED" {
		writeDetail(w, 400, "INVALID_STATE: 憑證 "+pyVoucherNo(snap)+" 目前狀態為 "+status+"，不可提交。")
		return
	}
	maker, ae := s.makerIdentity(r.Context(), p)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	lines, err := storedLinesFromSnapshot(snap)
	if err != nil {
		internalServerError(w)
		return
	}
	codes := make([]string, 0, len(lines))
	for _, l := range lines {
		codes = append(codes, l.AccountCode)
	}
	if len(positions.OutOfScope(p.Position, codes)) > 0 {
		writeDetail(w, 403, "ACCOUNT_OUT_OF_SCOPE")
		return
	}
	entity := snapStr(snap, "entity_code")
	control, err := s.controlAccounts(r.Context(), entity)
	if err != nil {
		internalServerError(w)
		return
	}
	// A failed entity read refuses the submit instead of treating the
	// entity as unlocked (REQ-0035 review P2-24).
	periodStatus := positions.PeriodOpen
	ent, err := s.deps.Store.Entity(r.Context(), entity)
	if err != nil {
		entityReadFailed(w, err, entity)
		return
	}
	if ent.ReportingStatus == "REVIEWED_AND_LOCKED" {
		periodStatus = positions.PeriodLocked
	}
	evidenceRaw := snap["evidence_uris"]
	var evList []any
	_ = json.Unmarshal(evidenceRaw, &evList)
	evidence := make([]string, 0, len(evList))
	for _, raw := range evList {
		rec, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		kind, _ := rec["kind"].(string)
		sha, _ := rec["sha256"].(string)
		if (kind == "voucher_attachment" || kind == "reversal_of") && sha != "" {
			evidence = append(evidence, "evidence")
		}
	}
	if len(evList) > 0 && len(evidence) == 0 {
		writeDetail(w, 400, "EVIDENCE_REQUIRED_VIOLATION: 提交複核前必須附上至少一張原始單據。")
		return
	}
	// A missing score counts as no confidence, as at review (P1-5).
	confStr := snapStr(snap, "ai_confidence_score")
	if confStr == "" {
		confStr = "0.0000"
	}
	confidence, err := money.Parse(confStr)
	if err != nil {
		internalServerError(w)
		return
	}
	if err := positions.ValidateProposalSubmission(maker, snapStr(snap, "source_module"), periodStatus,
		voucher.ToProposedLines(lines, control), evidence, confidence); err != nil {
		var ie *positions.InvariantError
		if errors.As(err, &ie) {
			writeDetail(w, 400, ie.Error())
			return
		}
		internalServerError(w)
		return
	}
	updated := cloneSnap(snap)
	snapPutRaw(updated, "status", "PENDING_CHECKER")
	now := s.deps.now()
	snapPutRaw(updated, "submitted_at", now.UTC().Format("2006-01-02T15:04:05Z"))
	snapPutRaw(updated, "reject_reason", nil)
	res, err := s.deps.Store.SaveJournal(r.Context(), store.SaveJournalCommand{Entry: updated, At: pyISO(now)})
	if err != nil {
		storeErrorResponse(w, err)
		return
	}
	snapPutRaw(updated, "revision", res.Revision)
	detail, err := s.voucherDetailMap(r.Context(), updated)
	if err != nil {
		internalServerError(w)
		return
	}
	writeJSON(w, 200, map[string]any{"status": "SUCCESS", "voucher": detail})
}

func (s *Server) reviewErrorResponse(w http.ResponseWriter, res app.ReviewResult, fallback string) {
	status := 400
	if res.Conflict {
		status = 409
	} else if res.StatusCode != 0 {
		status = res.StatusCode
	}
	reason := res.Reason
	if reason == "" {
		reason = fallback
	}
	writeDetail(w, status, reason)
}

func (s *Server) newReviewService() *app.ReviewService {
	return &app.ReviewService{Store: s.deps.Store, Now: s.deps.now, NewID: s.deps.newID}
}

func (s *Server) handleApproveVoucher(w http.ResponseWriter, r *http.Request) {
	body, raw, ae := decodeJSONObject(w, r)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	if _, ae := validateActionBody(body, raw); ae != nil {
		writeAPIError(w, ae)
		return
	}
	snap, ae := s.loadVoucher(r)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	p := principalFromContext(r.Context())
	res, err := s.newReviewService().Review(r.Context(), p.Row.PrincipalKey, p.Row.PrincipalID, snapStr(snap, "journal_id"), "APPROVE", "")
	if err != nil {
		internalServerError(w)
		return
	}
	if res.Status == "ERROR" {
		s.reviewErrorResponse(w, res, "APPROVAL_FAILED")
		return
	}
	s.cacheJournal(res.Journal)
	fresh, err := s.deps.Store.Journal(r.Context(), snapStr(snap, "journal_id"))
	if err != nil {
		fresh = res.Journal
	}
	detail, err := s.voucherDetailMap(r.Context(), fresh)
	if err != nil {
		internalServerError(w)
		return
	}
	writeJSON(w, 200, map[string]any{"status": "SUCCESS", "entry_status": res.EntryStatus, "voucher": detail})
}

func (s *Server) handleRejectVoucher(w http.ResponseWriter, r *http.Request) {
	body, raw, ae := decodeJSONObject(w, r)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	reason, ae := validateActionBody(body, raw)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	if strings.TrimSpace(reason) == "" {
		writeDetail(w, 400, "REJECT_REASON_REQUIRED: 駁回必須填寫理由。")
		return
	}
	snap, ae := s.loadVoucher(r)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	p := principalFromContext(r.Context())
	res, err := s.newReviewService().Review(r.Context(), p.Row.PrincipalKey, p.Row.PrincipalID, snapStr(snap, "journal_id"), "REJECT", strings.TrimSpace(reason))
	if err != nil {
		internalServerError(w)
		return
	}
	if res.Status == "ERROR" {
		s.reviewErrorResponse(w, res, "REJECT_FAILED")
		return
	}
	s.cacheJournal(res.Journal)
	detail, err := s.voucherDetailMap(r.Context(), res.Journal)
	if err != nil {
		internalServerError(w)
		return
	}
	writeJSON(w, 200, map[string]any{"status": "SUCCESS", "voucher": detail})
}

func (s *Server) handleVoidVoucher(w http.ResponseWriter, r *http.Request) {
	body, raw, ae := decodeJSONObject(w, r)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	reason, ae := validateActionBody(body, raw)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	trimmed := strings.TrimSpace(reason)
	if trimmed == "" {
		writeDetail(w, 400, "REASON_REQUIRED: 作廢必須填寫理由。")
		return
	}
	snap, ae := s.loadVoucher(r)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	p := principalFromContext(r.Context())
	status := snapStr(snap, "status")
	if status != "DRAFT" && status != "REJECTED" {
		writeDetail(w, 400, "CANNOT_VOID: 只有草稿或已駁回的憑證可以作廢（目前 "+status+"）。已過賬的憑證只能沖銷。")
		return
	}
	if snapStr(snap, "created_by_principal_key") != p.Row.PrincipalKey {
		writeDetail(w, 403, "NOT_YOUR_VOUCHER: 只能作廢自己編制的憑證（這張由 "+snapStr(snap, "created_by_principal_key")+" 編制）。")
		return
	}
	updated := cloneSnap(snap)
	snapPutRaw(updated, "status", "VOID")
	snapPutRaw(updated, "reject_reason", "作廢："+trimmed)
	res, err := s.deps.Store.SaveJournal(r.Context(), store.SaveJournalCommand{Entry: updated, At: pyISO(s.deps.now())})
	if err != nil {
		storeErrorResponse(w, err)
		return
	}
	snapPutRaw(updated, "revision", res.Revision)
	detail, err := s.voucherDetailMap(r.Context(), updated)
	if err != nil {
		internalServerError(w)
		return
	}
	writeJSON(w, 200, map[string]any{"status": "SUCCESS", "voucher": detail})
}

func (s *Server) handleReverseVoucher(w http.ResponseWriter, r *http.Request) {
	body, raw, ae := decodeJSONObject(w, r)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	if _, ae := validateActionBody(body, raw); ae != nil {
		writeAPIError(w, ae)
		return
	}
	snap, ae := s.loadVoucher(r)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	p := principalFromContext(r.Context())
	status := snapStr(snap, "status")
	if status != "POSTED" {
		writeDetail(w, 400, "CANNOT_REVERSE: 只有已過賬憑證可以沖銷（目前 "+status+"）。")
		return
	}
	if snapStr(snap, "reversal_of_journal_id") != "" || snapStr(snap, "source_module") == "REVERSAL" {
		writeDetail(w, 400, "REVERSAL_INVALID: reversing a posted reversal is not supported.")
		return
	}
	maker, ae := s.makerIdentity(r.Context(), p)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	if !strings.HasPrefix(string(maker.Role), "MAKER_") {
		writeDetail(w, 400, "SOD_ROLE_VIOLATION: '"+maker.AgentName+"' 不能製單。")
		return
	}
	origVoucher, err := voucherFromSnapshot(snap)
	if err != nil {
		internalServerError(w)
		return
	}
	entityCode := snapStr(snap, "entity_code")
	rows, err := s.deps.Store.LedgerLines(r.Context(), store.LedgerLinesQuery{EntityCode: entityCode})
	if err != nil {
		internalServerError(w)
		return
	}
	journalRows := make([]voucher.LedgerLine, 0)
	for _, row := range rows {
		if row.JournalID == origVoucher.JournalID {
			journalRows = append(journalRows, row)
		}
	}
	revLines, err := voucher.BuildReversalLines(origVoucher, journalRows, "")
	if err != nil {
		var pe *voucher.PostingError
		if errors.As(err, &pe) {
			writeDetail(w, 400, pe.Error())
			return
		}
		internalServerError(w)
		return
	}
	codes := make([]string, 0, len(revLines))
	for _, l := range revLines {
		codes = append(codes, l.AccountCode)
	}
	if len(positions.OutOfScope(p.Position, codes)) > 0 {
		writeDetail(w, 403, "ACCOUNT_OUT_OF_SCOPE")
		return
	}
	now := s.deps.now()
	accountingDate := formatISODate(now)
	period, err := ledger.ValidatePostingDate(accountingDate, nil)
	if err != nil {
		writeDetail(w, 400, ledgerErrorMessage(err))
		return
	}
	adjustmentByPerson := p.Row.IsHuman && ledger.IsAdjustingLayer(snapStr(snap, "entry_layer"))
	if !s.assertDraftPostable(w, r.Context(), entityCode, period, accountingDate, adjustmentByPerson) {
		return
	}
	origNo := pyVoucherNo(snap)
	entryHash := snapStr(snap, "entry_hash")
	row := map[string]json.RawMessage{
		"journal_id": rawJSONV(s.deps.newID()), "entity_code": rawJSONV(entityCode),
		"period": rawJSONV(period), "accounting_date": rawJSONV(accountingDate),
		"currency": rawJSONV(snapStr(snap, "currency")), "status": rawJSONV("DRAFT"),
		"source_module": rawJSONV("REVERSAL"), "entry_layer": rawJSONV(snapStr(snap, "entry_layer")),
		"memo":        rawJSONV("沖銷憑證 " + origNo),
		"total_debit": snap["total_credit"], "total_credit": snap["total_debit"],
		"lines": rawJSONV(reversalLinesToAny(revLines)),
		"evidence_uris": rawJSONV([]any{map[string]any{
			"kind": "reversal_of", "name": origNo + ".voucher",
			"stored_name": snapStr(snap, "journal_id"),
			"mime":        "application/vnd.agentic-accounting.voucher",
			"size":        0, "sha256": entryHash,
			"uploaded_by": p.Row.PrincipalKey, "uploaded_at": pyISO(now),
		}}),
		"created_by_principal_key": rawJSONV(p.Row.PrincipalKey),
		"created_by_principal_id":  rawJSONV(maker.PrincipalID),
		"reversal_of_journal_id":   rawJSONV(snapStr(snap, "journal_id")),
		"ai_confidence_score":      rawJSONV("1.0000"),
		"ai_reasoning_summary":     rawJSONV(""),
	}
	res, err := s.deps.Store.SaveJournal(r.Context(), store.SaveJournalCommand{Entry: row, At: pyISO(now)})
	if err != nil {
		storeErrorResponse(w, err)
		return
	}
	snapPutRaw(row, "revision", res.Revision)
	detail, err := s.voucherDetailMap(r.Context(), row)
	if err != nil {
		internalServerError(w)
		return
	}
	writeJSON(w, 200, map[string]any{"status": "SUCCESS", "voucher": detail})
}

// ---------------------------------------------------------------------------
// Attachments
// ---------------------------------------------------------------------------

// maxUploadBytes is the per-file limit for attachments and documents
// (15 MiB). The request body is capped at the limit plus multipart overhead
// before it is parsed, so an oversized upload is refused while it streams
// instead of after it has been read in full (REQ-0035 review P2-25).
const (
	maxUploadBytes        = 15 * 1024 * 1024
	maxUploadRequestBytes = maxUploadBytes + 1<<20
)

// limitUpload caps a multipart request's body.
func limitUpload(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadRequestBytes)
}

// uploadTooLarge reports whether a parse or read failed on the body cap.
func uploadTooLarge(err error) bool {
	var tooBig *http.MaxBytesError
	return errors.As(err, &tooBig)
}

func multipartFile(w http.ResponseWriter, r *http.Request, tooLarge string) (content []byte, filename, contentType string, ae *apiError) {
	limitUpload(w, r)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		if uploadTooLarge(err) {
			return nil, "", "", errDetail(http.StatusRequestEntityTooLarge, tooLarge)
		}
		return nil, "", "", errDetail(400, err.Error())
	}
	f, fh, err := r.FormFile("file")
	if err != nil {
		return nil, "", "", errValidation([]any{validationEntry([]any{"body", "file"}, "Field required", "missing", nil, nil)})
	}
	defer f.Close()
	content, err = io.ReadAll(io.LimitReader(f, maxUploadBytes+1))
	if err != nil {
		return nil, "", "", errDetail(400, err.Error())
	}
	return content, fh.Filename, fh.Header.Get("Content-Type"), nil
}

func (s *Server) handleUploadAttachment(w http.ResponseWriter, r *http.Request) {
	// The voucher and its owner are checked before the body is parsed, so
	// a stranger's upload is refused without reading it (review P2-25).
	snap, ae := s.loadVoucher(r)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	p := principalFromContext(r.Context())
	if snapStr(snap, "created_by_principal_key") != p.Row.PrincipalKey {
		writeDetail(w, 403, "NOT_YOUR_VOUCHER")
		return
	}
	status := snapStr(snap, "status")
	if status == "POSTED" || status == "REVERSED" || status == "VOID" {
		writeDetail(w, 400, "VOUCHER_IMMUTABLE: 已過賬憑證不可再附加單據，請以沖銷分錄更正後重開憑證。")
		return
	}
	content, filename, contentType, ae := multipartFile(w, r, "FILE_TOO_LARGE: 單一附件上限 15 MB。")
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	if len(content) == 0 {
		writeDetail(w, 400, "EMPTY_FILE: 檔案是空的。")
		return
	}
	if len(content) > maxUploadBytes {
		writeDetail(w, 413, "FILE_TOO_LARGE: 單一附件上限 15 MB。")
		return
	}
	if filename == "" {
		filename = "attachment"
	}
	record, err := s.saveAttachment(snapStr(snap, "entity_code"), filename, content, contentType, p.Row.PrincipalKey)
	if err != nil {
		writeDetail(w, 400, err.Error())
		return
	}
	evidence := decodeRawArray(snap["evidence_uris"])
	evidence = append(evidence, record)
	updated := cloneSnap(snap)
	snapPutRaw(updated, "evidence_uris", evidence)
	if _, err := s.deps.Store.SaveJournal(r.Context(), store.SaveJournalCommand{Entry: updated, At: pyISO(s.deps.now())}); err != nil {
		storeErrorResponse(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"status": "SUCCESS", "attachment": record, "attachment_count": len(evidence)})
}

func (s *Server) handleDetachAttachment(w http.ResponseWriter, r *http.Request) {
	snap, ae := s.loadVoucher(r)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	p := principalFromContext(r.Context())
	if snapStr(snap, "created_by_principal_key") != p.Row.PrincipalKey {
		writeDetail(w, 403, "NOT_YOUR_VOUCHER")
		return
	}
	status := snapStr(snap, "status")
	if status == "POSTED" || status == "REVERSED" || status == "VOID" {
		writeDetail(w, 400, "VOUCHER_IMMUTABLE: 已過賬憑證的單據不可移除。")
		return
	}
	storedName := chi.URLParam(r, "storedName")
	evidence := decodeRawArray(snap["evidence_uris"])
	kept := make([]any, 0, len(evidence))
	var removed []map[string]any
	for _, raw := range evidence {
		item, _ := raw.(map[string]any)
		if item != nil && item["stored_name"] == storedName {
			removed = append(removed, item)
		} else {
			kept = append(kept, raw)
		}
	}
	if len(removed) > 0 {
		kept = append(kept, map[string]any{
			"kind": "detached_record", "name": removed[0]["name"],
			"stored_name": removed[0]["stored_name"], "mime": "text/plain", "size": 0,
			"sha256": removed[0]["sha256"], "uploaded_by": p.Row.PrincipalKey,
			"uploaded_at": pyISO(s.deps.now()),
		})
	}
	updated := cloneSnap(snap)
	snapPutRaw(updated, "evidence_uris", kept)
	if _, err := s.deps.Store.SaveJournal(r.Context(), store.SaveJournalCommand{Entry: updated, At: pyISO(s.deps.now())}); err != nil {
		storeErrorResponse(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"status": "SUCCESS", "attachment_count": len(kept)})
}

func (s *Server) handleDownloadAttachment(w http.ResponseWriter, r *http.Request) {
	entity := chi.URLParam(r, "entityCode")
	stored := chi.URLParam(r, "storedName")
	path, ok := s.attachmentPath(entity, stored)
	if !ok {
		writeDetail(w, 404, "ATTACHMENT_NOT_FOUND")
		return
	}
	content, err := os.ReadFile(path)
	if err != nil {
		writeDetail(w, 404, "ATTACHMENT_NOT_FOUND")
		return
	}
	writeEvidenceFile(w, path, storedDisplayName(stored), content)
}

// ---------------------------------------------------------------------------
// Legacy journal review endpoint
// ---------------------------------------------------------------------------

func validateJournalReviewBody(body map[string]any, raw map[string]json.RawMessage) (action, reason string, ae *apiError) {
	action, reason = "APPROVE", ""
	details := []any{}
	for _, f := range []struct {
		key string
		dst *string
	}{{"action", &action}, {"rejection_reason", &reason}} {
		if v, present := body[f.key]; present && v != nil {
			s, ok := v.(string)
			if !ok {
				details = append(details, validationEntry([]any{"body", f.key}, "Input should be a valid string", "string_type", v, nil))
			} else {
				*f.dst = s
			}
		} else if present && v == nil {
			details = append(details, validationEntry([]any{"body", f.key}, "Input should be a valid string", "string_type", nil, nil))
		}
	}
	for key := range raw {
		if key != "action" && key != "rejection_reason" {
			details = append(details, validationEntry([]any{"body", key}, "Extra inputs are not permitted", "extra_forbidden", body[key], nil))
		}
	}
	if len(details) > 0 {
		return "", "", errValidation(details)
	}
	return action, reason, nil
}

func (s *Server) handleReviewJournal(w http.ResponseWriter, r *http.Request) {
	body, raw, ae := decodeJSONObject(w, r)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	action, reason, ae := validateJournalReviewBody(body, raw)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	journalID := chi.URLParam(r, "journalID")
	p := principalFromContext(r.Context())
	res, err := s.newReviewService().Review(r.Context(), p.Row.PrincipalKey, p.Row.PrincipalID, journalID, action, reason)
	if err != nil {
		internalServerError(w)
		return
	}
	if res.Status == "ERROR" {
		s.reviewErrorResponse(w, res, "REVIEW_FAILED")
		return
	}
	s.cacheJournal(res.Journal)
	out := map[string]any{
		"status": "SUCCESS", "action": res.Action, "entry_status": res.EntryStatus,
		"journal": snapshotToMap(res.Journal),
	}
	if res.EntryHash != "" {
		out["entry_hash"] = res.EntryHash
	}
	if res.Note != "" {
		out["note"] = res.Note
	}
	writeJSON(w, 200, out)
}

// assertDraftPostable refuses, before a draft is saved, what the posting
// gate would refuse when the draft is approved (REQ-0037 gap 3, SRC-0034):
// an entity whose reporting pack is signed, a month nobody opened, a locked
// period overlapping the date, and a soft-closed month unless the draft is
// an adjustment a person prepared (ledger.AssertPostable, REQ-0035 review
// P2-4). It answers the refusal itself and reports whether the save may go
// on. Posting still rechecks all of this inside its own transaction.
func (s *Server) assertDraftPostable(w http.ResponseWriter, ctx context.Context, entityCode, periodCode, accountingDate string, adjustmentByPerson bool) bool {
	ent, err := s.deps.Store.Entity(ctx, entityCode)
	if err != nil {
		entityReadFailed(w, err, entityCode)
		return false
	}
	if ent.ReportingStatus == "REVIEWED_AND_LOCKED" {
		writeDetail(w, 400, "PERIOD_LOCKED: 該賬套已簽核封存，不可再寫入憑證。")
		return false
	}
	periods, err := s.deps.Store.Periods(ctx, entityCode)
	if err != nil {
		internalServerError(w)
		return false
	}
	if _, err := ledger.AssertPostable(entityCode, periodCode, accountingDate, periods, adjustmentByPerson); err != nil {
		writeDetail(w, 400, ledgerErrorMessage(err))
		return false
	}
	return true
}

// entityReadFailed answers a failed entity read (REQ-0035 review P2-24):
// an unknown entity is the client's error, any other failure the server's.
// Neither lets the write continue as if the entity were unlocked.
func entityReadFailed(w http.ResponseWriter, err error, entityCode string) {
	if store.KindOf(err) == store.KindEntityNotFound {
		writeDetail(w, 404, "ENTITY_NOT_FOUND: '"+entityCode+"'")
		return
	}
	internalServerError(w)
}
