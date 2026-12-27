package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/api/apitest"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/app"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/positions"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/workflow"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
)

// Regression tests for the REQ-0035 code review (07-reviews, P0 and P1
// findings). Each test names the finding it pins.

var reviewPrincipals = []testPrincipal{
	{PrincipalKey: "finance-manager-01", PositionID: "FINANCE_MANAGER", DisplayName: "Finance Manager Bot (財務經理)", IsHuman: false},
	{PrincipalKey: "fm-human", PositionID: "FINANCE_MANAGER", DisplayName: "Finance manager operator", IsHuman: true},
	{PrincipalKey: "ap-clerk-01", PositionID: "AP_CLERK", DisplayName: "AP Clerk Bot (應付會計)", IsHuman: false},
	{PrincipalKey: "founder-director-01", PositionID: "FOUNDER_DIRECTOR", DisplayName: "Founder", IsHuman: true},
	{PrincipalKey: "cpa-griffin", PositionID: "CPA_ADVISOR", DisplayName: "Griffin (CPA / External Reviewer)", IsHuman: true},
}

func reviewServer(t *testing.T) string {
	t.Helper()
	base, provision := findingServer(t, reviewPrincipals)
	ctx := context.Background()
	for _, p := range reviewPrincipals {
		pw := ""
		if p.IsHuman {
			pw = "pw"
		}
		if err := provision(ctx, p.PrincipalKey, pw); err != nil {
			t.Fatalf("provision %s: %v", p.PrincipalKey, err)
		}
	}
	return base
}

// wsCaller sends Monolith commands as one principal: a bearer agent, or a
// human session with its CSRF token.
type wsCaller struct {
	base, bearer, cookie, csrf string
	seq                        int
	t                          *testing.T
}

func agentCaller(t *testing.T, base, key string) *wsCaller {
	return &wsCaller{t: t, base: base, bearer: apitest.Token(key)}
}

func humanCaller(t *testing.T, base, key string) *wsCaller {
	cookie, csrf := humanSession(t, base, key)
	return &wsCaller{t: t, base: base, cookie: cookie, csrf: csrf}
}

func (c *wsCaller) workspace() map[string]any {
	c.t.Helper()
	resp, ws := doJSON(c.t, http.MethodGet, c.base+"/api/v1/monolith/workspace", c.bearer, c.cookie, nil)
	if resp.StatusCode != 200 {
		c.t.Fatalf("workspace status = %d: %v", resp.StatusCode, ws)
	}
	return ws
}

var commandSeq int

// do runs one command at the current revision and returns status and body.
func (c *wsCaller) do(action string, payload map[string]any) (int, map[string]any) {
	c.t.Helper()
	ws := c.workspace()
	rev := ws["revision"]
	commandSeq++
	body := map[string]any{
		"action": action, "payload": payload, "revision": rev,
		"commandId": "20000000-0000-4000-8000-" + padSeq(commandSeq),
	}
	raw, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, c.base+"/api/v1/monolith/commands", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	if c.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+c.bearer)
	}
	if c.cookie != "" {
		req.Header.Set("Cookie", c.cookie)
		req.Header.Set("X-CSRF-Token", c.csrf)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatalf("%s: %v", action, err)
	}
	defer resp.Body.Close()
	out := map[string]any{}
	b, _ := io.ReadAll(resp.Body)
	_ = json.Unmarshal(b, &out)
	return resp.StatusCode, out
}

func (c *wsCaller) must(action string, payload map[string]any) map[string]any {
	c.t.Helper()
	code, out := c.do(action, payload)
	if code != 200 {
		c.t.Fatalf("%s status = %d, want 200: %v", action, code, out)
	}
	return out
}

func padSeq(n int) string {
	s := strings.Repeat("0", 12) + itoa(n)
	return s[len(s)-12:]
}

func wsFind(t *testing.T, ws map[string]any, list, id string) map[string]any {
	t.Helper()
	items, _ := ws[list].([]any)
	for _, raw := range items {
		if m, ok := raw.(map[string]any); ok && m["id"] == id {
			return m
		}
	}
	t.Fatalf("%s has no %s", list, id)
	return nil
}

func lastID(t *testing.T, ws map[string]any, list string) string {
	t.Helper()
	items, _ := ws[list].([]any)
	if len(items) == 0 {
		t.Fatalf("%s is empty", list)
	}
	// Monolith prepends new rows.
	return items[0].(map[string]any)["id"].(string)
}

// postedNet sums debit minus credit on an account over posted entries.
func postedNet(t *testing.T, ws map[string]any, account string) float64 {
	t.Helper()
	total := 0.0
	entries, _ := ws["journalEntries"].([]any)
	for _, raw := range entries {
		e := raw.(map[string]any)
		if e["status"] != "Posted" {
			continue
		}
		for _, lr := range e["lines"].([]any) {
			l := lr.(map[string]any)
			if l["accountCode"] != account {
				continue
			}
			total += num(l["debit"]) - num(l["credit"])
		}
	}
	return total
}

func num(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case json.Number:
		f, _ := x.Float64()
		return f
	case string:
		var f float64
		_ = json.Unmarshal([]byte(x), &f)
		return f
	}
	return 0
}

// billRecorder is the agent that records bills in the Monolith.
const billRecorder = "ap-clerk-01"

// proposalOf returns the agent proposal a command just recorded.
func proposalOf(t *testing.T, ws map[string]any, action string) map[string]any {
	t.Helper()
	entries, _ := ws["journalEntries"].([]any)
	for _, raw := range entries {
		e := raw.(map[string]any)
		if p, ok := e["proposal"].(map[string]any); ok && p["action"] == action && e["status"] == "Draft" {
			return e
		}
	}
	t.Fatalf("no draft proposal for %s", action)
	return nil
}

// cpaPosts has the CPA review and post the agent's latest proposal for action.
func cpaPosts(t *testing.T, base string, ws map[string]any, action string) map[string]any {
	t.Helper()
	cpa := humanCaller(t, base, "cpa-griffin")
	if _, full := ws["journalEntries"]; !full {
		ws = cpa.workspace()
	}
	draft := proposalOf(t, ws, action)
	return cpa.must("journal.review", map[string]any{"id": draft["id"]})
}

// approvedBill has the agent record a bill, the CPA post the recording and
// the founder approve the bill.
func approvedBill(t *testing.T, base string, ref string, amount int) string {
	t.Helper()
	agent := agentCaller(t, base, billRecorder)
	out := agent.must("bill.create", map[string]any{
		"vendor": "Acme Supplies", "reference": ref, "dueDate": "2026-11-15",
		"expenseAccountCode": "6250", "amount": amount,
	})
	ws := cpaPosts(t, base, out, "bill.create")
	billID := lastID(t, ws, "payables")
	founder := humanCaller(t, base, "founder-director-01")
	founder.must("bill.approve", map[string]any{"id": billID})
	return billID
}

// TestReviewP01DraftSettlementKeepsAllocation: a settlement journal drafted
// by an agent and posted by a human reviewer settles the bill it allocates
// to, so the agent cannot pay the same bill a second time.
func TestReviewP01DraftSettlementKeepsAllocation(t *testing.T) {
	base := reviewServer(t)
	billID := approvedBill(t, base, "INV-P01", 500)
	agent := agentCaller(t, base, "finance-manager-01")
	before := postedNet(t, agent.workspace(), "2010")

	out := agent.must("journal.create", map[string]any{
		"memo": "Settle Acme", "reference": "PAY-P01", "date": "2026-10-20",
		"lines": []any{
			map[string]any{"accountCode": "2010", "debit": 500, "allocation": map[string]any{"documentId": billID, "amount": 500}},
			map[string]any{"accountCode": "1010", "credit": 500},
		},
	})
	draftID := lastID(t, out, "journalEntries")
	if s := wsFind(t, out, "journalEntries", draftID)["status"]; s != "Draft" {
		t.Fatalf("agent journal status = %v, want Draft", s)
	}

	cpa := humanCaller(t, base, "cpa-griffin")
	ws := cpa.must("journal.review", map[string]any{"id": draftID})
	if s := wsFind(t, ws, "payables", billID)["status"]; s != "Paid" {
		t.Fatalf("bill status after posting its settlement = %v, want Paid", s)
	}

	code, body := agent.do("bill.pay", map[string]any{"id": billID})
	if code != 409 {
		t.Fatalf("second payment status = %d, want 409: %v", code, body["detail"])
	}
	after := postedNet(t, agent.workspace(), "2010")
	if got := after - before; got != 500 {
		t.Fatalf("2010 moved by %v, want one settlement debit of 500", got)
	}
}

