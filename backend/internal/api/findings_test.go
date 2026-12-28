package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/api/apitest"
)

type testPrincipal = apitest.Principal

func findingServer(t *testing.T, principals []testPrincipal) (string, func(context.Context, string, string) error) {
	t.Helper()
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	return newTestServer(t, apitest.Options{
		FixedNow: now, DataDir: t.TempDir(), Case: "finding-test", Principals: principals, Hooks: &apitest.Hooks{},
	})
}

func doJSON(t *testing.T, method, url, bearer, cookie string, body any) (*http.Response, map[string]any) {
	t.Helper()
	return doJSONKey(t, method, url, bearer, cookie, "", body)
}

// doJSONKey is doJSON with an Idempotency-Key header when key is set
// (REQ-0035 review P2-13).
func doJSONKey(t *testing.T, method, url, bearer, cookie, key string, body any) (*http.Response, map[string]any) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp, out
}

func humanCookie(t *testing.T, base, key, password string) string {
	t.Helper()
	resp, _ := doJSON(t, http.MethodPost, base+"/api/v1/auth/login", "", "", map[string]any{
		"username": key, "password": password,
	})
	if resp.StatusCode != 200 {
		t.Fatalf("login %s: status %d", key, resp.StatusCode)
	}
	for _, c := range resp.Cookies() {
		if c.Name == "aas_session" {
			return "aas_session=" + c.Value
		}
	}
	t.Fatalf("login %s: no session cookie", key)
	return ""
}

func fileMultipart(t *testing.T, filename, content string) (string, io.Reader) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	fw, err := w.CreateFormFile("file", filename)
	if err != nil {
		t.Fatalf("form file: %v", err)
	}
	if _, err := fw.Write([]byte(content)); err != nil {
		t.Fatalf("form write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("form close: %v", err)
	}
	return w.FormDataContentType(), &buf
}

const splitBody = `{"entity_code":"AU-OPC-01","expense_description":"Founder travel mixed with business","gross_amount_paid":"1100.0000","tax_rate":"0.10","business_use_pct":"0.70","evidence_uri":"s3://evidence/travel-101.pdf"}`

