package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/api/apitest"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store/sqlite"
)

// Control-matrix counterexamples (03-planning/accounting-control-matrix.md,
// "工程與 Agent 反例") rerun on the Go REST surface for the REQ-0035 P6 gate.
// Each test names the case it covers; the phase evidence maps every case to
// its tests, including the ones covered by the store, MCP and domain suites.

var counterexamplePrincipals = []testPrincipal{
	{PrincipalKey: "ap-clerk-01", PositionID: "AP_CLERK", DisplayName: "AP Clerk Bot (應付會計)", IsHuman: false},
	{PrincipalKey: "bookkeeper-maker-01", PositionID: "AP_CLERK", DisplayName: "AP Clerk Bot (應付會計)", IsHuman: false},
	{PrincipalKey: "gl-human", PositionID: "GL_ACCOUNTANT", DisplayName: "Chief accountant operator", IsHuman: true},
	{PrincipalKey: "cpa-griffin", PositionID: "CPA_ADVISOR", DisplayName: "Griffin (CPA / External Reviewer)", IsHuman: true},
}

func counterexampleServer(t *testing.T) string {
	t.Helper()
	base, provision := findingServer(t, counterexamplePrincipals)
	ctx := context.Background()
	for _, p := range counterexamplePrincipals {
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

// humanSession signs a human in and returns its cookie and CSRF token.
func humanSession(t *testing.T, base, key string) (string, string) {
	t.Helper()
	cookie := humanCookie(t, base, key, "pw")
	resp, out := doJSON(t, http.MethodGet, base+"/api/v1/auth/me", "", cookie, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("me %s: %d %v", key, resp.StatusCode, out)
	}
	csrf, _ := out["csrfToken"].(string)
	return cookie, csrf
}

func humanPost(t *testing.T, url, cookie, csrf string) int {
	code, _ := humanPostBody(t, url, cookie, csrf)
	return code
}

func humanPostBody(t *testing.T, url, cookie, csrf string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, bytes.NewReader([]byte("{}")))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Cookie", cookie)
	req.Header.Set("X-CSRF-Token", csrf)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return -1, err.Error()
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

func prepaidDraft(memo string) map[string]any {
	return map[string]any{
		"entity_code": "AU-OPC-01", "period": "2026-10", "accounting_date": "2026-10-18", "memo": memo,
		"lines": []any{
			map[string]any{"account_code": "6100", "debit": "200.0000", "credit": "0.0000", "memo": "SaaS subscription consumed"},
			map[string]any{"account_code": "1420", "debit": "0.0000", "credit": "200.0000"},
		},
	}
}

func voucherID(t *testing.T, out map[string]any) string {
	t.Helper()
	v, ok := out["voucher"].(map[string]any)
	if !ok {
		t.Fatalf("response has no voucher: %v", out)
	}
	return v["journal_id"].(string)
}

func draftCount(t *testing.T, base, cookie string) int {
	t.Helper()
	resp, out := doJSON(t, http.MethodGet, base+"/api/v1/vouchers?entity_code=AU-OPC-01&status=DRAFT", "", cookie, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("list drafts: %d %v", resp.StatusCode, out)
	}
	return len(out["vouchers"].([]any))
}

func postedCount(t *testing.T, base, cookie string) int {
	t.Helper()
	resp, out := doJSON(t, http.MethodGet, base+"/api/v1/vouchers?entity_code=AU-OPC-01&status=POSTED", "", cookie, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("list posted: %d %v", resp.StatusCode, out)
	}
	return len(out["vouchers"].([]any))
}

// submittedVoucher creates a draft as the agent, attaches evidence and
// submits it, returning its id.
func submittedVoucher(t *testing.T, base, memo string) string {
	t.Helper()
	agent := apitest.Token("ap-clerk-01")
	resp, out := doJSON(t, http.MethodPost, base+"/api/v1/vouchers", agent, "", prepaidDraft(memo))
	if resp.StatusCode != 200 {
		t.Fatalf("create draft: %d %v", resp.StatusCode, out)
	}
	jid := voucherID(t, out)
	ctype, body := fileMultipart(t, "receipt.txt", "evidence for "+memo)
	req, _ := http.NewRequest(http.MethodPost, base+"/api/v1/vouchers/"+jid+"/attachments", body)
	req.Header.Set("Content-Type", ctype)
	req.Header.Set("Authorization", "Bearer "+agent)
	up, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	up.Body.Close()
	if up.StatusCode != 200 {
		t.Fatalf("upload status = %d", up.StatusCode)
	}
	if resp, out := doJSON(t, http.MethodPost, base+"/api/v1/vouchers/"+jid+"/submit", agent, "", map[string]any{}); resp.StatusCode != 200 {
		t.Fatalf("submit: %d %v", resp.StatusCode, out)
	}
	return jid
}

// B01: the same create sent ten times, with every response but the last
// thrown away, leaves one draft, and the result can be read back.
func TestCounterexampleB01RepeatedCreateHasOneEffect(t *testing.T) {
	base := counterexampleServer(t)
	agent := apitest.Token("ap-clerk-01")
	cpa, _ := humanSession(t, base, "cpa-griffin")
	before := draftCount(t, base, cpa)
	var first string
	for i := 0; i < 10; i++ {
		resp, out := doJSONKey(t, http.MethodPost, base+"/api/v1/vouchers", agent, "", "b01-replay", prepaidDraft("B01 replay"))
		if resp.StatusCode != 200 {
			t.Fatalf("attempt %d: %d %v", i+1, resp.StatusCode, out)
		}
		id := voucherID(t, out)
		if first == "" {
			first = id
		} else if id != first {
			t.Fatalf("attempt %d created %s, want the first result %s", i+1, id, first)
		}
	}
	if got := draftCount(t, base, cpa); got != before+1 {
		t.Fatalf("drafts after ten sends = %d, want %d", got, before+1)
	}
	if resp, out := doJSON(t, http.MethodGet, base+"/api/v1/vouchers/"+first, "", cpa, nil); resp.StatusCode != 200 || voucherID(t, out) != first {
		t.Fatalf("read back %s: %d %v", first, resp.StatusCode, out)
	}
}

// B02: the same payload from another actor is not answered with the first
// actor's result; a changed payload from the same actor is a new command.
func TestCounterexampleB02ChangedActorOrPayloadIsNotAReplay(t *testing.T) {
	base := counterexampleServer(t)
	a := apitest.Token("ap-clerk-01")
	b := apitest.Token("bookkeeper-maker-01")
	_, outA := doJSON(t, http.MethodPost, base+"/api/v1/vouchers", a, "", prepaidDraft("B02"))
	idA := voucherID(t, outA)
	resp, outB := doJSON(t, http.MethodPost, base+"/api/v1/vouchers", b, "", prepaidDraft("B02"))
	if resp.StatusCode != 200 {
		t.Fatalf("other actor create: %d %v", resp.StatusCode, outB)
	}
	idB := voucherID(t, outB)
	if idB == idA {
		t.Fatalf("another actor was handed the first actor's voucher %s", idA)
	}
	if maker := outB["voucher"].(map[string]any)["prepared_by_principal_key"]; maker != nil && maker != "bookkeeper-maker-01" {
		t.Fatalf("other actor's voucher prepared by %v", maker)
	}
	// The other actor still cannot act on the first actor's voucher.
	if resp, out := doJSON(t, http.MethodPut, base+"/api/v1/vouchers/"+idA, b, "", map[string]any{"memo": "hijack"}); resp.StatusCode != 403 {
		t.Fatalf("other actor edit: %d %v, want 403", resp.StatusCode, out)
	}
	changed := prepaidDraft("B02 changed")
	_, outC := doJSON(t, http.MethodPost, base+"/api/v1/vouchers", a, "", changed)
	if voucherID(t, outC) == idA {
		t.Fatalf("changed payload replayed the first voucher %s", idA)
	}
}

// B03: two final approvals of the same voucher at the same time make one
// state change; the other gets a conflict, and the voucher posts once.
func TestCounterexampleB03ConcurrentFinalApprovalPostsOnce(t *testing.T) {
	base := counterexampleServer(t)
	jid := submittedVoucher(t, base, "B03 race")
	glCookie, glCSRF := humanSession(t, base, "gl-human")
	if code := humanPost(t, base+"/api/v1/vouchers/"+jid+"/approve", glCookie, glCSRF); code != 200 {
		t.Fatalf("first-level approval: %d", code)
	}
	cpaCookie, cpaCSRF := humanSession(t, base, "cpa-griffin")
	postedBefore := postedCount(t, base, cpaCookie)
	const n = 8
	codes := make([]int, n)
	bodies := make([]string, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			codes[i], bodies[i] = humanPostBody(t, base+"/api/v1/vouchers/"+jid+"/approve", cpaCookie, cpaCSRF)
		}(i)
	}
	close(start)
	wg.Wait()
	// One approval posts. Every other one is refused as already handled: a
	// 409 when it reads the posted state, or a 400 CANNOT_POST when it loses
	// the race inside the posting step. Neither posts a second time.
	ok := 0
	for i, c := range codes {
		switch {
		case c == 200:
			ok++
		case c == 409 && strings.Contains(bodies[i], "CANNOT_REVIEW_FINALIZED_JOURNAL"):
		case c == 400 && strings.Contains(bodies[i], "CANNOT_POST") && strings.Contains(bodies[i], "POSTED"):
		default:
			t.Fatalf("concurrent approval %d: %d %s", i, c, bodies[i])
		}
	}
	if ok != 1 {
		t.Fatalf("concurrent approval statuses = %v, want exactly one 200", codes)
	}
	if got := postedCount(t, base, cpaCookie); got != postedBefore+1 {
		t.Fatalf("posted vouchers after race = %d, want %d", got, postedBefore+1)
	}
	resp, out := doJSON(t, http.MethodGet, base+"/api/v1/vouchers/"+jid, "", cpaCookie, nil)
	if resp.StatusCode != 200 || out["voucher"].(map[string]any)["status"] != "POSTED" {
		t.Fatalf("voucher after race: %d %v", resp.StatusCode, out)
	}
	resp, out = doJSON(t, http.MethodGet, base+"/api/v1/ledger/trial-balance?entity_code=AU-OPC-01", "", cpaCookie, nil)
	if resp.StatusCode != 200 || out["proof"].(map[string]any)["ledger_balanced"] != true {
		t.Fatalf("trial balance after race: %d %v", resp.StatusCode, out)
	}
}

// B07: separation of duties follows the authenticated principal, not the
// display name. Two agents share a display name; neither can approve, and
// the second cannot act on the first's voucher.
func TestCounterexampleB07DisplayNameDoesNotSeparateDuties(t *testing.T) {
	base := counterexampleServer(t)
	agent := apitest.Token("ap-clerk-01")
	twin := apitest.Token("bookkeeper-maker-01")
	_, out := doJSON(t, http.MethodPost, base+"/api/v1/vouchers", agent, "", prepaidDraft("B07 draft"))
	draft := voucherID(t, out)
	for _, step := range []struct {
		method, path string
		body         map[string]any
	}{
		{http.MethodPut, "/api/v1/vouchers/" + draft, map[string]any{"memo": "same name"}},
		{http.MethodPost, "/api/v1/vouchers/" + draft + "/submit", map[string]any{}},
		{http.MethodPost, "/api/v1/vouchers/" + draft + "/void", map[string]any{"reason": "same name"}},
	} {
		resp, out := doJSON(t, step.method, base+step.path, twin, "", step.body)
		if resp.StatusCode != 403 {
			t.Fatalf("same-name agent %s %s: %d %v, want 403", step.method, step.path, resp.StatusCode, out)
		}
	}
	jid := submittedVoucher(t, base, "B07")
	resp, out := doJSON(t, http.MethodPost, base+"/api/v1/vouchers/"+jid+"/approve", twin, "", map[string]any{})
	if resp.StatusCode != 403 {
		t.Fatalf("same-name agent approval: %d %v, want 403", resp.StatusCode, out)
	}
	cpaCookie, _ := humanSession(t, base, "cpa-griffin")
	resp, out = doJSON(t, http.MethodGet, base+"/api/v1/vouchers/"+jid, "", cpaCookie, nil)
	if resp.StatusCode != 200 || out["voucher"].(map[string]any)["status"] == "POSTED" {
		t.Fatalf("voucher after refused approval: %d %v", resp.StatusCode, out)
	}
}

// B13: malformed amounts, missing fields and oversized bodies are refused
// with an error; nothing is defaulted to zero. JSON bodies over 1 MiB are
// refused with 413 (P6-CX-03).
func TestCounterexampleB13MalformedInputIsRefused(t *testing.T) {
	base := counterexampleServer(t)
	agent := apitest.Token("ap-clerk-01")
	cpa, _ := humanSession(t, base, "cpa-griffin")
	before := draftCount(t, base, cpa)
	// P6-CX-01 and P6-CX-02 (owner decision 2026-12-24): non-numeric and
	// over-precise amounts are refused with a line-numbered 400, not a 500
	// or a silent rounding.
	bad := map[string]struct {
		amount string
		want   int
	}{
		"nan":       {"NaN", 400},
		"infinity":  {"Infinity", 400},
		"text":      {"ten", 400},
		"empty":     {"", 400},
		"too_exact": {"10.00001", 400},
		"too_big":   {"1234567890123456789012345.6789", 400},
	}
	for name, c := range bad {
		amount, want := c.amount, c.want
		t.Run(name, func(t *testing.T) {
			body := prepaidDraft("B13 " + name)
			lines := body["lines"].([]any)
			lines[0].(map[string]any)["debit"] = amount
			lines[1].(map[string]any)["credit"] = amount
			resp, out := doJSON(t, http.MethodPost, base+"/api/v1/vouchers", agent, "", body)
			if resp.StatusCode != want {
				t.Fatalf("amount %q: %d %v, want %d", amount, resp.StatusCode, out, want)
			}
			if amount != "" {
				if d, _ := out["detail"].(string); !strings.HasPrefix(d, "第 1 行") {
					t.Fatalf("amount %q: detail %v does not name line 1", amount, out["detail"])
				}
			}
		})
	}
	t.Run("update_too_exact", func(t *testing.T) {
		_, out := doJSON(t, http.MethodPost, base+"/api/v1/vouchers", agent, "", prepaidDraft("B13 update"))
		jid := voucherID(t, out)
		body := prepaidDraft("B13 update")
		lines := body["lines"].([]any)
		lines[0].(map[string]any)["debit"] = "200.00001"
		lines[1].(map[string]any)["credit"] = "200.00001"
		resp, out := doJSON(t, http.MethodPut, base+"/api/v1/vouchers/"+jid, agent, "", map[string]any{"lines": body["lines"]})
		if resp.StatusCode != 400 {
			t.Fatalf("update with over-precise amount: %d %v, want 400", resp.StatusCode, out)
		}
		before++ // this subtest's own draft stays
	})
	t.Run("missing_lines", func(t *testing.T) {
		resp, out := doJSON(t, http.MethodPost, base+"/api/v1/vouchers", agent, "", map[string]any{"entity_code": "AU-OPC-01"})
		if resp.StatusCode < 400 || resp.StatusCode >= 500 {
			t.Fatalf("missing lines: %d %v, want a 4xx refusal", resp.StatusCode, out)
		}
	})
	t.Run("oversized_body", func(t *testing.T) {
		body := prepaidDraft("B13 oversized " + strings.Repeat("x", 64<<20))
		raw, _ := json.Marshal(body)
		req, _ := http.NewRequest(http.MethodPost, base+"/api/v1/vouchers", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+agent)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			// The server closing the connection on an oversized body is a refusal.
			return
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("64 MiB body: %d, want 413", resp.StatusCode)
		}
	})
	if got := draftCount(t, base, cpa); got != before {
		t.Fatalf("drafts after refused inputs = %d, want %d", got, before)
	}
}