// TestReviewP01ReviewRevalidatesAllocation: a draft settlement whose bill was
// paid after drafting is refused at review instead of debiting 2010 again.
func TestReviewP01ReviewRevalidatesAllocation(t *testing.T) {
	base := reviewServer(t)
	billID := approvedBill(t, base, "INV-P01B", 300)
	agent := agentCaller(t, base, "finance-manager-01")
	out := agent.must("journal.create", map[string]any{
		"memo": "Settle Acme", "reference": "PAY-P01B", "date": "2026-10-20",
		"lines": []any{
			map[string]any{"accountCode": "2010", "debit": 300, "allocation": map[string]any{"documentId": billID, "amount": 300}},
			map[string]any{"accountCode": "1010", "credit": 300},
		},
	})
	draftID := lastID(t, out, "journalEntries")
	cpaPosts(t, base, agent.must("bill.pay", map[string]any{"id": billID}), "bill.pay")

	cpa := humanCaller(t, base, "cpa-griffin")
	code, body := cpa.do("journal.review", map[string]any{"id": draftID})
	if code == 200 {
		t.Fatalf("review of a settlement for a paid bill succeeded; want refusal")
	}
	if d, _ := body["detail"].(string); !strings.Contains(d, "INVALID_ALLOCATION") {
		t.Fatalf("review detail = %q, want INVALID_ALLOCATION", d)
	}
}

func uploadMultipart(t *testing.T, url, bearer, filename, content string, fields map[string]string) map[string]any {
	t.Helper()
	status, out := postMultipart(t, url, bearer, filename, content, fields)
	if status != 200 {
		t.Fatalf("upload status = %d: %v", status, out)
	}
	return out
}

// postMultipart uploads one file and returns the status and the JSON body.
func postMultipart(t *testing.T, url, bearer, filename, content string, fields map[string]string) (int, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for k, v := range fields {
		_ = w.WriteField(k, v)
	}
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", `form-data; name="file"; filename="`+filename+`"`)
	h.Set("Content-Type", "text/html")
	fw, _ := w.CreatePart(h)
	_, _ = fw.Write([]byte(content))
	_ = w.Close()
	req, _ := http.NewRequest(http.MethodPost, url, &buf)
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	defer resp.Body.Close()
	out := map[string]any{}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

// assertEvidenceDownloadInert checks that a downloaded evidence file cannot
// run as a page on the API origin.
func assertEvidenceDownloadInert(t *testing.T, url, cookie string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("Cookie", cookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("download status = %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); strings.Contains(ct, "html") || strings.Contains(ct, "svg") || strings.Contains(ct, "xml") {
		t.Fatalf("Content-Type = %q, want a type a browser does not render as a page", ct)
	}
	if got := resp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if got := resp.Header.Get("Content-Disposition"); !strings.HasPrefix(got, "attachment") {
		t.Fatalf("Content-Disposition = %q, want attachment", got)
	}
	csp := resp.Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "sandbox") {
		t.Fatalf("Content-Security-Policy = %q, want default-src 'none' and sandbox", csp)
	}
}

// TestReviewP02AgentEvidenceIsNotServedAsPage: an HTML file an agent attaches
// to its voucher, or uploads as a source document, downloads as an inert
// attachment for the human reviewer, whatever MIME type the agent claimed.
func TestReviewP02AgentEvidenceIsNotServedAsPage(t *testing.T) {
	base := reviewServer(t)
	agent := apitest.Token("ap-clerk-01")
	resp, out := doJSON(t, http.MethodPost, base+"/api/v1/vouchers", agent, "", prepaidDraft("html evidence"))
	if resp.StatusCode != 200 {
		t.Fatalf("create draft: %d %v", resp.StatusCode, out)
	}
	jid := voucherID(t, out)
	payload := `<script>fetch('/api/v1/auth/me')</script>`
	up := uploadMultipart(t, base+"/api/v1/vouchers/"+jid+"/attachments", agent, "evidence.html", payload, nil)
	stored := up["attachment"].(map[string]any)["stored_name"].(string)
	cookie := humanCookie(t, base, "cpa-griffin", "pw")
	assertEvidenceDownloadInert(t, base+"/api/v1/attachments/AU-OPC-01/"+stored, cookie)

	doc := uploadMultipart(t, base+"/api/v1/documents", agent, "invoice.svg", `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`,
		map[string]string{"entity_code": "AU-OPC-01", "doc_type": "INVOICE"})
	docID, _ := doc["document_id"].(string)
	if docID == "" {
		if d, ok := doc["document"].(map[string]any); ok {
			docID, _ = d["document_id"].(string)
		}
	}
	if docID == "" {
		t.Fatalf("document upload returned no id: %v", doc)
	}
	assertEvidenceDownloadInert(t, base+"/api/v1/documents/"+docID+"/file", cookie)

	// A receipt image still displays in place, sandboxed.
	img := uploadMultipart(t, base+"/api/v1/vouchers/"+jid+"/attachments", agent, "receipt.png", "\x89PNG\r\n", nil)
	imgStored := img["attachment"].(map[string]any)["stored_name"].(string)
	req, _ := http.NewRequest(http.MethodGet, base+"/api/v1/attachments/AU-OPC-01/"+imgStored, nil)
	req.Header.Set("Cookie", cookie)
	got, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("download png: %v", err)
	}
	got.Body.Close()
	if ct, cd := got.Header.Get("Content-Type"), got.Header.Get("Content-Disposition"); ct != "image/png" || !strings.HasPrefix(cd, "inline") {
		t.Fatalf("png download = %q %q, want image/png inline", ct, cd)
	}
	if csp := got.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "sandbox") {
		t.Fatalf("png CSP = %q, want sandbox", csp)
	}
}

// TestReviewP11AgentPostingBecomesProposal: an agent's posting command posts
// nothing. It records a Draft proposal; the subledger and ledger move only
// when a human posts it, and the posted entry names both.
func TestReviewP11AgentPostingBecomesProposal(t *testing.T) {
	base := reviewServer(t)
	billID := approvedBill(t, base, "INV-P11", 250)
	agent := agentCaller(t, base, "finance-manager-01")
	before := agent.workspace()
	cash := postedNet(t, before, "1010")

	out := agent.must("bill.pay", map[string]any{"id": billID})
	if s := wsFind(t, out, "payables", billID)["status"]; s != "Approved" {
		t.Fatalf("bill status after agent bill.pay = %v, want Approved until a human posts", s)
	}
	if got := postedNet(t, out, "1010"); got != cash {
		t.Fatalf("1010 moved by %v on an agent command, want 0", got-cash)
	}
	draft := proposalOf(t, out, "bill.pay")
	if draft["createdByPrincipalKey"] != "finance-manager-01" {
		t.Fatalf("proposal maker = %v", draft["createdByPrincipalKey"])
	}

	ws := cpaPosts(t, base, out, "bill.pay")
	if s := wsFind(t, ws, "payables", billID)["status"]; s != "Paid" {
		t.Fatalf("bill status after review = %v, want Paid", s)
	}
	if got := postedNet(t, ws, "1010") - cash; got != -250 {
		t.Fatalf("1010 moved by %v, want -250", got)
	}
	var posted map[string]any
	for _, raw := range ws["journalEntries"].([]any) {
		e := raw.(map[string]any)
		if e["proposalId"] == draft["id"] {
			posted = e
		}
	}
	if posted == nil || posted["status"] != "Posted" || posted["createdByPrincipalKey"] != "finance-manager-01" || posted["reviewedByPrincipalKey"] != "cpa-griffin" {
		t.Fatalf("posted entry = %v, want Posted, made by the agent, reviewed by the CPA", posted)
	}
	for _, raw := range ws["journalEntries"].([]any) {
		if raw.(map[string]any)["id"] == draft["id"] {
			t.Fatalf("the proposal draft is still listed after posting")
		}
	}
}