// TestBL28IngressReplayIsIdempotent: the same regional ingress payload from
// the same principal/entity is executed once and replays its first outcome.
func TestBL28IngressReplayIsIdempotent(t *testing.T) {
	base, provision := findingServer(t, []testPrincipal{
		{PrincipalKey: "ap-clerk-01", PositionID: "AP_CLERK", DisplayName: "AP Clerk Bot (應付會計)", IsHuman: false},
		{PrincipalKey: "cpa-griffin", PositionID: "CPA_ADVISOR", DisplayName: "Griffin (CPA / External Reviewer)", IsHuman: true},
	})
	ctx := context.Background()
	if err := provision(ctx, "ap-clerk-01", ""); err != nil {
		t.Fatalf("provision agent: %v", err)
	}
	if err := provision(ctx, "cpa-griffin", "pw"); err != nil {
		t.Fatalf("provision human: %v", err)
	}
	token := apitest.Token("ap-clerk-01")
	var split map[string]any
	if err := json.Unmarshal([]byte(splitBody), &split); err != nil {
		t.Fatal(err)
	}
	split["evidence_uri"] = uploadedReceipt(t, base, token)
	first, out1 := doJSONKey(t, http.MethodPost, base+"/api/v1/webhooks/personal-expense-split", token, "", "split-bl28", split)
	if first.StatusCode != 200 {
		t.Fatalf("first split status = %d: %v", first.StatusCode, out1)
	}
	second, out2 := doJSONKey(t, http.MethodPost, base+"/api/v1/webhooks/personal-expense-split", token, "", "split-bl28", split)
	if second.StatusCode != 200 {
		t.Fatalf("same split replay status = %d: %v", second.StatusCode, out2)
	}
	j1 := out1["maker_result"].(map[string]any)["journal_id"]
	j2 := out2["maker_result"].(map[string]any)["journal_id"]
	if j1 != j2 {
		t.Fatalf("replayed split journal = %v, want first %v", j2, j1)
	}
	aje := map[string]any{"entity_code": "AU-OPC-01", "period": "2026-10", "debit_account_code": "6100", "credit_account_code": "2110",
		"amount": "1500.0000", "memo": "Accrued external CPA review fee", "statement_ref": "AP"}
	a1, ao1 := doJSONKey(t, http.MethodPost, base+"/api/v1/reporting/aje", token, "", "aje-bl28", aje)
	a2, ao2 := doJSONKey(t, http.MethodPost, base+"/api/v1/reporting/aje", token, "", "aje-bl28", aje)
	if a1.StatusCode != 200 || a2.StatusCode != 200 {
		t.Fatalf("AJE statuses = %d/%d: %v %v", a1.StatusCode, a2.StatusCode, ao1, ao2)
	}
	aj1 := ao1["aje_result"].(map[string]any)["journal_id"]
	aj2 := ao2["aje_result"].(map[string]any)["journal_id"]
	if aj1 != aj2 {
		t.Fatalf("replayed AJE journal = %v, want first %v", aj2, aj1)
	}
	// The two distinct economic events exist once each: pending_count 2, not 4.
	cookie := humanCookie(t, base, "cpa-griffin", "pw")
	resp, pending := doJSON(t, http.MethodGet, base+"/api/v1/journals/pending?entity_code=AU-OPC-01", "", cookie, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("pending status = %d: %v", resp.StatusCode, pending)
	}
	if pending["pending_count"].(float64) != 2 {
		t.Fatalf("pending_count = %v, want 2 (duplicate ingress was replayed, not re-executed)", pending["pending_count"])
	}
	// The REST voucher create command is idempotent on the same
	// principal/entity/Idempotency-Key too (REQ-0035 review P2-13): a
	// timeout retry resolves to the first draft instead of minting a second
	// postable voucher.
	draft := map[string]any{
		"entity_code": "AU-OPC-01", "period": "2026-10", "accounting_date": "2026-10-18", "memo": "REST replay",
		"lines": []any{
			map[string]any{"account_code": "6100", "debit": "200.0000", "credit": "0.0000", "memo": "expense"},
			map[string]any{"account_code": "1420", "debit": "0.0000", "credit": "200.0000"},
		},
	}
	vr1, vo1 := doJSONKey(t, http.MethodPost, base+"/api/v1/vouchers", token, "", "voucher-bl28", draft)
	vr2, vo2 := doJSONKey(t, http.MethodPost, base+"/api/v1/vouchers", token, "", "voucher-bl28", draft)
	if vr1.StatusCode != 200 || vr2.StatusCode != 200 {
		t.Fatalf("voucher create statuses = %d/%d: %v %v", vr1.StatusCode, vr2.StatusCode, vo1, vo2)
	}
	vj1 := vo1["voucher"].(map[string]any)["journal_id"]
	vj2 := vo2["voucher"].(map[string]any)["journal_id"]
	if vj1 != vj2 {
		t.Fatalf("replayed voucher create journal = %v, want first %v", vj2, vj1)
	}
	_, list := doJSON(t, http.MethodGet, base+"/api/v1/vouchers?entity_code=AU-OPC-01", "", cookie, nil)
	matched := 0
	if vouchers, ok := list["vouchers"].([]any); ok {
		for _, raw := range vouchers {
			if m, ok := raw.(map[string]any); ok && m["journal_id"] == vj1 {
				matched++
			}
		}
	}
	if matched != 1 {
		t.Fatalf("voucher list has %d entries for the replayed journal id, want 1", matched)
	}
}

