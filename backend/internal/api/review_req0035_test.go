package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"
	"testing"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/api/apitest"
)

// Regression tests for the REQ-0035 code review (07-reviews, P0 and P1
// findings). Each test names the finding it pins.

var reviewPrincipals = []testPrincipal{
	{PrincipalKey: "finance-manager-01", PositionID: "FINANCE_MANAGER", DisplayName: "Finance Manager Bot (財務經理)", IsHuman: false},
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

// approvedBill has the agent record a bill and the founder approve it.
func approvedBill(t *testing.T, base string, ref string, amount int) string {
	t.Helper()
	agent := agentCaller(t, base, "finance-manager-01")
	out := agent.must("bill.create", map[string]any{
		"vendor": "Acme Supplies", "reference": ref, "dueDate": "2026-11-15",
		"expenseAccountCode": "6250", "amount": amount,
	})
	billID := lastID(t, out, "payables")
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
	agent.must("bill.pay", map[string]any{"id": billID})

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
	if resp.StatusCode != 200 {
		t.Fatalf("upload status = %d: %v", resp.StatusCode, out)
	}
	return out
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
