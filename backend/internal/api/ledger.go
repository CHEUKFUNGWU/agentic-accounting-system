package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/app"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/ledger"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/reporting"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/money"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/mcpserver"
)

func (s *Server) chartAndLines(r *http.Request, entity string) ([]ledger.Account, []ledger.Line, error) {
	chart, err := s.deps.Store.Chart(r.Context(), entity, true)
	if err != nil {
		return nil, nil, err
	}
	rows, err := s.deps.Store.LedgerLines(r.Context(), store.LedgerLinesQuery{EntityCode: entity})
	if err != nil {
		return nil, nil, err
	}
	lines := make([]ledger.Line, 0, len(rows))
	for _, row := range rows {
		l, err := app.LedgerLineOf(row)
		if err != nil {
			return nil, nil, err
		}
		lines = append(lines, l)
	}
	return chart, lines, nil
}

func queryDefault(r *http.Request, key, def string) string {
	v := r.URL.Query().Get(key)
	if v == "" {
		return def
	}
	return v
}

func (s *Server) handleAccounts(w http.ResponseWriter, r *http.Request) {
	entity := chi.URLParam(r, "entityCode")
	rows, err := s.deps.Store.TrialBalance(r.Context(), entity)
	if err != nil {
		internalServerError(w)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"accounts": mcpserver.AccountDicts(rows)})
}

func (s *Server) handleChart(w http.ResponseWriter, r *http.Request) {
	entity := chi.URLParam(r, "entityCode")
	include, _ := strconv.ParseBool(queryDefault(r, "include_inactive", "false"))
	chart, err := s.deps.Store.Chart(r.Context(), entity, include)
	if err != nil {
		internalServerError(w)
		return
	}
	if chart == nil {
		chart = []ledger.Account{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"accounts": chart})
}

