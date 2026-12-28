package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/api/apitest"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/ledger"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/positions"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
)

// REQ-0037 gaps 2 and 3 (SRC-0034, decisions E3 and E4): the AJE entrance
// books into the period it names, and create, update, reverse and the AJE
// refuse at save what the posting gate would refuse at approval. Each test
// runs on SQLite and, with AAS_TEST_PG_DSN set, on PostgreSQL.

var req0037Principals = []testPrincipal{
	{PrincipalKey: "ap-clerk-01", PositionID: "AP_CLERK", DisplayName: "AP Clerk Bot (應付會計)", IsHuman: false},
	{PrincipalKey: "ap-human", PositionID: "AP_CLERK", DisplayName: "Payables accountant (person)", IsHuman: true},
	{PrincipalKey: "gl-human", PositionID: "GL_ACCOUNTANT", DisplayName: "Chief accountant operator", IsHuman: true},
	{PrincipalKey: "cpa-griffin", PositionID: "CPA_ADVISOR", DisplayName: "Griffin (CPA / External Reviewer)", IsHuman: true},
}

// periodStatusStore shows chosen periods with another status: the state a
// period close leaves, which no command reaches until REQ-0037 gap 4.
type periodStatusStore struct {
	store.Store
	mu     *sync.Mutex
	status map[string]string
}

func (s periodStatusStore) Periods(ctx context.Context, entityCode string) ([]ledger.Period, error) {
	periods, err := s.Store.Periods(ctx, entityCode)
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range periods {
		if st, ok := s.status[periods[i].PeriodCode]; ok {
			periods[i].Status = st
		}
	}
	return periods, err
}

// req0037Env is one test server: its URL, the store under it, and the
// period statuses the server is shown.
type req0037Env struct {
	base  string
	store store.Store
	view  periodStatusStore
}

func (e *req0037Env) setStatus(period, status string) {
	e.view.mu.Lock()
	defer e.view.mu.Unlock()
	e.view.status[period] = status
}

// eachStore runs fn against a SQLite server and, when AAS_TEST_PG_DSN is
// set, a PostgreSQL one.
func eachStore(t *testing.T, fn func(t *testing.T, env *req0037Env)) {
	run := func(t *testing.T, postgres bool) {
		view := periodStatusStore{mu: &sync.Mutex{}, status: map[string]string{}}
		hooks := &apitest.Hooks{}
		base, provision := newServerWith(t, apitest.Options{
			FixedNow: time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC), DataDir: t.TempDir(),
			Case: "req0037-test", Principals: req0037Principals, Hooks: hooks,
		}, postgres, func(st store.Store) store.Store {
			view.Store = st
			return view
		})
		ctx := context.Background()
		for _, p := range req0037Principals {
			pw := ""
			if p.IsHuman {
				pw = "pw"
			}
			if err := provision(ctx, p.PrincipalKey, pw); err != nil {
				t.Fatalf("provision %s: %v", p.PrincipalKey, err)
			}
		}
		fn(t, &req0037Env{base: base, store: hooks.Store.(store.Store), view: view})
	}
	t.Run("sqlite", func(t *testing.T) { run(t, false) })
	t.Run("postgres", func(t *testing.T) {
		if os.Getenv("AAS_TEST_PG_DSN") == "" {
			t.Skip("AAS_TEST_PG_DSN not set")
		}
		run(t, true)
	})
}

// sessionJSON sends a JSON request in a person's session.
func sessionJSON(t *testing.T, method, url, cookie, csrf string, body any) (int, map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, url, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Cookie", cookie)
	req.Header.Set("X-CSRF-Token", csrf)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	out := map[string]any{}
	b, _ := io.ReadAll(resp.Body)
	_ = json.Unmarshal(b, &out)
	return resp.StatusCode, out
}

func wantRefusal(t *testing.T, what string, code int, out map[string]any, status int, prefix string) {
	t.Helper()
	if code != status || !strings.HasPrefix(fmt.Sprint(out["detail"]), prefix) {
		t.Fatalf("%s = %d %v, want %d %s", what, code, out["detail"], status, prefix)
	}
}

func draftOn(period, date string) map[string]any {
	d := prepaidDraft("REQ-0037 " + period)
	d["period"], d["accounting_date"] = period, date
	return d
}

func ajeFor(period string) map[string]any {
	return map[string]any{"entity_code": "AU-OPC-01", "period": period,
		"debit_account_code": "6100", "credit_account_code": "2110",
		"amount": "1500.0000", "memo": "Accrued external CPA review fee", "statement_ref": "AP"}
}