// TestBL07RESTMutationResponsesDoNotLeakReportingPack: the AP clerk cannot
// GET the reporting pack, and the split/AJE mutation responses must not leak
// it either.
func TestBL07RESTMutationResponsesDoNotLeakReportingPack(t *testing.T) {
	base, provision := findingServer(t, []testPrincipal{
		{PrincipalKey: "ap-clerk-01", PositionID: "AP_CLERK", DisplayName: "AP Clerk Bot (應付會計)", IsHuman: false},
	})
	ctx := context.Background()
	if err := provision(ctx, "ap-clerk-01", ""); err != nil {
		t.Fatalf("provision agent: %v", err)
	}
	token := apitest.Token("ap-clerk-01")
	var split map[string]any
	_ = json.Unmarshal([]byte(splitBody), &split)
	split["evidence_uri"] = uploadedReceipt(t, base, token)
	resp, out := doJSON(t, http.MethodPost, base+"/api/v1/webhooks/personal-expense-split", token, "", split)
	if resp.StatusCode != 200 {
		t.Fatalf("split status = %d: %v", resp.StatusCode, out)
	}
	if _, leaked := out["reporting_pack"]; leaked {
		t.Fatalf("split response leaked reporting_pack to an AP clerk")
	}
	aje := map[string]any{"entity_code": "AU-OPC-01", "period": "2026-10", "debit_account_code": "6100", "credit_account_code": "2110",
		"amount": "1500.0000", "memo": "Accrued external CPA review fee", "statement_ref": "AP"}
	resp, out = doJSON(t, http.MethodPost, base+"/api/v1/reporting/aje", token, "", aje)
	if resp.StatusCode != 200 {
		t.Fatalf("AJE status = %d: %v", resp.StatusCode, out)
	}
	if _, leaked := out["reporting_pack"]; leaked {
		t.Fatalf("AJE response leaked reporting_pack to an AP clerk")
	}
	resp, _ = doJSON(t, http.MethodGet, base+"/api/v1/reporting/AU-OPC-01/2026-10", token, "", nil)
	if resp.StatusCode != 403 {
		t.Fatalf("AP clerk reporting GET status = %d, want 403", resp.StatusCode)
	}
}

// TestBL08RESTActiveEvidenceAtSubmit: detaching the only attachment leaves a
// tombstone that must not satisfy the evidence requirement at submission.
func TestBL08RESTActiveEvidenceAtSubmit(t *testing.T) {
	base, provision := findingServer(t, []testPrincipal{
		{PrincipalKey: "ap-clerk-01", PositionID: "AP_CLERK", DisplayName: "AP Clerk Bot (應付會計)", IsHuman: false},
	})
	ctx := context.Background()
	if err := provision(ctx, "ap-clerk-01", ""); err != nil {
		t.Fatalf("provision agent: %v", err)
	}
	token := apitest.Token("ap-clerk-01")
	draft := map[string]any{
		"entity_code": "AU-OPC-01", "period": "2026-10", "accounting_date": "2026-10-18",
		"memo": "Only evidence detached",
		"lines": []any{
			map[string]any{"account_code": "6100", "debit": "200.0000", "credit": "0.0000", "memo": "expense"},
			map[string]any{"account_code": "1420", "debit": "0.0000", "credit": "200.0000"},
		},
	}
	resp, out := doJSON(t, http.MethodPost, base+"/api/v1/vouchers", token, "", draft)
	if resp.StatusCode != 200 {
		t.Fatalf("create draft: %d %v", resp.StatusCode, out)
	}
	jid := out["voucher"].(map[string]any)["journal_id"].(string)
	ctype, body := fileMultipart(t, "receipt.txt", "evidence")
	req, _ := http.NewRequest(http.MethodPost, base+"/api/v1/vouchers/"+jid+"/attachments", body)
	req.Header.Set("Content-Type", ctype)
	req.Header.Set("Authorization", "Bearer "+token)
	up, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	var upOut map[string]any
	_ = json.NewDecoder(up.Body).Decode(&upOut)
	up.Body.Close()
	if up.StatusCode != 200 {
		t.Fatalf("upload status = %d: %v", up.StatusCode, upOut)
	}
	stored, _ := upOut["attachment"].(map[string]any)["stored_name"].(string)
	if stored == "" {
		t.Fatalf("upload response missing stored_name: %v", upOut)
	}
	resp, out = doJSON(t, http.MethodDelete, base+"/api/v1/vouchers/"+jid+"/attachments/"+stored, token, "", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("detach status = %d: %v", resp.StatusCode, out)
	}
	resp, out = doJSON(t, http.MethodPost, base+"/api/v1/vouchers/"+jid+"/submit", token, "", map[string]any{})
	if resp.StatusCode != 400 {
		t.Fatalf("submit after detach status = %d: %v, want 400", resp.StatusCode, out)
	}
	detail, _ := out["detail"].(string)
	if !strings.Contains(detail, "EVIDENCE_REQUIRED_VIOLATION") {
		t.Fatalf("submit after detach detail = %q, want EVIDENCE_REQUIRED_VIOLATION", detail)
	}
}