// B14: after a backup is restored, resending a command gives one effect. A
// create committed before the backup returns its first result from the
// restored receipt; a create sent after the backup (and so lost by the
// restore) is created once on resend and replays after that.
func TestCounterexampleB14ResendAfterRestoreHasOneEffect(t *testing.T) {
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	principals := append([]testPrincipal{
		{PrincipalKey: "admin-human", PositionID: "ADMIN", DisplayName: "System administrator", IsHuman: true},
	}, counterexamplePrincipals...)
	dirA := t.TempDir()
	hooksA := &apitest.Hooks{}
	baseA, provision := newTestServer(t, apitest.Options{
		FixedNow: now, DataDir: dirA, Case: "b14-before", Principals: principals, Hooks: hooksA,
	})
	ctx := context.Background()
	for _, p := range principals {
		pw := ""
		if p.IsHuman {
			pw = "pw"
		}
		if err := provision(ctx, p.PrincipalKey, pw); err != nil {
			t.Fatalf("provision %s: %v", p.PrincipalKey, err)
		}
	}
	agent := apitest.Token("ap-clerk-01")
	create := func(base, memo string) string {
		t.Helper()
		resp, out := doJSONKey(t, http.MethodPost, base+"/api/v1/vouchers", agent, "", memo, prepaidDraft(memo))
		if resp.StatusCode != 200 {
			t.Fatalf("create %q: %d %v", memo, resp.StatusCode, out)
		}
		return voucherID(t, out)
	}
	committed := create(baseA, "B14 committed before backup")

	adminCookie, adminCSRF := humanSession(t, baseA, "admin-human")
	code, body := humanPostBody(t, baseA+"/api/v1/desktop/backup", adminCookie, adminCSRF)
	if code != 200 {
		t.Fatalf("backup: %d %s", code, body)
	}
	var backup struct {
		BackupFile string `json:"backup_file"`
	}
	if err := json.Unmarshal([]byte(body), &backup); err != nil || backup.BackupFile == "" {
		t.Fatalf("backup response %s: %v", body, err)
	}
	create(baseA, "B14 in flight at backup")
	if err := hooksA.Close(ctx); err != nil {
		t.Fatalf("close first server: %v", err)
	}

	dirB := t.TempDir()
	restorer, err := sqlite.New(filepath.Join(t.TempDir(), "restorer.db"), sqlite.Options{EvidenceDir: t.TempDir()})
	if err != nil {
		t.Fatalf("open restorer: %v", err)
	}
	defer restorer.Close()
	if _, err := restorer.Restore(ctx, store.BackupRef{
		DBFile: backup.BackupFile, EvidenceDir: filepath.Join(filepath.Dir(backup.BackupFile), "attachments"),
	}, store.RestoreTarget{
		DBFile: filepath.Join(dirB, "ledger.db"), EvidenceDir: filepath.Join(dirB, "attachments"),
	}); err != nil {
		t.Fatalf("restore: %v", err)
	}
	baseB, _ := newTestServer(t, apitest.Options{
		FixedNow: now, DataDir: dirB, Case: "b14-after", Segment: 1, Principals: principals, Hooks: &apitest.Hooks{},
	})
	cpa, _ := humanSession(t, baseB, "cpa-griffin")
	if got := draftCount(t, baseB, cpa); got != 1 {
		t.Fatalf("drafts in the restored ledger = %d, want 1 (the in-flight create is lost)", got)
	}
	if id := create(baseB, "B14 committed before backup"); id != committed {
		t.Fatalf("resend of the committed create made %s, want its first result %s", id, committed)
	}
	again := create(baseB, "B14 in flight at backup")
	if id := create(baseB, "B14 in flight at backup"); id != again {
		t.Fatalf("second resend of the lost create made %s, want %s", id, again)
	}
	if got := draftCount(t, baseB, cpa); got != 2 {
		t.Fatalf("drafts after resends = %d, want 2", got)
	}
}