// TestReviewP11InvoiceProposal: an agent's invoice exists only once a human
// posts it, and every other posting command follows the same rule.
func TestReviewP11InvoiceProposal(t *testing.T) {
	base := reviewServer(t)
	agent := agentCaller(t, base, "finance-manager-01")
	before := len(agent.workspace()["receivables"].([]any))
	out := agent.must("invoice.create", map[string]any{
		"customer": "Northwind", "amount": 900, "dueDate": "2026-11-30", "revenueAccountCode": "4010",
	})
	if n := len(out["receivables"].([]any)); n != before {
		t.Fatalf("receivables = %d after an agent invoice.create, want %d until a human posts", n, before)
	}
	ws := cpaPosts(t, base, out, "invoice.create")
	if n := len(ws["receivables"].([]any)); n != before+1 {
		t.Fatalf("receivables = %d after review, want %d", n, before+1)
	}
	if got := postedNet(t, ws, "1100") - postedNet(t, out, "1100"); got != 900 {
		t.Fatalf("1100 moved by %v, want 900", got)
	}
}

// TestReviewP11StaleProposalIsRefused: two proposals to pay one bill; the
// second is refused at review because the bill is already paid.
func TestReviewP11StaleProposalIsRefused(t *testing.T) {
	base := reviewServer(t)
	billID := approvedBill(t, base, "INV-P11B", 120)
	agent := agentCaller(t, base, "finance-manager-01")
	agent.must("bill.pay", map[string]any{"id": billID})
	out := agent.must("bill.pay", map[string]any{"id": billID})
	var drafts []string
	for _, raw := range out["journalEntries"].([]any) {
		e := raw.(map[string]any)
		if p, ok := e["proposal"].(map[string]any); ok && p["action"] == "bill.pay" {
			drafts = append(drafts, e["id"].(string))
		}
	}
	if len(drafts) != 2 {
		t.Fatalf("pay proposals = %d, want 2", len(drafts))
	}
	cpa := humanCaller(t, base, "cpa-griffin")
	cpa.must("journal.review", map[string]any{"id": drafts[0]})
	code, body := cpa.do("journal.review", map[string]any{"id": drafts[1]})
	if code != 409 {
		t.Fatalf("second pay review = %d, want 409: %v", code, body["detail"])
	}
}

// TestReviewP12MonolithCommandSetsSeparateDuties: no position's Monolith
// command set holds payables recording together with payment or bank
// reconciliation (BL-31).
func TestReviewP12MonolithCommandSetsSeparateDuties(t *testing.T) {
	ids := make([]string, 0, len(positions.POSITIONS))
	for id := range positions.POSITIONS {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		for _, human := range []bool{false, true} {
			pos := positions.POSITIONS[id]
			pos.IsHuman = human
			granted := map[string]bool{}
			for _, c := range positions.MonolithCommands(pos) {
				granted[c] = true
			}
			if id == "FINANCE_MANAGER" {
				granted["bill.void"], granted["bill.reject"] = true, true
			}
			if err := workflow.ValidateDutySeparation(granted); err != nil {
				t.Errorf("%s (human=%v): %v", id, human, err)
			}
		}
	}
}

// TestReviewP12PayablesAccountantRecordsBills: the finance manager can no
// longer record a bill; the payables accountant records it through a
// payables-only view of the Monolith.
func TestReviewP12PayablesAccountantRecordsBills(t *testing.T) {
	base := reviewServer(t)
	bill := map[string]any{"vendor": "Acme Supplies", "reference": "INV-P12", "dueDate": "2026-11-15",
		"expenseAccountCode": "6250", "amount": 75}
	code, body := agentCaller(t, base, "finance-manager-01").do("bill.create", bill)
	if code != 403 {
		t.Fatalf("finance manager bill.create = %d, want 403: %v", code, body["detail"])
	}
	clerk := agentCaller(t, base, "ap-clerk-01")
	view := clerk.workspace()
	for key := range view {
		switch key {
		case "revision", "period", "isPeriodLocked", "payables":
		default:
			t.Fatalf("payables accountant sees workspace key %q", key)
		}
	}
	out := clerk.must("bill.create", bill)
	if _, ok := out["journalEntries"]; ok {
		t.Fatalf("command response shows the ledger to the payables accountant")
	}
	if code, _ := clerk.do("bill.pay", map[string]any{"id": "BILL-X"}); code != 403 {
		t.Fatalf("payables accountant bill.pay = %d, want 403", code)
	}
	resp, _ := doJSON(t, http.MethodGet, base+"/api/v1/monolith/trial-balance", apitest.Token("ap-clerk-01"), "", nil)
	if resp.StatusCode != 403 {
		t.Fatalf("payables accountant trial balance = %d, want 403", resp.StatusCode)
	}
	full := agentCaller(t, base, "finance-manager-01").workspace()
	ws := cpaPosts(t, base, full, "bill.create")
	found := false
	for _, raw := range ws["payables"].([]any) {
		if raw.(map[string]any)["reference"] == "INV-P12" {
			found = true
		}
	}
	if !found {
		t.Fatalf("the recorded bill is missing after the CPA posted it")
	}
}

// TestReviewP12ReceivablesAndPayablesFlow replays the monolith_flow_ar_ap
// recording under the separated duties: the payables accountant records the
// bill, a human posts it, the founder approves it and the finance manager
// pays it, with the recording's refusals.
func TestReviewP12ReceivablesAndPayablesFlow(t *testing.T) {
	base := reviewServer(t)
	fm := humanCaller(t, base, "fm-human")
	founder := humanCaller(t, base, "founder-director-01")
	cpa := humanCaller(t, base, "cpa-griffin")
	expect := func(c *wsCaller, action string, payload map[string]any, want int, detail string) {
		t.Helper()
		code, body := c.do(action, payload)
		if code != want {
			t.Fatalf("%s = %d, want %d: %v", action, code, want, body["detail"])
		}
		if d, _ := body["detail"].(string); detail != "" && !strings.Contains(d, detail) {
			t.Fatalf("%s detail = %q, want %s", action, d, detail)
		}
	}

	ws := fm.must("invoice.create", map[string]any{"customer": "Halcyon Data Ltd", "amount": "123.45",
		"dueDate": "2026-11-15", "revenueAccountCode": "4010"})
	invoiceID := lastID(t, ws, "receivables")
	fm.must("invoice.collect", map[string]any{"id": invoiceID})
	expect(fm, "invoice.collect", map[string]any{"id": invoiceID}, 409, "ALREADY_PAID")

	clerk := agentCaller(t, base, "ap-clerk-01")
	clerk.must("bill.create", map[string]any{"vendor": "Cooley LLP", "reference": "CLY-90001",
		"dueDate": "2026-11-20", "expenseAccountCode": "6250", "amount": 800})
	ws = cpaPosts(t, base, cpa.workspace(), "bill.create")
	billID := lastID(t, ws, "payables")
	expect(fm, "bill.pay", map[string]any{"id": billID}, 409, "INVALID_BILL_STATE")
	founder.must("bill.approve", map[string]any{"id": billID})
	expect(founder, "bill.approve", map[string]any{"id": billID}, 409, "INVALID_BILL_STATE")
	ws = fm.must("bill.pay", map[string]any{"id": billID})
	if s := wsFind(t, ws, "payables", billID)["status"]; s != "Paid" {
		t.Fatalf("bill status = %v, want Paid", s)
	}
	expect(fm, "bill.pay", map[string]any{"id": billID}, 409, "INVALID_BILL_STATE")
	expect(founder, "journal.create", map[string]any{"memo": "x", "lines": []any{}}, 403, "COMMAND_NOT_AUTHORIZED")
	expect(founder, "bill.pay", map[string]any{"id": billID}, 403, "COMMAND_NOT_AUTHORIZED")
	expect(cpa, "invoice.create", map[string]any{"customer": "x", "amount": 1, "dueDate": "2026-11-15", "revenueAccountCode": "4010"}, 403, "COMMAND_NOT_AUTHORIZED")
	expect(fm, "bill.create", map[string]any{"vendor": "x", "reference": "y", "dueDate": "2026-11-20", "expenseAccountCode": "6250", "amount": 1}, 403, "COMMAND_NOT_AUTHORIZED")

	resp, tb := doJSON(t, http.MethodGet, base+"/api/v1/monolith/trial-balance", "", cpa.cookie, nil)
	if resp.StatusCode != 200 || tb["balanced"] != true {
		t.Fatalf("trial balance = %d %v, want balanced", resp.StatusCode, tb["balanced"])
	}
}

