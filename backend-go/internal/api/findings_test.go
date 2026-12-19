package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/api/apitest"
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
	first, out1 := doJSON(t, http.MethodPost, base+"/api/v1/webhooks/personal-expense-split", token, "", split)
	if first.StatusCode != 200 {
		t.Fatalf("first split status = %d: %v", first.StatusCode, out1)
	}
	second, out2 := doJSON(t, http.MethodPost, base+"/api/v1/webhooks/personal-expense-split", token, "", split)
	if second.StatusCode != 200 {
		t.Fatalf("same split replay status = %d: %v", second.StatusCode, out2)
	}
	j1 := out1["maker_result"].(map[string]any)["journal_id"]
	j2 := out2["maker_result"].(map[string]any)["journal_id"]
	if j1 != j2 {
		t.Fatalf("replayed split journal = %v, want first %v", j2, j1)
	}
	aje := map[string]any{"entity_code": "AU-OPC-01", "debit_account_code": "6100", "credit_account_code": "2110",
		"amount": "1500.0000", "memo": "Accrued external CPA review fee", "statement_ref": "AP"}
	a1, ao1 := doJSON(t, http.MethodPost, base+"/api/v1/reporting/aje", token, "", aje)
	a2, ao2 := doJSON(t, http.MethodPost, base+"/api/v1/reporting/aje", token, "", aje)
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
	resp, out := doJSON(t, http.MethodPost, base+"/api/v1/webhooks/personal-expense-split", token, "", split)
	if resp.StatusCode != 200 {
		t.Fatalf("split status = %d: %v", resp.StatusCode, out)
	}
	if _, leaked := out["reporting_pack"]; leaked {
		t.Fatalf("split response leaked reporting_pack to an AP clerk")
	}
	aje := map[string]any{"entity_code": "AU-OPC-01", "debit_account_code": "6100", "credit_account_code": "2110",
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