func voucherView(t *testing.T, base, cookie, jid string) map[string]any {
	t.Helper()
	resp, out := doJSON(t, http.MethodGet, base+"/api/v1/vouchers/"+jid, "", cookie, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("read voucher %s: %d %v", jid, resp.StatusCode, out)
	}
	return out["voucher"].(map[string]any)
}

func TestREQ0037DraftInAnUnopenedMonthIsRefused(t *testing.T) {
	eachStore(t, func(t *testing.T, env *req0037Env) {
		agent := apitest.Token("ap-clerk-01")
		url := env.base + "/api/v1/vouchers"
		resp, out := doJSON(t, http.MethodPost, url, agent, "", draftOn("2027-01", "2027-01-10"))
		wantRefusal(t, "draft in 2027-01, which nobody opened", resp.StatusCode, out, 400, "PERIOD_NOT_OPENED")
		// A quarter label names no stored period, so the posting gate refuses
		// it too; the draft is refused now instead of at approval.
		resp, out = doJSON(t, http.MethodPost, url, agent, "", draftOn("2026-Q4", "2026-10-18"))
		wantRefusal(t, "draft under the 2026-Q4 label", resp.StatusCode, out, 400, "PERIOD_NOT_OPENED")
		env.setStatus("2026-10", "SOFT_CLOSE")
		resp, out = doJSON(t, http.MethodPost, url, agent, "", draftOn("2026-10", "2026-10-18"))
		wantRefusal(t, "agent's draft in soft-closed 2026-10", resp.StatusCode, out, 400, "PERIOD_SOFT_CLOSED")
		if resp, out := doJSON(t, http.MethodPost, url, agent, "", draftOn("2026-11", "2026-11-05")); resp.StatusCode != 200 {
			t.Fatalf("draft in open 2026-11 = %d %v, want 200", resp.StatusCode, out)
		}
	})
}

func TestREQ0037UpdateIntoALockedPeriodIsRefused(t *testing.T) {
	eachStore(t, func(t *testing.T, env *req0037Env) {
		agent := apitest.Token("ap-clerk-01")
		resp, out := doJSON(t, http.MethodPost, env.base+"/api/v1/vouchers", agent, "", prepaidDraft("REQ-0037 update"))
		if resp.StatusCode != 200 {
			t.Fatalf("create: %d %v", resp.StatusCode, out)
		}
		jid := voucherID(t, out)
		url := env.base + "/api/v1/vouchers/" + jid
		lines := prepaidDraft("")["lines"]
		env.setStatus("2026-10", "LOCKED")
		resp, out = doJSON(t, http.MethodPut, url, agent, "", map[string]any{"lines": lines})
		wantRefusal(t, "new lines on a draft in locked 2026-10", resp.StatusCode, out, 400, "PERIOD_LOCKED")
		resp, out = doJSON(t, http.MethodPut, url, agent, "", map[string]any{"accounting_date": "2026-10-19"})
		wantRefusal(t, "new date in locked 2026-10", resp.StatusCode, out, 400, "PERIOD_LOCKED")
		// A memo is not what the posting gate checks; it stays editable.
		if resp, out := doJSON(t, http.MethodPut, url, agent, "", map[string]any{"memo": "note"}); resp.StatusCode != 200 {
			t.Fatalf("memo edit = %d %v, want 200", resp.StatusCode, out)
		}
		env.setStatus("2026-10", "SOFT_CLOSE")
		resp, out = doJSON(t, http.MethodPut, url, agent, "", map[string]any{"lines": lines})
		wantRefusal(t, "agent's new lines in soft-closed 2026-10", resp.StatusCode, out, 400, "PERIOD_SOFT_CLOSED")
		env.setStatus("2026-10", "OPEN")
		if resp, out := doJSON(t, http.MethodPut, url, agent, "", map[string]any{"lines": lines}); resp.StatusCode != 200 {
			t.Fatalf("new lines in open 2026-10 = %d %v, want 200", resp.StatusCode, out)
		}
		cookie, _ := humanSession(t, env.base, "cpa-griffin")
		if got := voucherView(t, env.base, cookie, jid)["memo"]; got != "note" {
			t.Fatalf("memo after edits = %v, want note", got)
		}
	})
}