// recordedBill has the payables accountant record a bill and the CPA post it.
func recordedBill(t *testing.T, base string, payload map[string]any) string {
	t.Helper()
	agentCaller(t, base, billRecorder).must("bill.create", payload)
	ws := cpaPosts(t, base, humanCaller(t, base, "cpa-griffin").workspace(), "bill.create")
	return lastID(t, ws, "payables")
}

// TestReviewP13VoidReversesItsOwnEntry: two bills from one vendor with one
// invoice reference (a recorded duplicate override). Voiding each reverses
// that bill's own entry, once.
func TestReviewP13VoidReversesItsOwnEntry(t *testing.T) {
	base := reviewServer(t)
	first := recordedBill(t, base, map[string]any{"vendor": "Dup Co", "reference": "DUP-1", "dueDate": "2026-11-15",
		"expenseAccountCode": "6250", "amount": 500})
	second := recordedBill(t, base, map[string]any{"vendor": "Dup Co", "reference": "DUP-1", "dueDate": "2026-11-15",
		"expenseAccountCode": "6250", "amount": 100,
		"duplicateOverride": map[string]any{"reason": "second delivery on the same invoice"}})
	fm := humanCaller(t, base, "fm-human")
	start := postedNet(t, fm.workspace(), "2010")

	ws := fm.must("bill.void", map[string]any{"id": second, "reason": "entered twice"})
	if got := postedNet(t, ws, "2010") - start; got != 100 {
		t.Fatalf("voiding the 100 bill moved 2010 by %v, want +100", got)
	}
	ws = fm.must("bill.void", map[string]any{"id": first, "reason": "disputed"})
	if got := postedNet(t, ws, "2010") - start; got != 600 {
		t.Fatalf("voiding both bills moved 2010 by %v, want +600", got)
	}
	a := wsFind(t, ws, "payables", first)["voidedOriginalEntryId"]
	b := wsFind(t, ws, "payables", second)["voidedOriginalEntryId"]
	if a == nil || a == b {
		t.Fatalf("voids reversed entries %v and %v, want two different originals", a, b)
	}
}

// TestReviewP14BankExceptionNeedsTheCounterparty: a payment to one vendor no
// longer clears another vendor's bill of the same amount.
func TestReviewP14BankExceptionNeedsTheCounterparty(t *testing.T) {
	base := reviewServer(t)
	other := recordedBill(t, base, map[string]any{"vendor": "Snowflake Inc.", "reference": "SNW-1", "dueDate": "2026-11-15",
		"expenseAccountCode": "6250", "amount": 4200})
	founder := humanCaller(t, base, "founder-director-01")
	founder.must("bill.approve", map[string]any{"id": other})
	fm := humanCaller(t, base, "fm-human")
	code, body := fm.do("bank.exception", map[string]any{"id": "BF-906"})
	if code != 409 || !strings.Contains(fmt.Sprint(body["detail"]), "COUNTERPARTY_UNMATCHED") {
		t.Fatalf("bank.exception with another vendor's bill = %d %v, want 409 COUNTERPARTY_UNMATCHED", code, body["detail"])
	}
	if s := wsFind(t, fm.workspace(), "payables", other)["status"]; s != "Approved" {
		t.Fatalf("other vendor's bill = %v, want still Approved", s)
	}
	mine := recordedBill(t, base, map[string]any{"vendor": "Delaware Secretary of State", "reference": "DE-FT-Q4",
		"dueDate": "2026-11-15", "expenseAccountCode": "6250", "amount": 4200})
	founder.must("bill.approve", map[string]any{"id": mine})
	ws := fm.must("bank.exception", map[string]any{"id": "BF-906"})
	if s := wsFind(t, ws, "payables", mine)["status"]; s != "Paid" {
		t.Fatalf("named vendor's bill = %v, want Paid", s)
	}
	if s := wsFind(t, ws, "payables", other)["status"]; s != "Approved" {
		t.Fatalf("other vendor's bill = %v, want Approved", s)
	}
	if s := wsFind(t, ws, "bankItems", "BF-906")["status"]; s != "Matched" {
		t.Fatalf("bank item = %v, want Matched", s)
	}
}

// TestReviewP15EscalatedVoucherNeedsTheCPA: once a reviewer's approval
// escalates a voucher to AWAITING_CPA, a second controller with a higher
// limit cannot post it; only the CPA can.
func TestReviewP15EscalatedVoucherNeedsTheCPA(t *testing.T) {
	principals := append([]testPrincipal{}, counterexamplePrincipals...)
	hooks := &apitest.Hooks{}
	base, provision := newTestServer(t, apitest.Options{
		FixedNow: time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC), DataDir: t.TempDir(), Case: "review-p15",
		Principals: principals, Hooks: hooks,
	})
	// A human controller whose limit covers the voucher. No API sets a
	// limit, so the test seeds the principal directly.
	st := hooks.Store.(store.Store)
	if err := st.SeedPrincipals(context.Background(), []store.Principal{{PrincipalKey: "controller-human",
		DisplayName: "Controller", PositionID: "GL_ACCOUNTANT", IsHuman: true, Status: "ACTIVE",
		MaxAutoApproveFuncAmount: "25000.0000", MinConfidenceThreshold: "0.0000", CreatedAt: 1}}); err != nil {
		t.Fatalf("seed controller: %v", err)
	}
	hash, err := app.HashPassword("pw")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.ProvisionPrincipal(context.Background(), store.ProvisionPrincipalCommand{
		Principal:    store.Principal{PrincipalKey: "controller-human", DisplayName: "Controller", PositionID: "GL_ACCOUNTANT", CreatedAt: 1},
		PasswordHash: hash, EventDetail: "test",
	}); err != nil {
		t.Fatalf("controller password: %v", err)
	}
	for _, p := range principals {
		pw := ""
		if p.IsHuman {
			pw = "pw"
		}
		if err := provision(context.Background(), p.PrincipalKey, pw); err != nil {
			t.Fatalf("provision %s: %v", p.PrincipalKey, err)
		}
	}
	jid := submittedVoucher(t, base, "P15 escalation")
	glCookie, glCSRF := humanSession(t, base, "gl-human")
	if code, body := humanPostBody(t, base+"/api/v1/vouchers/"+jid+"/approve", glCookie, glCSRF); code != 200 {
		t.Fatalf("first approval: %d %s", code, body)
	}
	status := func() any {
		resp, out := doJSON(t, http.MethodGet, base+"/api/v1/vouchers/"+jid, "", glCookie, nil)
		if resp.StatusCode != 200 {
			t.Fatalf("read voucher: %d", resp.StatusCode)
		}
		return out["voucher"].(map[string]any)["status"]
	}
	if s := status(); s != "AWAITING_CPA" {
		t.Fatalf("status after the first approval = %v, want AWAITING_CPA", s)
	}
	ccCookie, ccCSRF := humanSession(t, base, "controller-human")
	code, body := humanPostBody(t, base+"/api/v1/vouchers/"+jid+"/approve", ccCookie, ccCSRF)
	if code == 200 || !strings.Contains(body, "CPA_REVIEW_REQUIRED") {
		t.Fatalf("controller approval of an escalated voucher = %d %s, want a CPA_REVIEW_REQUIRED refusal", code, body)
	}
	if s := status(); s != "AWAITING_CPA" {
		t.Fatalf("status after the controller's attempt = %v, want AWAITING_CPA", s)
	}
	cpaCookie, cpaCSRF := humanSession(t, base, "cpa-griffin")
	if code, body := humanPostBody(t, base+"/api/v1/vouchers/"+jid+"/approve", cpaCookie, cpaCSRF); code != 200 {
		t.Fatalf("CPA approval: %d %s", code, body)
	}
	if s := status(); s != "POSTED" {
		t.Fatalf("status after the CPA = %v, want POSTED", s)
	}
}

// putAccount sends a chart-of-accounts change as a human session.
func putAccount(t *testing.T, base, cookie, csrf, entity, code string, body map[string]any) (int, map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPut, base+"/api/v1/entities/"+entity+"/chart-of-accounts/"+code, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Cookie", cookie)
	req.Header.Set("X-CSRF-Token", csrf)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("put account: %v", err)
	}
	defer resp.Body.Close()
	out := map[string]any{}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