// TestAgentsCannotApproveBillsREST: the human-only approval boundary holds
// on the legacy Monolith REST entrance too. A finance-manager agent can
// record and prepare, but bill.approve is refused with HUMAN_REVIEW_REQUIRED
// and the bill remains Pending.
func TestAgentsCannotApproveBillsREST(t *testing.T) {
	base := reviewServer(t)
	billRef := "AAS-1"
	agent := agentCaller(t, base, "ap-clerk-01")
	out := agent.must("bill.create", map[string]any{"vendor": "Acme Agent Services", "reference": billRef,
		"dueDate": "2026-11-15", "expenseAccountCode": "6250", "amount": 100})
	ws := cpaPosts(t, base, out, "bill.create")
	billID := lastID(t, ws, "payables")
	manager := agentCaller(t, base, "finance-manager-01")
	code, body := manager.do("bill.approve", map[string]any{"id": billID})
	if code != 403 {
		t.Fatalf("agent bill.approve status = %d, want 403: %v", code, body)
	}
	if detail, _ := body["detail"].(string); !strings.Contains(detail, "HUMAN_REVIEW_REQUIRED") {
		t.Fatalf("agent bill.approve detail = %q, want HUMAN_REVIEW_REQUIRED", detail)
	}
	// The refusal rolled nothing back into an approval: the bill is still Pending.
	if status := wsFind(t, manager.workspace(), "payables", billID)["status"]; status != "Pending" {
		t.Fatalf("bill status after agent approval refusal = %v, want Pending", status)
	}
}

// TestCORSAllowsBrowserPreflight: the reference CORSMiddleware allows the
// configured frontend origin with credentials and answers preflight before
// the auth wall; a non-configured origin has its preflight refused.
func TestCORSAllowsBrowserPreflight(t *testing.T) {
	base, _ := findingServer(t, nil)
	origin := "http://localhost:5173"
	req, _ := http.NewRequest(http.MethodOptions, base+"/api/v1/vouchers", nil)
	req.Header.Set("Origin", origin)
	req.Header.Set("Access-Control-Request-Method", "POST")
	req.Header.Set("Access-Control-Request-Headers", "content-type,x-csrf-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("preflight: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("allowed preflight status = %d, want 200", resp.StatusCode)
	}
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != origin {
		t.Fatalf("allow-origin = %q, want %q", got, origin)
	}
	if resp.Header.Get("Access-Control-Allow-Credentials") != "true" {
		t.Fatal("preflight lacks allow-credentials")
	}
	if !strings.Contains(resp.Header.Get("Access-Control-Allow-Methods"), "POST") {
		t.Fatalf("allow-methods = %q, want POST", resp.Header.Get("Access-Control-Allow-Methods"))
	}
	if resp.Header.Get("Access-Control-Allow-Headers") == "" {
		t.Fatal("preflight lacks allow-headers")
	}
	req, _ = http.NewRequest(http.MethodOptions, base+"/api/v1/vouchers", nil)
	req.Header.Set("Origin", "http://evil.example")
	req.Header.Set("Access-Control-Request-Method", "POST")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("disallowed preflight: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("disallowed preflight status = %d, want 400", resp.StatusCode)
	}
	req, _ = http.NewRequest(http.MethodGet, base+"/api/v1/auth/me", nil)
	req.Header.Set("Origin", origin)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("cors GET: %v", err)
	}
	resp.Body.Close()
	if resp.Header.Get("Access-Control-Allow-Origin") != origin {
		t.Fatalf("simple response allow-origin = %q, want %q", resp.Header.Get("Access-Control-Allow-Origin"), origin)
	}
}

