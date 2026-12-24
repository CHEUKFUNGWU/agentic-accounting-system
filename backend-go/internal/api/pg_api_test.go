package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/api/apitest"
)

// TestPostgresAPIFlow runs the P5 gate's user-visible accounting flow over
// the PostgreSQL adapter: agent creates a voucher and attaches evidence,
// submits it, a human CPA signs in and posts it, and the three-statement
// pack renders. Golden byte parity is recorded from the reference's SQLite
// run; PostgreSQL timestamps are tz-aware as in the reference's PG dialect,
// so this test asserts the workflow and the persisted state rather than the
// SQLite-recorded timestamp strings. Skipped without AAS_TEST_PG_DSN.
func TestPostgresAPIFlow(t *testing.T) {
	if os.Getenv("AAS_TEST_PG_DSN") == "" {
		t.Skip("AAS_TEST_PG_DSN not set; PostgreSQL API smoke skipped")
	}
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	principals := []testPrincipal{
		{PrincipalKey: "ap-clerk-01", PositionID: "AP_CLERK", DisplayName: "AP Clerk Bot (應付會計)", IsHuman: false},
		{PrincipalKey: "cpa-griffin", PositionID: "CPA_ADVISOR", DisplayName: "Griffin (CPA / External Reviewer)", IsHuman: true},
	}
	base, provision := newPGTestServer(t, apitest.Options{
		FixedNow: now, DataDir: t.TempDir(), Case: "pg-api-flow", Principals: principals, Hooks: &apitest.Hooks{},
	})
	ctx := context.Background()
	if err := provision(ctx, "ap-clerk-01", ""); err != nil {
		t.Fatalf("provision agent: %v", err)
	}
	if err := provision(ctx, "cpa-griffin", "pw"); err != nil {
		t.Fatalf("provision human: %v", err)
	}
	apToken := apitest.Token("ap-clerk-01")

	// Login CPA (human session + CSRF for mutations).
	loginResp, login := doJSON(t, http.MethodPost, base+"/api/v1/auth/login", "", "", map[string]any{
		"username": "cpa-griffin", "password": "pw",
	})
	if loginResp.StatusCode != 200 {
		t.Fatalf("cpa login: %d %v", loginResp.StatusCode, login)
	}
	var cookie string
	for _, c := range loginResp.Cookies() {
		if c.Name == "aas_session" {
			cookie = "aas_session=" + c.Value
		}
	}
	csrf, _ := login["csrfToken"].(string)
	if cookie == "" || csrf == "" {
		t.Fatalf("login missing cookie/csrf: cookie=%q csrf=%q", cookie, csrf)
	}

	// Agent creates a balanced draft.
	draft := map[string]any{
		"entity_code": "AU-OPC-01", "period": "2026-10", "accounting_date": "2026-10-18", "memo": "PG API flow",
		"lines": []any{
			map[string]any{"account_code": "6100", "debit": "200.0000", "credit": "0.0000", "memo": "expense"},
			map[string]any{"account_code": "1420", "debit": "0.0000", "credit": "200.0000"},
		},
	}
	resp, out := doJSON(t, http.MethodPost, base+"/api/v1/vouchers", apToken, "", draft)
	if resp.StatusCode != 200 {
		t.Fatalf("create draft: %d %v", resp.StatusCode, out)
	}
	jid := out["voucher"].(map[string]any)["journal_id"].(string)

	// Attach evidence, submit as the preparer, approve/post as the human CPA.
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("file", "receipt.txt")
	_, _ = fw.Write([]byte("pg flow evidence"))
	_ = mw.Close()
	req, _ := http.NewRequest(http.MethodPost, base+"/api/v1/vouchers/"+jid+"/attachments", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+apToken)
	up, err := http.DefaultClient.Do(req)
	if err != nil || up.StatusCode != 200 {
		t.Fatalf("attach: %v status=%v", err, up.StatusCode)
	}
	up.Body.Close()
	resp, out = doJSON(t, http.MethodPost, base+"/api/v1/vouchers/"+jid+"/submit", apToken, "", map[string]any{})
	if resp.StatusCode != 200 {
		t.Fatalf("submit: %d %v", resp.StatusCode, out)
	}
	approveBody, _ := json.Marshal(map[string]any{})
	req, _ = http.NewRequest(http.MethodPost, base+"/api/v1/vouchers/"+jid+"/approve", bytes.NewReader(approveBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Cookie", cookie)
	req.Header.Set("X-CSRF-Token", csrf)
	apResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	raw, _ := io.ReadAll(apResp.Body)
	apResp.Body.Close()
	if apResp.StatusCode != 200 {
		t.Fatalf("approve: %d %s", apResp.StatusCode, raw)
	}
	resp, out = doJSON(t, http.MethodGet, base+"/api/v1/vouchers/"+jid, "", cookie, nil)
	if resp.StatusCode != 200 || out["voucher"].(map[string]any)["status"] != "POSTED" {
		t.Fatalf("posted voucher read: %d %v", resp.StatusCode, out)
	}
	resp, out = doJSON(t, http.MethodGet, base+"/api/v1/reporting/AU-OPC-01/2026-10", "", cookie, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("postgres reporting pack: %d %v", resp.StatusCode, out)
	}
	if out["entity_code"] != "AU-OPC-01" || out["reporting_status"] == nil {
		t.Fatalf("reporting pack shape invalid: %v", out)
	}
}