// postedVoucher posts a voucher made from an uploaded bill, the path the
// recorded reversal flow uses (rest/vouchers_flow_reverse).
func postedVoucher(t *testing.T, base, memo string) string {
	t.Helper()
	agent := apitest.Token("ap-clerk-01")
	doc := uploadMultipart(t, base+"/api/v1/documents", agent, "supplier-invoice.txt", "INVOICE "+memo,
		map[string]string{"entity_code": "AU-OPC-01", "doc_type": "bill", "doc_date": "2026-10-12", "amount": "200.00", "note": memo})
	docID := fmt.Sprint(doc["document"].(map[string]any)["document_id"])
	resp, out := doJSON(t, http.MethodPost, base+"/api/v1/documents/"+docID+"/to-voucher", agent, "",
		map[string]any{"debit_account_code": "6100", "credit_account_code": "1420", "memo": memo})
	if resp.StatusCode != 200 {
		t.Fatalf("to-voucher: %d %v", resp.StatusCode, out)
	}
	jid := fmt.Sprint(out["journal_id"])
	if resp, out := doJSON(t, http.MethodPost, base+"/api/v1/vouchers/"+jid+"/submit", agent, "", map[string]any{}); resp.StatusCode != 200 {
		t.Fatalf("submit: %d %v", resp.StatusCode, out)
	}
	cookie, csrf := humanSession(t, base, "cpa-griffin")
	if code, body := humanPostBody(t, base+"/api/v1/vouchers/"+jid+"/approve", cookie, csrf); code != 200 {
		t.Fatalf("approve: %d %s", code, body)
	}
	return jid
}

func TestREQ0037ReverseOnALockedEntityIsRefused(t *testing.T) {
	eachStore(t, func(t *testing.T, env *req0037Env) {
		agent := apitest.Token("ap-clerk-01")
		jid := postedVoucher(t, env.base, "REQ-0037 reverse")
		url := env.base + "/api/v1/vouchers/" + jid + "/reverse"
		cookie, _ := humanSession(t, env.base, "cpa-griffin")
		drafts := draftCount(t, env.base, cookie)
		ctx := context.Background()
		ent, err := env.store.Entity(ctx, "AU-OPC-01")
		if err != nil {
			t.Fatalf("entity: %v", err)
		}
		if err := env.store.SetReportingStatus(ctx, "AU-OPC-01", "REVIEWED_AND_LOCKED", nil); err != nil {
			t.Fatalf("lock entity: %v", err)
		}
		resp, out := doJSON(t, http.MethodPost, url, agent, "", map[string]any{"reason": "wrong month"})
		wantRefusal(t, "reversal on a signed entity", resp.StatusCode, out, 400, "PERIOD_LOCKED")
		if got := draftCount(t, env.base, cookie); got != drafts {
			t.Fatalf("drafts after refused reversal = %d, want %d", got, drafts)
		}
		if err := env.store.SetReportingStatus(ctx, "AU-OPC-01", ent.ReportingStatus, nil); err != nil {
			t.Fatalf("unlock entity: %v", err)
		}
		// The reversal is dated today (2026-10-20), so a locked October
		// refuses it before it is saved.
		env.setStatus("2026-10", "LOCKED")
		resp, out = doJSON(t, http.MethodPost, url, agent, "", map[string]any{"reason": "wrong month"})
		wantRefusal(t, "reversal dated in locked 2026-10", resp.StatusCode, out, 400, "PERIOD_LOCKED")
		env.setStatus("2026-10", "OPEN")
		if resp, out := doJSON(t, http.MethodPost, url, agent, "", map[string]any{"reason": "wrong month"}); resp.StatusCode != 200 {
			t.Fatalf("reversal in open 2026-10 = %d %v, want 200", resp.StatusCode, out)
		}
	})
}

func TestREQ0037AJEBooksIntoTheNamedPeriod(t *testing.T) {
	eachStore(t, func(t *testing.T, env *req0037Env) {
		agent := apitest.Token("ap-clerk-01")
		url := env.base + "/api/v1/reporting/aje"
		cookie, _ := humanSession(t, env.base, "cpa-griffin")
		resp, out := doJSON(t, http.MethodPost, url, agent, "", ajeFor("2026-11"))
		if resp.StatusCode != 200 {
			t.Fatalf("AJE for 2026-11 = %d %v", resp.StatusCode, out)
		}
		jid := fmt.Sprint(out["aje_result"].(map[string]any)["journal_id"])
		v := voucherView(t, env.base, cookie, jid)
		if v["period"] != "2026-11" || v["accounting_date"] != "2026-11-30" {
			t.Fatalf("AJE voucher period/date = %v %v, want 2026-11 on 2026-11-30 (the period's last day)", v["period"], v["accounting_date"])
		}
		body := ajeFor("2026-12")
		body["accounting_date"] = "2026-12-15"
		resp, out = doJSON(t, http.MethodPost, url, agent, "", body)
		if resp.StatusCode != 200 {
			t.Fatalf("AJE dated 2026-12-15 = %d %v", resp.StatusCode, out)
		}
		v = voucherView(t, env.base, cookie, fmt.Sprint(out["aje_result"].(map[string]any)["journal_id"]))
		if v["period"] != "2026-12" || v["accounting_date"] != "2026-12-15" {
			t.Fatalf("AJE voucher period/date = %v %v, want 2026-12 on 2026-12-15", v["period"], v["accounting_date"])
		}
		body["accounting_date"] = "2026-11-30"
		resp, out = doJSON(t, http.MethodPost, url, agent, "", body)
		wantRefusal(t, "AJE for 2026-12 dated 2026-11-30", resp.StatusCode, out, 400, "PERIOD_DATE_MISMATCH")
	})
}