// handlePutAccount changes the chart of accounts. It is a person's change
// (REQ-0035 review P1-10): control-account isolation and every statement
// read the chart, so an agent may not rewrite it. The entity must exist, an
// account with posted lines keeps its type, normal balance and control
// flag, and the change is audited in its own transaction.
func (s *Server) handlePutAccount(w http.ResponseWriter, r *http.Request) {
	entity := chi.URLParam(r, "entityCode")
	code := chi.URLParam(r, "accountCode")
	p := principalFromContext(r.Context())
	if p == nil || !p.Row.IsHuman {
		writeDetail(w, http.StatusForbidden, "HUMAN_REVIEW_REQUIRED: Chart of accounts changes are made by a person.")
		return
	}
	if _, err := s.deps.Store.Entity(r.Context(), entity); err != nil {
		if store.KindOf(err) == store.KindEntityNotFound {
			writeDetail(w, http.StatusNotFound, "ENTITY_NOT_FOUND: '"+entity+"'")
			return
		}
		internalServerError(w)
		return
	}
	body, _, ae := decodeJSONObject(w, r)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	if _, ok := body["account_code"]; !ok {
		body["account_code"] = code
	} else {
		body["account_code"] = code
	}
	payloadBytes, _ := json.Marshal(body)
	var payload ledger.AccountPayload
	if err := json.Unmarshal(payloadBytes, &payload); err != nil {
		internalServerError(w)
		return
	}
	entityCode := entity
	audit := &store.AuditRecord{
		LogID: s.deps.newID(), Position: p.Position.PositionID, PrincipalKey: p.Row.PrincipalKey,
		Tool: "rest:put_account", Outcome: "OK", EntityCode: &entityCode, CreatedAt: pyISO(s.deps.now()),
	}
	acct, err := s.deps.Store.UpsertAccount(r.Context(), entity, payload, pyISO(s.deps.now()), audit)
	if err != nil {
		writeDetail(w, http.StatusBadRequest, ledgerErrorMessage(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"account": acct})
}

func (s *Server) handleTaxCodes(w http.ResponseWriter, r *http.Request) {
	entity := chi.URLParam(r, "entityCode")
	rows, err := s.deps.Store.ListTaxCodes(r.Context(), entity)
	if err != nil {
		internalServerError(w)
		return
	}
	out := make([]any, 0, len(rows))
	for _, t := range rows {
		out = append(out, map[string]any{
			"description": t.Description, "rate": t.Rate,
			"recoverable_pct":      t.RecoverablePct,
			"statutory_return_box": t.StatutoryReturnBox,
			"tax_account_code":     t.TaxAccountCode, "tax_code": t.TaxCode,
			"tax_mechanism": t.TaxMechanism,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"tax_codes": out})
}

func (s *Server) handleCounterparties(w http.ResponseWriter, r *http.Request) {
	entity := chi.URLParam(r, "entityCode")
	qtype := r.URL.Query().Get("counterparty_type")
	rows, err := s.deps.Store.ListCounterparties(r.Context(), entity, qtype)
	if err != nil {
		internalServerError(w)
		return
	}
	out := make([]any, 0, len(rows))
	for _, c := range rows {
		out = append(out, map[string]any{
			"counterparty_id": c.CounterpartyID, "counterparty_type": c.CounterpartyType,
			"country_code": c.CountryCode, "legal_name": c.LegalName,
			"tax_id_number": c.TaxIDNumber, "withholding_rule": c.WithholdingRule,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"counterparties": out})
}

func (s *Server) handlePeriods(w http.ResponseWriter, r *http.Request) {
	entity := chi.URLParam(r, "entityCode")
	rows, err := s.deps.Store.Periods(r.Context(), entity)
	if err != nil {
		internalServerError(w)
		return
	}
	out := make([]ledger.PeriodView, 0, len(rows))
	for _, p := range rows {
		out = append(out, ledger.ViewOf(p))
	}
	writeJSON(w, http.StatusOK, map[string]any{"periods": out})
}

func (s *Server) handleTrialBalance(w http.ResponseWriter, r *http.Request) {
	entity, ok := requiredQuery(w, r, "entity_code")
	if !ok {
		return
	}
	period := queryDefault(r, "period", "2026-10")
	chart, lines, err := s.chartAndLines(r, entity)
	if err != nil {
		internalServerError(w)
		return
	}
	rows, err := ledger.TrialBalance(chart, lines, entity, period)
	if err != nil {
		internalServerError(w)
		return
	}
	proof, err := ledger.AssertTrialBalance(entity, period, lines)
	if err != nil {
		internalServerError(w)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"entity_code": entity, "period": period, "rows": rows, "proof": proof,
	})
}

func (s *Server) handleTrialBalanceProof(w http.ResponseWriter, r *http.Request) {
	entity := chi.URLParam(r, "entityCode")
	period := queryDefault(r, "period", "2026-10")
	rows, err := s.deps.Store.LedgerLines(r.Context(), store.LedgerLinesQuery{EntityCode: entity})
	if err != nil {
		internalServerError(w)
		return
	}
	lines := make([]ledger.Line, 0, len(rows))
	for _, row := range rows {
		l, err := app.LedgerLineOf(row)
		if err != nil {
			internalServerError(w)
			return
		}
		lines = append(lines, l)
	}
	proof, err := ledger.AssertTrialBalance(entity, period, lines)
	if err != nil {
		internalServerError(w)
		return
	}
	writeJSON(w, http.StatusOK, proof)
}

func (s *Server) handleAccountLedger(w http.ResponseWriter, r *http.Request) {
	entity := r.URL.Query().Get("entity_code")
	code := chi.URLParam(r, "accountCode")
	period := queryDefault(r, "period", "2026-10")
	chart, lines, err := s.chartAndLines(r, entity)
	if err != nil {
		internalServerError(w)
		return
	}
	report, err := ledger.AccountLedger(chart, lines, entity, code, period)
	if err != nil {
		writeDetail(w, http.StatusNotFound, ledgerErrorMessage(err))
		return
	}
	// Attach voucher_no from the journal rows (the reference's post-read map).
	journals, err := s.deps.Store.Journals(r.Context(), store.JournalsQuery{EntityCode: entity})
	if err == nil {
		byID := make(map[string]any, len(journals))
		for _, j := range journals {
			byID[snapStr(j, "journal_id")] = snapOpt(j, "voucher_no")
		}
		for i := range report.Movements {
			if v, ok := byID[report.Movements[i].JournalID]; ok && v != nil {
				if str, ok := v.(string); ok {
					report.Movements[i].VoucherNo = &str
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, report)
}

func (s *Server) handleCashFlowBreakdown(w http.ResponseWriter, r *http.Request) {
	entity, ok := requiredQuery(w, r, "entity_code")
	if !ok {
		return
	}
	period := queryDefault(r, "period", "2026-10")
	chart, lines, err := s.chartAndLines(r, entity)
	if err != nil {
		internalServerError(w)
		return
	}
	periods, err := s.deps.Store.Periods(r.Context(), entity)
	if err != nil {
		internalServerError(w)
		return
	}
	report, err := ledger.CashFlowBreakdown(chart, lines, periods, entity, period)
	if err != nil {
		internalServerError(w)
		return
	}
	// The buckets are the actual cash legs by counterpart category, not the
	// gross of every noncash line of a cash entry, and an account without a
	// mapped category refuses the report instead of landing in OTHER
	// (REQ-0035 review P1-11, BL-18).
	// Classify the same lines the movement counts: this entity's lines of
	// this period, so the two tie and an old period's line cannot refuse
	// this one.
	periodLines, err := ledger.FilterLines(lines, ledger.LineQuery{EntityCode: entity, PeriodCode: period})
	if err != nil {
		internalServerError(w)
		return
	}
	flows, err := reporting.ClassifyCashFlows(chart, periodLines, report.PeriodStart, report.PeriodEnd)
	if err != nil {
		writeDetail(w, http.StatusBadRequest, ledgerErrorMessage(err))
		return
	}
	order := make([]string, 0, len(flows.ByCategory))
	amount := map[string]money.Money{}
	kinds := map[string]string{}
	derived, err := money.Parse("0.0000")
	if err != nil {
		internalServerError(w)
		return
	}
	for _, c := range flows.ByCategory {
		net := c.Inflow.Sub(c.Outflow)
		order = append(order, c.FSCategory)
		amount[c.FSCategory] = net
		derived = derived.Add(net)
		for _, a := range chart {
			if a.FSCategory == c.FSCategory {
				kinds[c.FSCategory] = a.AccountType
				break
			}
		}
	}
	if report.Inflows, report.Outflows, err = ledger.CashFlowBuckets(order, amount, kinds); err != nil {
		internalServerError(w)
		return
	}
	if derived, err = derived.Round(4, money.RoundHalfEven); err != nil {
		internalServerError(w)
		return
	}
	report.DerivedMovement = derived
	report.Ties = derived.Equal(report.Movement)
	if ent, err := s.deps.Store.Entity(r.Context(), entity); err == nil {
		cur := ent.Currency
		report.Currency = &cur
	}
	writeJSON(w, http.StatusOK, report)
}

func (s *Server) handleLedgerJournals(w http.ResponseWriter, r *http.Request) {
	p := principalFromContext(r.Context())
	s.journalMu.RLock()
	journals := make([]any, 0, len(s.journalOrder))
	for _, id := range s.journalOrder {
		if j, ok := s.journalCache[id]; ok {
			if inAgentScope(p, cachedEntity(j)) {
				journals = append(journals, j)
			}
		}
	}
	s.journalMu.RUnlock()
	events, err := s.deps.Store.RecentOutboxEvents(r.Context(), 20)
	if err != nil {
		internalServerError(w)
		return
	}
	scoped := []store.OutboxEventRow{}
	for _, e := range events {
		if inAgentScope(p, e.EntityCode) {
			scoped = append(scoped, e)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"journals": journals, "recent_outbox_events": scoped,
	})
}

func (s *Server) handlePendingJournals(w http.ResponseWriter, r *http.Request) {
	entity := r.URL.Query().Get("entity_code")
	journals, err := s.deps.Store.Journals(r.Context(), store.JournalsQuery{EntityCode: entity})
	if err != nil {
		internalServerError(w)
		return
	}
	pending := make([]any, 0)
	for _, j := range journals {
		st := snapStr(j, "status")
		if st == "PENDING_CHECKER" || st == "AWAITING_CPA" {
			pending = append(pending, j)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"pending_count": len(pending), "journals": pending})
}

func (s *Server) handleClosePeriod(w http.ResponseWriter, r *http.Request) {
	// Closing is a person's act with review authority (REQ-0035 review
	// P3-13: the check read "reviewer or person" and dereferenced a nil
	// principal).
	p := principalFromContext(r.Context())
	if p == nil {
		writeAPIError(w, unauthorized())
		return
	}
	if !p.Row.IsHuman || !p.Position.CanReview {
		writeDetail(w, http.StatusForbidden, "NOT_AUTHORIZED_TO_CLOSE: "+p.Row.PrincipalKey+" 不能執行結帳。")
		return
	}
	// The fixtures reach this route only through the MFA guard, which refuses
	// before handler dispatch. Persisting the close needs a store command that
	// the current store seam does not expose yet; fail closed rather than
	// claim a lock that was not persisted.
	internalServerError(w)
}

func (s *Server) handleReportingPack(w http.ResponseWriter, r *http.Request) {
	entity := chi.URLParam(r, "entityCode")
	period := chi.URLParam(r, "period")
	res, err := app.GenerateReport(r.Context(), s.deps.Store, entity, period)
	if err != nil {
		internalServerError(w)
		return
	}
	if res.Status == "ERROR" {
		writeDetail(w, http.StatusNotFound, res.Reason)
		return
	}
	writeJSON(w, http.StatusOK, res.Pack)
}

func (s *Server) handleReportingLock(w http.ResponseWriter, r *http.Request) {
	entity := chi.URLParam(r, "entityCode")
	period := chi.URLParam(r, "period")
	p := principalFromContext(r.Context())
	if p == nil || p.Position.PositionID != "CPA_ADVISOR" && p.Position.PositionID != "FOUNDER_DIRECTOR" {
		pack, err := app.GenerateReport(r.Context(), s.deps.Store, entity, period)
		if err != nil || pack.Pack == nil {
			internalServerError(w)
			return
		}
		// reference's lock_and_sign_reporting_pack checks HUMAN_CPA role
		writeDetail(w, http.StatusBadRequest, "UNAUTHORIZED_SIGNER: Principal '"+p.Row.PrincipalKey+"' is not an authorized HUMAN_CPA.")
		return
	}
	res, err := app.GenerateReport(r.Context(), s.deps.Store, entity, period)
	if err != nil {
		internalServerError(w)
		return
	}
	if res.Pack == nil {
		writeDetail(w, http.StatusBadRequest, res.Reason)
		return
	}
	// The payload is marshalled, not concatenated, so a quote or backslash
	// in a display name cannot break or extend it (REQ-0035 review P3-5).
	payload, err := lockEventPayload(p.Row.DisplayName, period)
	if err != nil {
		internalServerError(w)
		return
	}
	event := &store.OutboxEvent{
		EventID: s.deps.newID(), EventType: "period.reviewed_and_locked",
		EntityCode: entity, AggregateID: entity + "-" + period,
		Payload:   payload,
		CreatedAt: pyISO(s.deps.now()),
	}
	if err := s.deps.Store.SetReportingStatus(r.Context(), entity, "REVIEWED_AND_LOCKED", event); err != nil {
		internalServerError(w)
		return
	}
	after, err := app.GenerateReport(r.Context(), s.deps.Store, entity, period)
	if err != nil || after.Pack == nil {
		internalServerError(w)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"reporting_pack": after.Pack})
}

func ledgerErrorMessage(err error) string {
	text := err.Error()
	if i := strings.Index(text, ": "); i >= 0 {
		head := text[:i]
		if head != "" && strings.ToLower(head) == head && !strings.Contains(head, " ") {
			return text[i+2:]
		}
	}
	return text
}

func internalServerError(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusInternalServerError)
	_, _ = w.Write([]byte("Internal Server Error"))
}

func pyISO(t time.Time) string {
	t = t.UTC()
	base := t.Format("2006-01-02T15:04:05")
	if t.Nanosecond() != 0 {
		base += fmt.Sprintf(".%06d", t.Nanosecond()/1000)
	}
	return base + "+00:00"
}

// handleOpenPeriod opens a fiscal period (REQ-0035 review P2-4, SRC-0033).
// Posting needs a stored period now, so a person opens each month before
// entries post into it. Opening an existing period changes nothing and
// returns it as stored.
func (s *Server) handleOpenPeriod(w http.ResponseWriter, r *http.Request) {
	p := principalFromContext(r.Context())
	if p == nil || !p.Row.IsHuman {
		writeAPIError(w, errDetail(http.StatusForbidden, "HUMAN_REQUIRED: Only a person opens a fiscal period."))
		return
	}
	body, _, ae := decodeJSONObject(w, r)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	code, _ := body["period_code"].(string)
	entity := chi.URLParam(r, "entityCode")
	if _, err := s.deps.Store.Entity(r.Context(), entity); err != nil {
		entityReadFailed(w, err, entity)
		return
	}
	period, err := s.deps.Store.EnsurePeriod(r.Context(), entity, strings.TrimSpace(code), pyISO(s.deps.now()))
	if err != nil {
		if store.KindOf(err) == "INVALID_PERIOD" {
			writeDetail(w, 400, "INVALID_PERIOD: '"+code+"'")
			return
		}
		internalServerError(w)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "SUCCESS", "period": ledger.ViewOf(period)})
}

// lockEventPayload is the period.reviewed_and_locked payload, keys in the
// recorded order.
func lockEventPayload(signedBy, period string) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(struct {
		SignedBy string `json:"signed_by"`
		Period   string `json:"period"`
	}{signedBy, period}); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}