// TestLedgerJournalsHydratesAfterRestart pins sync_state_from_db: a fresh
// process syncs persisted journals into the wire cache before the seed's
// migration vouchers exist, while a restart over the same store lists them.
func TestLedgerJournalsHydratesAfterRestart(t *testing.T) {
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	dataDir := t.TempDir()
	hooks := &apitest.Hooks{}
	principals := []testPrincipal{{PrincipalKey: "finance-manager-01", PositionID: "FINANCE_MANAGER", DisplayName: "Finance Manager Bot (財務經理)", IsHuman: false}}
	opts := func() apitest.Options {
		return apitest.Options{FixedNow: now, DataDir: dataDir, Case: "hydrate-test", Principals: principals, Hooks: hooks}
	}
	base, provision := newTestServer(t, opts())
	ctx := context.Background()
	if err := provision(ctx, "finance-manager-01", ""); err != nil {
		t.Fatalf("provision: %v", err)
	}
	token := apitest.Token("finance-manager-01")
	resp, out := doJSON(t, http.MethodGet, base+"/api/v1/ledger/journals", token, "", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("fresh ledger journals status = %d: %v", resp.StatusCode, out)
	}
	if n := len(out["journals"].([]any)); n != 0 {
		t.Fatalf("fresh process journal cache = %d, want 0 (sync precedes migration seed)", n)
	}
	if err := hooks.Close(ctx); err != nil {
		t.Fatalf("close first process: %v", err)
	}
	base2, provision2 := newTestServer(t, opts())
	_ = provision2
	resp, out = doJSON(t, http.MethodGet, base2+"/api/v1/ledger/journals", token, "", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("restarted ledger journals status = %d: %v", resp.StatusCode, out)
	}
	if n := len(out["journals"].([]any)); n == 0 {
		t.Fatal("restarted process did not hydrate persisted journals")
	}
}

// TestRequiredQueryParametersMatchFastAPI: the three reference routes whose
// entity_code query parameter has no default reject its absence with the
// Pydantic query missing validation (422) rather than reading an empty scope.
func TestRequiredQueryParametersMatchFastAPI(t *testing.T) {
	base, provision := findingServer(t, []testPrincipal{
		{PrincipalKey: "finance-manager-01", PositionID: "FINANCE_MANAGER", DisplayName: "Finance Manager Bot (財務經理)", IsHuman: false},
	})
	ctx := context.Background()
	if err := provision(ctx, "finance-manager-01", ""); err != nil {
		t.Fatalf("provision: %v", err)
	}
	token := apitest.Token("finance-manager-01")
	for _, path := range []string{"/api/v1/documents", "/api/v1/ledger/trial-balance", "/api/v1/ledger/cash-flow-breakdown"} {
		resp, out := doJSON(t, http.MethodGet, base+path, token, "", nil)
		if resp.StatusCode != 422 {
			t.Fatalf("%s missing entity_code status = %d, want 422: %v", path, resp.StatusCode, out)
		}
		d, _ := out["detail"].([]any)
		if len(d) != 1 {
			t.Fatalf("%s detail = %v, want one missing error", path, out["detail"])
		}
		entry := d[0].(map[string]any)
		loc := entry["loc"].([]any)
		if loc[0] != "query" || loc[1] != "entity_code" || entry["type"] != "missing" {
			t.Fatalf("%s validation = %v", path, entry)
		}
	}
}

// uploadedReceipt uploads a receipt to AU-OPC-01 and returns its document
// id, which the expense split takes as its evidence (REQ-0035 review P2-10).
func uploadedReceipt(t *testing.T, base, bearer string) string {
	t.Helper()
	doc := uploadMultipart(t, base+"/api/v1/documents", bearer, "receipt.pdf", "%PDF-1.4 receipt",
		map[string]string{"entity_code": "AU-OPC-01", "doc_type": "RECEIPT"})
	if d, ok := doc["document"].(map[string]any); ok {
		return fmt.Sprint(d["document_id"])
	}
	return fmt.Sprint(doc["document_id"])
}