// A position that reads every account sees the pack of the AJE's period.
// No maker position reads every account, so the handler is called with
// such a principal directly.
func TestREQ0037AJEReturnsItsPeriodsPack(t *testing.T) {
	eachStore(t, func(t *testing.T, env *req0037Env) {
		row, err := env.store.PrincipalByKey(context.Background(), "ap-clerk-01")
		if err != nil {
			t.Fatalf("principal: %v", err)
		}
		pos := positions.POSITIONS["AP_CLERK"]
		pos.ReadAllAccounts = true
		s := New(&Dependencies{Store: env.store, Now: func() time.Time { return time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC) }})
		raw, _ := json.Marshal(ajeFor("2026-11"))
		req := httptest.NewRequest(http.MethodPost, "/api/v1/reporting/aje", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req = req.WithContext(context.WithValue(req.Context(), principalKey{}, &Principal{Row: row, Position: pos}))
		w := httptest.NewRecorder()
		s.handleReportingAJE(w, req)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		pack, _ := out["reporting_pack"].(map[string]any)
		if w.Code != 200 || pack["period"] != "2026-11" {
			t.Fatalf("AJE for 2026-11 = %d, pack period %v; want 200 and the 2026-11 pack", w.Code, pack["period"])
		}
	})
}

func TestREQ0037AJEWithoutPeriodIsRefused(t *testing.T) {
	eachStore(t, func(t *testing.T, env *req0037Env) {
		body := ajeFor("")
		delete(body, "period")
		resp, out := doJSON(t, http.MethodPost, env.base+"/api/v1/reporting/aje", apitest.Token("ap-clerk-01"), "", body)
		details, _ := out["detail"].([]any)
		if resp.StatusCode != 422 || len(details) != 1 {
			t.Fatalf("AJE without period = %d %v, want 422 with one error", resp.StatusCode, out)
		}
		loc, _ := details[0].(map[string]any)["loc"].([]any)
		if len(loc) != 2 || loc[1] != "period" {
			t.Fatalf("AJE without period names %v, want body.period", loc)
		}
	})
}

func TestREQ0037AJEIntoALockedPeriodIsRefused(t *testing.T) {
	eachStore(t, func(t *testing.T, env *req0037Env) {
		agent := apitest.Token("ap-clerk-01")
		url := env.base + "/api/v1/reporting/aje"
		env.setStatus("2026-11", "LOCKED")
		resp, out := doJSON(t, http.MethodPost, url, agent, "", ajeFor("2026-11"))
		wantRefusal(t, "AJE into locked 2026-11", resp.StatusCode, out, 400, "PERIOD_LOCKED")
		resp, out = doJSON(t, http.MethodPost, url, agent, "", ajeFor("2027-01"))
		wantRefusal(t, "AJE into 2027-01, which nobody opened", resp.StatusCode, out, 400, "PERIOD_NOT_OPENED")
		resp, out = doJSON(t, http.MethodPost, url, agent, "", ajeFor("2026-13"))
		wantRefusal(t, "AJE into 2026-13", resp.StatusCode, out, 400, "INVALID_PERIOD")
	})
}