// TestReviewP110ChartChangesArePersonsAndGuarded: an agent cannot change the
// chart; a person cannot change the type of an account with posted lines,
// nor write to an unknown entity; every change leaves an audit row.
func TestReviewP110ChartChangesArePersonsAndGuarded(t *testing.T) {
	principals := append(append([]testPrincipal{}, counterexamplePrincipals...),
		testPrincipal{PrincipalKey: "finance-manager-01", PositionID: "FINANCE_MANAGER", DisplayName: "Finance Manager Bot (財務經理)", IsHuman: false},
		testPrincipal{PrincipalKey: "fm-human", PositionID: "FINANCE_MANAGER", DisplayName: "Finance manager operator", IsHuman: true})
	base, provision := findingServer(t, principals)
	for _, p := range principals {
		pw := ""
		if p.IsHuman {
			pw = "pw"
		}
		if err := provision(context.Background(), p.PrincipalKey, pw); err != nil {
			t.Fatalf("provision %s: %v", p.PrincipalKey, err)
		}
	}
	req, _ := http.NewRequest(http.MethodPut, base+"/api/v1/entities/AU-OPC-01/chart-of-accounts/6998",
		strings.NewReader(`{"account_name":"Bot account"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apitest.Token("finance-manager-01"))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("agent chart change = %d, want 403", resp.StatusCode)
	}

	// Post a voucher on 1420 so the account carries posted lines.
	jid := submittedVoucher(t, base, "P110 posted line")
	for _, key := range []string{"gl-human", "cpa-griffin"} {
		c, x := humanSession(t, base, key)
		if code, body := humanPostBody(t, base+"/api/v1/vouchers/"+jid+"/approve", c, x); code != 200 {
			t.Fatalf("%s approval: %d %s", key, code, body)
		}
	}
	cookie, csrf := humanSession(t, base, "fm-human")
	resp2, chart := doJSON(t, http.MethodGet, base+"/api/v1/entities/AU-OPC-01/chart-of-accounts", "", cookie, nil)
	if resp2.StatusCode != 200 {
		t.Fatalf("chart: %d", resp2.StatusCode)
	}
	var acct map[string]any
	for _, raw := range chart["accounts"].([]any) {
		if a := raw.(map[string]any); a["account_code"] == "1420" {
			acct = a
		}
	}
	if acct == nil {
		t.Fatalf("chart has no 1420")
	}
	code, out := putAccount(t, base, cookie, csrf, "AU-OPC-01", "1420", map[string]any{"account_type": "EXPENSE", "fs_category": "OPEX"})
	if code != 400 || !strings.Contains(fmt.Sprint(out["detail"]), "ACCOUNT_IN_USE") {
		t.Fatalf("type change on a posted account = %d %v, want 400 ACCOUNT_IN_USE", code, out["detail"])
	}
	code, out = putAccount(t, base, cookie, csrf, "AU-OPC-01", "1420", map[string]any{
		"account_name": "Prepayments (renamed)", "account_type": acct["account_type"], "normal_balance": acct["normal_balance"],
		"fs_category": acct["fs_category"], "is_control_account": acct["is_control_account"]})
	if code != 200 {
		t.Fatalf("rename of a posted account = %d %v, want 200", code, out)
	}
	if code, out = putAccount(t, base, cookie, csrf, "NO-SUCH-01", "6990", map[string]any{"account_name": "x"}); code != 404 {
		t.Fatalf("unknown entity = %d %v, want 404", code, out)
	}
	resp3, activity := doJSON(t, http.MethodGet, base+"/api/v1/audit/agent-activity?entity_code=AU-OPC-01", "", cookie, nil)
	if resp3.StatusCode != 200 {
		t.Fatalf("audit: %d", resp3.StatusCode)
	}
	audited := 0
	for _, raw := range activity["activity"].([]any) {
		if raw.(map[string]any)["tool"] == "rest:put_account" {
			audited++
		}
	}
	if audited != 1 {
		t.Fatalf("put_account audit rows = %d, want 1 (the rename)", audited)
	}
}

// TestReviewP112MonolithFindingsOnTheRESTSurface: REQ-0035 review P1-12. The
// business-logic fixes the domain tests pin are exercised where production
// runs them, on /monolith/commands. BL-09, BL-10, BL-31 and BL-33 are pinned
// by the P0-1, P1-2, P1-3 and P1-4 tests above; this covers BL-11, BL-32 and
// BL-35.
func TestReviewP112MonolithFindingsOnTheRESTSurface(t *testing.T) {
	base := reviewServer(t)
	fm := humanCaller(t, base, "fm-human")

	// BL-11: an asset with no capitalization posting is never depreciated.
	fm.must("asset.register", map[string]any{"name": "Uncapitalized server", "category": "Compute Cluster",
		"costBasis": 1200, "usefulLifeMonths": 12})
	code, body := fm.do("asset.depreciate", map[string]any{})
	if code != 409 || !strings.Contains(fmt.Sprint(body["detail"]), "ASSET_NOT_CAPITALIZED") {
		t.Fatalf("BL-11 depreciation = %d %v, want 409 ASSET_NOT_CAPITALIZED", code, body["detail"])
	}

	// BL-32: a second bill on one vendor and invoice reference needs a
	// recorded override.
	recordedBill(t, base, map[string]any{"vendor": "Dup Vendor", "reference": "DV-1", "dueDate": "2026-11-15",
		"expenseAccountCode": "6250", "amount": 90})
	code, body = agentCaller(t, base, billRecorder).do("bill.create", map[string]any{"vendor": "Dup Vendor",
		"reference": "DV-1", "dueDate": "2026-11-15", "expenseAccountCode": "6250", "amount": 90})
	if code == 200 || !strings.Contains(fmt.Sprint(body["detail"]), "DUPLICATE_BILL") {
		t.Fatalf("BL-32 duplicate = %d %v, want DUPLICATE_BILL", code, body["detail"])
	}

	// BL-35: aging derives from the due date at the period end, whatever
	// the stored bucket says.
	ws := fm.must("invoice.create", map[string]any{"customer": "Late Payer", "amount": 300,
		"dueDate": "2026-08-15", "revenueAccountCode": "4010"})
	inv := wsFind(t, ws, "receivables", lastID(t, ws, "receivables"))
	if inv["agingBucket"] == "Current" || inv["status"] != "Overdue" {
		t.Fatalf("BL-35 aging of an invoice due 2026-08-15 = %v/%v, want overdue", inv["agingBucket"], inv["status"])
	}
}

// REQ-0035 review P1-13: an agent works in AU-OPC-01 only. Another entity in
// the path, the query or the body is refused, a list with no entity filter
// shows the desktop entity only, and another entity's voucher addressed by
// id is refused. The CPA, a person, still reads the group.
func TestReviewP113AgentsStayInTheirEntity(t *testing.T) {
	base := reviewServer(t)
	cookie, _ := humanSession(t, base, "cpa-griffin")
	resp, out := doJSON(t, http.MethodGet, base+"/api/v1/vouchers", "", cookie, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("cpa list: %d %v", resp.StatusCode, out)
	}
	other, otherEntity := "", ""
	for _, v := range out["vouchers"].([]any) {
		row := v.(map[string]any)
		if e, _ := row["entity_code"].(string); e != "AU-OPC-01" {
			other, otherEntity = row["journal_id"].(string), e
			break
		}
	}
	if other == "" {
		t.Fatal("the seed has no voucher outside AU-OPC-01 to probe with")
	}

	agent := apitest.Token("finance-manager-01")
	for _, path := range []string{
		"/api/v1/entities/" + otherEntity + "/chart-of-accounts",
		"/api/v1/entities/" + otherEntity + "/periods",
		"/api/v1/reporting/" + otherEntity + "/2026-10",
		"/api/v1/vouchers?entity_code=" + otherEntity,
		"/api/v1/ledger/trial-balance?entity_code=" + otherEntity + "&period=2026-10",
		"/api/v1/vouchers/" + other,
	} {
		resp, out := doJSON(t, http.MethodGet, base+path, agent, "", nil)
		if resp.StatusCode != 403 || !strings.HasPrefix(fmt.Sprint(out["detail"]), "ENTITY_OUT_OF_SCOPE") {
			t.Errorf("agent GET %s = %d %v, want 403 ENTITY_OUT_OF_SCOPE", path, resp.StatusCode, out)
		}
	}
	resp, out = doJSON(t, http.MethodGet, base+"/api/v1/vouchers", agent, "", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("agent list: %d %v", resp.StatusCode, out)
	}
	for _, v := range out["vouchers"].([]any) {
		if e := v.(map[string]any)["entity_code"]; e != "AU-OPC-01" {
			t.Fatalf("agent's unfiltered list shows %v", e)
		}
	}
	resp, out = doJSON(t, http.MethodGet, base+"/api/v1/ledger/journals", agent, "", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("agent journals: %d %v", resp.StatusCode, out)
	}
	for _, v := range out["journals"].([]any) {
		if e := v.(map[string]any)["entity_code"]; e != "AU-OPC-01" {
			t.Fatalf("agent's journal ledger shows %v", e)
		}
	}

	draft := prepaidDraft("P113 other entity")
	draft["entity_code"] = otherEntity
	resp, out = doJSON(t, http.MethodPost, base+"/api/v1/vouchers", apitest.Token("ap-clerk-01"), "", draft)
	if resp.StatusCode != 403 || !strings.HasPrefix(fmt.Sprint(out["detail"]), "ENTITY_OUT_OF_SCOPE") {
		t.Errorf("agent voucher in %s = %d %v, want 403 ENTITY_OUT_OF_SCOPE", otherEntity, resp.StatusCode, out)
	}
	if status, got := postMultipart(t, base+"/api/v1/documents", apitest.Token("ap-clerk-01"), "bill.pdf", "%PDF-1.4 bill",
		map[string]string{"entity_code": otherEntity, "doc_type": "BILL"}); status != 403 || !strings.HasPrefix(fmt.Sprint(got["detail"]), "ENTITY_OUT_OF_SCOPE") {
		t.Errorf("agent document in %s = %d %v, want 403 ENTITY_OUT_OF_SCOPE", otherEntity, status, got)
	}

	resp, out = doJSON(t, http.MethodGet, base+"/api/v1/vouchers/"+other, "", cookie, nil)
	if resp.StatusCode != 200 {
		t.Errorf("cpa reads %s's voucher = %d %v, want 200", otherEntity, resp.StatusCode, out)
	}
}

// REQ-0035 review P2-2: a Monolith journal that allocates the same bill on
// two lines is refused, so one entry cannot settle a bill twice.
func TestReviewP22MonolithAllocationsAccumulate(t *testing.T) {
	base := reviewServer(t)
	billID := approvedBill(t, base, "INV-P22", 100)
	agent := agentCaller(t, base, "finance-manager-01")
	code, body := agent.do("journal.create", map[string]any{
		"memo": "Settle twice", "reference": "PAY-P22", "date": "2026-10-20",
		"lines": []any{
			map[string]any{"accountCode": "2010", "debit": 100, "allocation": map[string]any{"documentId": billID, "amount": 100}},
			map[string]any{"accountCode": "2010", "debit": 100, "allocation": map[string]any{"documentId": billID, "amount": 100}},
			map[string]any{"accountCode": "1010", "credit": 200},
		},
	})
	if code == 200 || !strings.Contains(fmt.Sprint(body["detail"]), "INVALID_ALLOCATION") {
		t.Fatalf("bill allocated twice = %d %v, want INVALID_ALLOCATION", code, body["detail"])
	}
}

// REQ-0035 review P2-7: ticking a close checklist item attests the step was
// done, so an agent cannot tick it; a person can.
func TestReviewP27CloseChecklistIsAPersons(t *testing.T) {
	principals := append(append([]testPrincipal{}, reviewPrincipals...),
		testPrincipal{PrincipalKey: "gl-chief-01", PositionID: "GL_ACCOUNTANT", DisplayName: "GL Bot", IsHuman: false})
	base, provision := findingServer(t, principals)
	for _, p := range principals {
		pw := ""
		if p.IsHuman {
			pw = "pw"
		}
		if err := provision(context.Background(), p.PrincipalKey, pw); err != nil {
			t.Fatalf("provision %s: %v", p.PrincipalKey, err)
		}
	}
	code, body := agentCaller(t, base, "gl-chief-01").do("close.checklist", map[string]any{"id": "CLS-03"})
	if code != 403 || !strings.Contains(fmt.Sprint(body["detail"]), "HUMAN_REVIEW_REQUIRED") {
		t.Fatalf("agent ticks a close step = %d %v, want 403 HUMAN_REVIEW_REQUIRED", code, body["detail"])
	}
	ws := humanCaller(t, base, "cpa-griffin").must("close.checklist", map[string]any{"id": "CLS-03"})
	if wsFind(t, ws, "closeChecklist", "CLS-03")["completed"] == nil {
		t.Fatal("person's tick did not record")
	}
}

// REQ-0035 review P2-8: a duplicate-bill override records the principal who
// sent it, not a key the payload names.
func TestReviewP28DuplicateOverrideRecordsTheActor(t *testing.T) {
	base := reviewServer(t)
	recordedBill(t, base, map[string]any{"vendor": "Acme Supplies", "reference": "DUP-P28", "dueDate": "2026-11-15",
		"expenseAccountCode": "6250", "amount": 80})
	agent := agentCaller(t, base, billRecorder)
	out := agent.must("bill.create", map[string]any{"vendor": "Acme Supplies", "reference": "DUP-P28", "dueDate": "2026-11-15",
		"expenseAccountCode": "6250", "amount": 80,
		"duplicateOverride": map[string]any{"reason": "second delivery", "by_principal_key": "founder-director-01"}})
	ws := cpaPosts(t, base, out, "bill.create")
	bill := wsFind(t, ws, "payables", lastID(t, ws, "payables"))
	ov, _ := bill["duplicateOverride"].(map[string]any)
	if ov == nil || ov["by_principal_key"] != billRecorder {
		t.Fatalf("override = %v, want decided by %s, not the payload's founder", ov, billRecorder)
	}
}

// REQ-0035 review P2-9: a bill records its creator, and a bill whose creator
// is unknown cannot be approved, instead of skipping the maker-checker check.
func TestReviewP29BillApprovalNeedsAKnownCreator(t *testing.T) {
	hooks := &apitest.Hooks{}
	base, provision := newTestServer(t, apitest.Options{
		FixedNow: time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC), DataDir: t.TempDir(), Case: "review-p29",
		Principals: reviewPrincipals, Hooks: hooks,
	})
	for _, p := range reviewPrincipals {
		pw := ""
		if p.IsHuman {
			pw = "pw"
		}
		if err := provision(context.Background(), p.PrincipalKey, pw); err != nil {
			t.Fatal(err)
		}
	}
	billID := recordedBill(t, base, map[string]any{"vendor": "Acme Supplies", "reference": "P29", "dueDate": "2026-11-15",
		"expenseAccountCode": "6250", "amount": 70})
	st := hooks.Store.(store.Store)
	ctx := context.Background()
	payload, receipts, rev, err := st.LoadWorkspace(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var ws map[string]any
	if err := json.Unmarshal(payload, &ws); err != nil {
		t.Fatal(err)
	}
	if b := wsFind(t, ws, "payables", billID); b["createdByPrincipalKey"] != billRecorder {
		t.Fatalf("bill creator = %v, want %s", b["createdByPrincipalKey"], billRecorder)
	}
	// Strip what names the creator, as for a bill recorded before this fix
	// whose audit row is gone.
	delete(wsFind(t, ws, "payables", billID), "createdByPrincipalKey")
	logs, _ := ws["auditLogs"].([]any)
	kept := []any{}
	for _, raw := range logs {
		if m, _ := raw.(map[string]any); m != nil && m["action"] == "Record Bill" && m["targetId"] == billID {
			continue
		}
		kept = append(kept, raw)
	}
	ws["auditLogs"] = kept
	edited, _ := json.Marshal(ws)
	if ok, err := st.SaveWorkspace(ctx, store.SaveWorkspaceCommand{ExpectedRevision: rev, Payload: edited, Receipts: receipts}); err != nil || !ok {
		t.Fatalf("save workspace: %v %v", ok, err)
	}
	code, body := humanCaller(t, base, "founder-director-01").do("bill.approve", map[string]any{"id": billID})
	if code != 409 || !strings.Contains(fmt.Sprint(body["detail"]), "SOD_CREATOR_UNKNOWN") {
		t.Fatalf("approve a bill with no known creator = %d %v, want 409 SOD_CREATOR_UNKNOWN", code, body["detail"])
	}
}

// REQ-0035 review P2-10: the personal expense split's evidence must be a
// document uploaded to the entity; the reference defaulted to a sample URI
// and took any text.
func TestReviewP210SplitNeedsRealEvidence(t *testing.T) {
	base := reviewServer(t)
	ap := apitest.Token("ap-clerk-01")
	doc := uploadMultipart(t, base+"/api/v1/documents", ap, "receipt.pdf", "%PDF-1.4 receipt",
		map[string]string{"entity_code": "AU-OPC-01", "doc_type": "RECEIPT"})
	docID := fmt.Sprint(doc["document_id"])
	if d, ok := doc["document"].(map[string]any); ok {
		docID = fmt.Sprint(d["document_id"])
	}
	split := func(evidence string) (int, map[string]any) {
		body := map[string]any{"entity_code": "AU-OPC-01", "expense_description": "Founder phone",
			"gross_amount_paid": "1100.0000", "tax_rate": "0.10", "business_use_pct": "0.60"}
		if evidence != "" {
			body["evidence_uri"] = evidence
		}
		resp, out := doJSON(t, http.MethodPost, base+"/api/v1/webhooks/personal-expense-split", ap, "", body)
		return resp.StatusCode, out
	}
	if code, out := split(""); code != 400 || !strings.HasPrefix(fmt.Sprint(out["detail"]), "EVIDENCE_REQUIRED") {
		t.Errorf("split with no evidence = %d %v, want 400 EVIDENCE_REQUIRED (no default receipt)", code, out["detail"])
	}
	if code, out := split("s3://agentic-evidence-vault/2026/10/mixed-receipt-101.pdf"); code != 400 ||
		!strings.HasPrefix(fmt.Sprint(out["detail"]), "EVIDENCE_NOT_FOUND") {
		t.Errorf("split with free-text evidence = %d %v, want 400 EVIDENCE_NOT_FOUND", code, out["detail"])
	}
	if code, out := split(docID); code != 200 {
		t.Errorf("split with an uploaded receipt %s = %d %v, want 200", docID, code, out)
	}
}

// REQ-0035 review P2-13: without an Idempotency-Key two identical vouchers
// are two vouchers; with one, a resend replays the first, and the same key
// with another payload is refused.
func TestReviewP213IdempotencyKeyDecidesReplays(t *testing.T) {
	base := reviewServer(t)
	agent := apitest.Token("ap-clerk-01")
	ids := map[string]bool{}
	for i := 0; i < 2; i++ {
		resp, out := doJSON(t, http.MethodPost, base+"/api/v1/vouchers", agent, "", prepaidDraft("P213 same content"))
		if resp.StatusCode != 200 {
			t.Fatalf("create: %d %v", resp.StatusCode, out)
		}
		ids[voucherID(t, out)] = true
	}
	if len(ids) != 2 {
		t.Fatalf("two identical vouchers without a key = %d vouchers, want 2", len(ids))
	}
	_, first := doJSONKey(t, http.MethodPost, base+"/api/v1/vouchers", agent, "", "p213-key", prepaidDraft("P213 keyed"))
	_, again := doJSONKey(t, http.MethodPost, base+"/api/v1/vouchers", agent, "", "p213-key", prepaidDraft("P213 keyed"))
	if voucherID(t, first) != voucherID(t, again) {
		t.Fatalf("keyed resend made %s, want the first %s", voucherID(t, again), voucherID(t, first))
	}
	resp, out := doJSONKey(t, http.MethodPost, base+"/api/v1/vouchers", agent, "", "p213-key", prepaidDraft("P213 other content"))
	if resp.StatusCode != 409 || !strings.HasPrefix(fmt.Sprint(out["detail"]), "IDEMPOTENCY_KEY_REUSED") {
		t.Fatalf("same key, other payload = %d %v, want 409 IDEMPOTENCY_KEY_REUSED", resp.StatusCode, out)
	}
}

// REQ-0035 review P2-17: unreadable workspace receipts refuse the command
// instead of running it as if no receipt existed.
func TestReviewP217CorruptReceiptsFailClosed(t *testing.T) {
	hooks := &apitest.Hooks{}
	base, provision := newTestServer(t, apitest.Options{
		FixedNow: time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC), DataDir: t.TempDir(), Case: "review-p217",
		Principals: reviewPrincipals, Hooks: hooks,
	})
	for _, p := range reviewPrincipals {
		pw := ""
		if p.IsHuman {
			pw = "pw"
		}
		if err := provision(context.Background(), p.PrincipalKey, pw); err != nil {
			t.Fatal(err)
		}
	}
	cpa := humanCaller(t, base, "cpa-griffin")
	cpa.workspace()
	st := hooks.Store.(store.Store)
	ctx := context.Background()
	payload, _, rev, err := st.LoadWorkspace(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := st.SaveWorkspace(ctx, store.SaveWorkspaceCommand{ExpectedRevision: rev, Payload: payload,
		Receipts: []byte(`{"broken":`)}); err != nil || !ok {
		t.Fatalf("save: %v %v", ok, err)
	}
	code, body := cpa.do("preferences.update", map[string]any{"theme": "dark"})
	if code != 500 || !strings.Contains(fmt.Sprint(body["detail"]), "WORKSPACE_RECEIPTS_CORRUPT") {
		t.Fatalf("command with corrupt receipts = %d %v, want 500 WORKSPACE_RECEIPTS_CORRUPT", code, body["detail"])
	}
}

// REQ-0035 review P2-22 (SRC-0033): only a person closes an exception. The
// queue lists an agent's proposal beside the OPEN exception; an agent
// cannot close it over REST, and a person confirms the proposal.
func TestReviewP222OnlyAPersonClosesAnException(t *testing.T) {
	hooks := &apitest.Hooks{}
	base, provision := newTestServer(t, apitest.Options{
		FixedNow: time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC), DataDir: t.TempDir(), Case: "review-p222",
		Principals: reviewPrincipals, Hooks: hooks,
	})
	for _, p := range reviewPrincipals {
		pw := ""
		if p.IsHuman {
			pw = "pw"
		}
		if err := provision(context.Background(), p.PrincipalKey, pw); err != nil {
			t.Fatal(err)
		}
	}
	st := hooks.Store.(store.Store)
	ctx := context.Background()
	if _, err := st.RaiseException(ctx, store.RaiseExceptionCommand{Record: store.Exception{
		ExceptionID: "EXC-P222", EntityCode: "AU-OPC-01", Subject: "unknown vendor",
		RaisedByPrincipalKey: "finance-manager-01", RaisedByPosition: "FINANCE_MANAGER"}, At: "2026-10-20T09:00:00+00:00"}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := st.ProposeExceptionResolution(ctx, store.ProposeExceptionResolutionCommand{Proposal: store.ExceptionProposal{
		ExceptionID: "EXC-P222", ProposedByPrincipalKey: "finance-manager-01", ProposedByPosition: "FINANCE_MANAGER",
		Note: "booked to 6100"}, At: "2026-10-20T10:00:00+00:00"}); err != nil || !ok {
		t.Fatalf("propose: %v %v", ok, err)
	}

	resolveURL := base + "/api/v1/exceptions/EXC-P222/resolve"
	if resp, _ := doJSON(t, http.MethodPost, resolveURL, apitest.Token("finance-manager-01"), "", map[string]any{"note": "closing it myself"}); resp.StatusCode != 403 {
		t.Fatalf("agent resolve status = %d, want 403", resp.StatusCode)
	}

	cookie, csrf := humanSession(t, base, "cpa-griffin")
	listReq, _ := http.NewRequest(http.MethodGet, base+"/api/v1/exceptions?entity_code=AU-OPC-01&status=OPEN", nil)
	listReq.Header.Set("Cookie", cookie)
	listResp, err := http.DefaultClient.Do(listReq)
	if err != nil {
		t.Fatal(err)
	}
	var list map[string]any
	_ = json.NewDecoder(listResp.Body).Decode(&list)
	listResp.Body.Close()
	if listResp.StatusCode != 200 || !strings.Contains(fmt.Sprint(list), "booked to 6100") {
		t.Fatalf("queue = %d %v, want the OPEN exception with its proposal", listResp.StatusCode, list)
	}

	req, _ := http.NewRequest(http.MethodPost, resolveURL, strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Cookie", cookie)
	req.Header.Set("X-CSRF-Token", csrf)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("person's resolve = %d %v", resp.StatusCode, body)
	}
	exc, _ := body["exception"].(map[string]any)
	if exc["status"] != "RESOLVED" || exc["resolved_by_principal_key"] != "cpa-griffin" || exc["resolution_note"] != "booked to 6100" {
		t.Fatalf("closed exception = %v, want RESOLVED by cpa-griffin with the proposal's note", exc)
	}
	again, _ := http.NewRequest(http.MethodPost, resolveURL, strings.NewReader(`{"note":"again"}`))
	again.Header.Set("Content-Type", "application/json")
	again.Header.Set("Cookie", cookie)
	again.Header.Set("X-CSRF-Token", csrf)
	if r2, err := http.DefaultClient.Do(again); err != nil || r2.StatusCode != 404 {
		t.Fatalf("second resolve of a closed exception = %v %v, want 404", r2.StatusCode, err)
	}
}

// REQ-0035 review P2-23: agents that hold a reviewing position are refused
// at the REST door for every review route.
func TestReviewP223ReviewingAgentsCannotApproveOverREST(t *testing.T) {
	principals := append([]testPrincipal{
		{PrincipalKey: "gl-chief-01", PositionID: "GL_ACCOUNTANT", DisplayName: "GL Chief Bot", IsHuman: false},
	}, reviewPrincipals...)
	base, provision := findingServer(t, principals)
	for _, p := range principals {
		pw := ""
		if p.IsHuman {
			pw = "pw"
		}
		if err := provision(context.Background(), p.PrincipalKey, pw); err != nil {
			t.Fatal(err)
		}
	}
	for _, agent := range []string{"finance-manager-01", "gl-chief-01"} {
		for _, route := range []struct {
			path string
			body map[string]any
		}{
			{"/api/v1/vouchers/jv-any/approve", map[string]any{}},
			{"/api/v1/vouchers/jv-any/reject", map[string]any{"reason": "no"}},
			{"/api/v1/journals/jv-any/review", map[string]any{"action": "APPROVE"}},
		} {
			resp, body := doJSON(t, http.MethodPost, base+route.path, apitest.Token(agent), "", route.body)
			if resp.StatusCode != 403 || !strings.HasPrefix(fmt.Sprint(body["detail"]), "HUMAN_REVIEWER_REQUIRED") {
				t.Errorf("%s %s = %d %v, want 403 HUMAN_REVIEWER_REQUIRED", agent, route.path, resp.StatusCode, body["detail"])
			}
		}
	}
}

// REQ-0035 review P2-25: an upload is capped while it streams, and an
// attachment to someone else's voucher is refused before its body is read.
func TestReviewP225UploadsAreCappedAndOwnerChecked(t *testing.T) {
	principals := []testPrincipal{
		{PrincipalKey: "ap-clerk-01", PositionID: "AP_CLERK", DisplayName: "AP Clerk Bot (應付會計)", IsHuman: false},
		{PrincipalKey: "ap-clerk-02", PositionID: "AP_CLERK", DisplayName: "Second AP Bot", IsHuman: false},
	}
	base, provision := findingServer(t, principals)
	for _, p := range principals {
		if err := provision(context.Background(), p.PrincipalKey, ""); err != nil {
			t.Fatal(err)
		}
	}
	owner := apitest.Token("ap-clerk-01")
	resp, out := doJSON(t, http.MethodPost, base+"/api/v1/vouchers", owner, "", map[string]any{
		"entity_code": "AU-OPC-01", "period": "2026-10", "accounting_date": "2026-10-18", "memo": "p225",
		"lines": []any{
			map[string]any{"account_code": "6100", "debit": "20.0000", "credit": "0.0000"},
			map[string]any{"account_code": "1420", "debit": "0.0000", "credit": "20.0000"},
		},
	})
	if resp.StatusCode != 200 {
		t.Fatalf("create: %d %v", resp.StatusCode, out)
	}
	jid := out["voucher"].(map[string]any)["journal_id"].(string)

	// A stranger's request is refused on ownership, whatever its body.
	req, _ := http.NewRequest(http.MethodPost, base+"/api/v1/vouchers/"+jid+"/attachments", strings.NewReader("not multipart"))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=x")
	req.Header.Set("Authorization", "Bearer "+apitest.Token("ap-clerk-02"))
	stranger, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	stranger.Body.Close()
	if stranger.StatusCode != 403 {
		t.Fatalf("stranger's upload = %d, want 403 before the body is parsed", stranger.StatusCode)
	}

	big := strings.Repeat("x", maxUploadRequestBytes+1024)
	if code, body := postMultipart(t, base+"/api/v1/vouchers/"+jid+"/attachments", owner, "big.txt", big, nil); code != 413 {
		t.Fatalf("oversized attachment = %d %v, want 413", code, body)
	}
	if code, body := postMultipart(t, base+"/api/v1/documents", owner, "big.txt", big, map[string]string{"entity_code": "AU-OPC-01"}); code != 413 {
		t.Fatalf("oversized document = %d %v, want 413", code, body)
	}
}

// REQ-0035 review P2-4: periods are opened by a person; an agent cannot.
func TestReviewP24APersonOpensAPeriod(t *testing.T) {
	base := reviewServer(t)
	url := base + "/api/v1/entities/AU-OPC-01/periods"
	if resp, _ := doJSON(t, http.MethodPost, url, apitest.Token("finance-manager-01"), "", map[string]any{"period_code": "2027-01"}); resp.StatusCode != 403 {
		t.Fatalf("agent opening a period = %d, want 403", resp.StatusCode)
	}
	cookie, csrf := humanSession(t, base, "cpa-griffin")
	open := func(code string) (int, map[string]any) {
		req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(`{"period_code":"`+code+`"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Cookie", cookie)
		req.Header.Set("X-CSRF-Token", csrf)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	code, out := open("2027-01")
	period, _ := out["period"].(map[string]any)
	if code != 200 || period["status"] != "OPEN" || period["period_code"] != "2027-01" {
		t.Fatalf("person opening 2027-01 = %d %v", code, out)
	}
	if code, _ := open("2027-13"); code != 400 {
		t.Fatalf("opening an invalid period = %d, want 400", code)
	}
}

// REQ-0035 review P3-17: an amortization schedule recognizes once per
// period, not once ever, and a workspace saved without preferences takes a
// preferences update.
func TestReviewP317MonolithEdges(t *testing.T) {
	hooks := &apitest.Hooks{}
	base, provision := newTestServer(t, apitest.Options{
		FixedNow: time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC), DataDir: t.TempDir(), Case: "review-p317",
		Principals: reviewPrincipals, Hooks: hooks,
	})
	for _, p := range reviewPrincipals {
		pw := ""
		if p.IsHuman {
			pw = "pw"
		}
		if err := provision(context.Background(), p.PrincipalKey, pw); err != nil {
			t.Fatal(err)
		}
	}
	cpa := humanCaller(t, base, "fm-human")
	cpa.workspace()
	st := hooks.Store.(store.Store)
	ctx := context.Background()
	edit := func(change func(map[string]any)) {
		payload, receipts, rev, err := st.LoadWorkspace(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var state map[string]any
		dec := json.NewDecoder(bytes.NewReader(payload))
		dec.UseNumber()
		if err := dec.Decode(&state); err != nil {
			t.Fatal(err)
		}
		change(state)
		raw, _ := json.Marshal(state)
		if ok, err := st.SaveWorkspace(ctx, store.SaveWorkspaceCommand{ExpectedRevision: rev, Payload: raw, Receipts: receipts}); err != nil || !ok {
			t.Fatalf("save: %v %v", ok, err)
		}
	}
	if code, body := cpa.do("close.amortize", map[string]any{"id": "SCH-DEF-01"}); code != 200 {
		t.Fatalf("first recognition = %d %v", code, body)
	}
	if code, _ := cpa.do("close.amortize", map[string]any{"id": "SCH-DEF-01"}); code != 409 {
		t.Fatalf("second recognition in one period = %d, want 409", code)
	}
	edit(func(state map[string]any) { state["period"] = "2026-11" })
	if code, body := cpa.do("close.amortize", map[string]any{"id": "SCH-DEF-01"}); code != 200 {
		t.Fatalf("next period's recognition = %d %v, want 200", code, body)
	}

	edit(func(state map[string]any) { delete(state, "preferences") })
	if code, body := cpa.do("preferences.update", map[string]any{"theme": "dark"}); code != 200 {
		t.Fatalf("preferences update without preferences = %d %v", code, body)
	}
}