// A soft-closed month takes the adjustment a person prepares and refuses
// the one an agent prepares, as the posting gate does (REQ-0035 review
// P2-4); the person's adjustment then posts.
func TestREQ0037SoftClosedMonthTakesAPersonsAdjustment(t *testing.T) {
	eachStore(t, func(t *testing.T, env *req0037Env) {
		url := env.base + "/api/v1/reporting/aje"
		env.setStatus("2026-10", "SOFT_CLOSE")
		resp, out := doJSON(t, http.MethodPost, url, apitest.Token("ap-clerk-01"), "", ajeFor("2026-10"))
		wantRefusal(t, "agent's AJE into soft-closed 2026-10", resp.StatusCode, out, 400, "PERIOD_SOFT_CLOSED")
		cookie, csrf := humanSession(t, env.base, "ap-human")
		code, out := sessionJSON(t, http.MethodPost, url, cookie, csrf, ajeFor("2026-10"))
		if code != 200 {
			t.Fatalf("person's AJE into soft-closed 2026-10 = %d %v, want 200", code, out)
		}
		jid := fmt.Sprint(out["aje_result"].(map[string]any)["journal_id"])
		cpaCookie, cpaCSRF := humanSession(t, env.base, "cpa-griffin")
		if code, out := sessionJSON(t, http.MethodPost, env.base+"/api/v1/journals/"+jid+"/review", cpaCookie, cpaCSRF,
			map[string]any{"action": "APPROVE"}); code != 200 {
			t.Fatalf("approve the person's AJE = %d %v", code, out)
		}
		if v := voucherView(t, env.base, cpaCookie, jid); v["status"] != "POSTED" {
			t.Fatalf("person's AJE after approval = %v, want POSTED", v["status"])
		}
	})
}

// Decision E3: the expense split answers with its own period's pack, not
// always 2026-10's.
func TestREQ0037SplitReturnsItsPeriodsPack(t *testing.T) {
	eachStore(t, func(t *testing.T, env *req0037Env) {
		doc := uploadedReceipt(t, env.base, apitest.Token("ap-clerk-01"))
		row, err := env.store.PrincipalByKey(context.Background(), "ap-clerk-01")
		if err != nil {
			t.Fatalf("principal: %v", err)
		}
		pos := positions.POSITIONS["AP_CLERK"]
		pos.ReadAllAccounts = true
		november := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
		s := New(&Dependencies{Store: env.store, Now: func() time.Time { return november }})
		raw, _ := json.Marshal(map[string]any{"entity_code": "AU-OPC-01", "expense_description": "Founder phone",
			"gross_amount_paid": "1100.0000", "tax_rate": "0.10", "business_use_pct": "0.60", "evidence_uri": doc})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/personal-expense-split", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req = req.WithContext(context.WithValue(req.Context(), principalKey{}, &Principal{Row: row, Position: pos}))
		w := httptest.NewRecorder()
		s.handlePersonalExpenseSplit(w, req)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		pack, _ := out["reporting_pack"].(map[string]any)
		if w.Code != 200 || pack["period"] != "2026-11" {
			t.Fatalf("split on 2026-11-20 = %d %v, pack period %v; want 200 and the 2026-11 pack", w.Code, out["detail"], pack["period"])
		}
	})
}

// The recorded rest/bl04_date_period_cutoff case under gap 3 (registered as
// divergence REQ-0037-G3): its date and period refusals answer as recorded,
// and the quarter-labelled draft, which no stored period could post, is
// refused when it is created.
func TestREQ0037QuarterLabelledDraftIsRefused(t *testing.T) {
	eachStore(t, func(t *testing.T, env *req0037Env) {
		agent := apitest.Token("ap-clerk-01")
		url := env.base + "/api/v1/vouchers"
		lines := prepaidDraft("")["lines"]
		cases := []struct {
			name   string
			body   map[string]any
			detail string
		}{
			{"mismatched date", map[string]any{"lines": lines, "accounting_date": "2026-09-15", "period": "2026-11"},
				"PERIOD_DATE_MISMATCH: 2026-09-15 is outside 2026-11 [2026-11-01, 2026-11-30]."},
			{"non-canonical date", map[string]any{"lines": lines, "accounting_date": "2026-9-15"},
				"INVALID_ACCOUNTING_DATE: '2026-9-15' must be YYYY-MM-DD."},
			{"annual period", map[string]any{"lines": lines, "period": "2026", "accounting_date": "2026-10-18"},
				"INVALID_PERIOD: '2026' 不是可辨識的會計期間（支援 YYYY-MM 與 YYYY-Qn）。"},
		}
		for _, c := range cases {
			resp, out := doJSON(t, http.MethodPost, url, agent, "", c.body)
			if resp.StatusCode != 400 || out["detail"] != c.detail {
				t.Fatalf("%s = %d %v, want 400 %s", c.name, resp.StatusCode, out["detail"], c.detail)
			}
		}
		resp, out := doJSON(t, http.MethodPost, url, agent, "", map[string]any{
			"lines": lines, "period": "2026-Q4", "accounting_date": "2026-10-18", "memo": "Quarter-labelled"})
		wantRefusal(t, "quarter-labelled draft", resp.StatusCode, out, 400, "PERIOD_NOT_OPENED: 期間 2026-Q4 尚未建立")
	})
}
