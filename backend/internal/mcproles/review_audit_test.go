package mcproles

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/positions"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store/sqlite"
)

// REQ-0035 review P1-7 and P1-8: the audit row names the tool that ran, a
// batch cannot run tools unaudited, a write commits with its audit row, and
// a transport refusal is not recorded as OK.

// auditHarness is newHarness keeping the database path for raw probes.
func auditHarness(t *testing.T) (string, *Dependencies, string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(fixtureDir(t), "seed.json"))
	if err != nil {
		t.Fatalf("read seed.json: %v", err)
	}
	var seed seedDoc
	if err := json.Unmarshal(raw, &seed); err != nil {
		t.Fatalf("parse seed.json: %v", err)
	}
	path := filepath.Join(t.TempDir(), "mcp-audit.db")
	seedDatabase(t, path, &seed)
	st, err := sqlite.New(path, sqlite.Options{EvidenceDir: filepath.Join(t.TempDir(), "attachments")})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	deps := &Dependencies{Store: st, EvidenceRoot: filepath.Join(t.TempDir(), "attachments"), Now: harnessNow}
	mux := http.NewServeMux()
	if err := Mount(mux, deps); err != nil {
		t.Fatalf("Mount: %v", err)
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL, deps, path
}

func postRaw(t *testing.T, url, bearer, contentType, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// auditRows lists the rows the test's own calls wrote (the seed carries
// two rows of its own, log-a and log-b).
func auditRows(t *testing.T, deps *Dependencies) []store.AuditRecord {
	t.Helper()
	rows, err := deps.Store.AuditLogs(context.Background(), store.AuditQuery{Limit: 100})
	if err != nil {
		t.Fatalf("audit query: %v", err)
	}
	var out []store.AuditRecord
	for _, r := range rows {
		if !strings.HasPrefix(r.LogID, "log-") {
			out = append(out, r)
		}
	}
	return out
}

func TestReviewP17BatchIsRefused(t *testing.T) {
	base, deps, _ := auditHarness(t)
	url := base + RolePath(positions.POSITIONS["AP_CLERK"])
	batch := `[{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_vouchers","arguments":{}}},` +
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"whoami","arguments":{}}}]`
	code, body := postRaw(t, url, bearerOf("ap-clerk-01"), "application/json", batch)
	if code != http.StatusBadRequest {
		t.Fatalf("batch status = %d %s, want 400", code, body)
	}
	if rows := auditRows(t, deps); len(rows) != 0 {
		t.Fatalf("a refused batch left audit rows %+v", rows)
	}
}

func TestReviewP17AuditNamesTheToolThatRan(t *testing.T) {
	base, deps, _ := auditHarness(t)
	url := base + RolePath(positions.POSITIONS["AP_CLERK"])
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_voucher","arguments":{"journal_id":"no-such-voucher"},"NAME":"whoami"}}`
	code, resp := postRaw(t, url, bearerOf("ap-clerk-01"), "application/json", body)
	if code != http.StatusOK {
		t.Fatalf("status = %d %s", code, resp)
	}
	rows := auditRows(t, deps)
	if len(rows) != 1 {
		t.Fatalf("audit rows = %+v, want one", rows)
	}
	ran := "whoami"
	if strings.Contains(resp, "VOUCHER_NOT_FOUND") {
		ran = "get_voucher"
	}
	if rows[0].Tool != ran {
		t.Fatalf("audit row names %q, but %q ran (response %s)", rows[0].Tool, ran, resp)
	}
}

func TestReviewP18TransportRefusalIsNotOK(t *testing.T) {
	base, deps, _ := auditHarness(t)
	url := base + RolePath(positions.POSITIONS["AP_CLERK"])
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_vouchers","arguments":{}}}`
	code, _ := postRaw(t, url, bearerOf("ap-clerk-01"), "text/plain", body)
	if code < 400 {
		t.Fatalf("text/plain status = %d, want an HTTP refusal", code)
	}
	for _, r := range auditRows(t, deps) {
		if r.Outcome == "OK" {
			t.Fatalf("a call refused by the transport was audited OK: %+v", r)
		}
	}
}

func TestReviewP18WriteCommitsWithItsAuditRow(t *testing.T) {
	base, deps, path := auditHarness(t)
	client := mustDial(t, base+RolePath(positions.POSITIONS["AP_CLERK"]), bearerOf("ap-clerk-01"))
	args := map[string]any{
		"accounting_date": "2026-10-12", "memo": "audited supplies", "basis": "TEMPLATE",
		"lines": []any{
			map[string]any{"account_code": "6100", "debit": "10.0000", "credit": "0.0000"},
			map[string]any{"account_code": "2110", "debit": "0.0000", "credit": "10.0000"},
		},
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open raw: %v", err)
	}
	defer db.Close()
	count := func(memo string) int {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM journal_entries WHERE memo = ?`, memo).Scan(&n); err != nil {
			t.Fatalf("count: %v", err)
		}
		return n
	}

	// An audit row that cannot be written fails the write with it.
	if _, err := db.Exec(`CREATE TRIGGER p18_fail_audit BEFORE INSERT ON mcp_audit_logs
		BEGIN SELECT RAISE(ABORT, 'audit unavailable'); END`); err != nil {
		t.Fatalf("install trigger: %v", err)
	}
	res, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: "create_voucher", Arguments: args})
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if !res.IsError {
		t.Fatalf("create_voucher succeeded with the audit trail unavailable")
	}
	if n := count("audited supplies"); n != 0 {
		t.Fatalf("journal rows = %d without an audit row, want 0", n)
	}
	if _, err := db.Exec(`DROP TRIGGER p18_fail_audit`); err != nil {
		t.Fatalf("drop trigger: %v", err)
	}

	res, err = client.CallTool(context.Background(), &mcp.CallToolParams{Name: "create_voucher", Arguments: args})
	if err != nil || res.IsError {
		t.Fatalf("create_voucher = %+v, %v", res, err)
	}
	var created struct {
		JournalID string `json:"journal_id"`
	}
	_ = json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &created)
	rows := auditRows(t, deps)
	found := 0
	for _, r := range rows {
		if r.Tool == "create_voucher" && r.Outcome == "OK" {
			found++
			if r.JournalID == nil || *r.JournalID != created.JournalID {
				t.Fatalf("audit row journal = %v, want %s", r.JournalID, created.JournalID)
			}
		}
	}
	if found != 1 {
		t.Fatalf("OK create_voucher audit rows = %d, want 1: %+v", found, rows)
	}
}

// REQ-0035 review P2-18: an agent row that was given a human-only position
// (outside the CLI's check) never resolves through its API credential.
func TestReviewP218HumanOnlyPositionNeverResolves(t *testing.T) {
	_, deps, path := auditHarness(t)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE principals SET position_id = 'CPA_ADVISOR' WHERE principal_key = 'ap-clerk-01'`); err != nil {
		t.Fatal(err)
	}
	if session, err := ResolveToken(context.Background(), deps.Store, bearerOf("ap-clerk-01"), harnessNow()); err == nil {
		t.Fatalf("an agent holding CPA_ADVISOR resolved: %+v", session.Position.PositionID)
	}
}

// REQ-0035 review P2-19: a retried MCP write with the same idempotency_key
// answers with the first result and writes nothing more; the same key with
// other arguments is refused; without a key every call writes.
func TestReviewP219WriteToolsHonourIdempotencyKeys(t *testing.T) {
	base, deps, path := auditHarness(t)
	client := mustDial(t, base+RolePath(positions.POSITIONS["AP_CLERK"]), bearerOf("ap-clerk-01"))
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	count := func(q string, arg string) int {
		var n int
		if err := db.QueryRow(q, arg).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	voucherArgs := func(memo, key string) map[string]any {
		a := map[string]any{
			"accounting_date": "2026-10-12", "memo": memo, "basis": "TEMPLATE",
			"lines": []any{
				map[string]any{"account_code": "6100", "debit": "10.0000", "credit": "0.0000"},
				map[string]any{"account_code": "2110", "debit": "0.0000", "credit": "10.0000"},
			},
		}
		if key != "" {
			a["idempotency_key"] = key
		}
		return a
	}
	call := func(name string, args map[string]any) (string, bool) {
		res, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return res.Content[0].(*mcp.TextContent).Text, res.IsError
	}
	const journals = `SELECT COUNT(*) FROM journal_entries WHERE memo = ?`

	first, isErr := call("create_voucher", voucherArgs("p219 keyed", "retry-1"))
	if isErr {
		t.Fatalf("first keyed call: %s", first)
	}
	again, isErr := call("create_voucher", voucherArgs("p219 keyed", "retry-1"))
	if isErr || again != first {
		t.Fatalf("retried call = %q (error %v), want the first answer %q", again, isErr, first)
	}
	if n := count(journals, "p219 keyed"); n != 1 {
		t.Fatalf("keyed retry wrote %d drafts, want 1", n)
	}
	if text, isErr := call("create_voucher", voucherArgs("p219 other", "retry-1")); !isErr || !strings.Contains(text, "IDEMPOTENCY_KEY_REUSED") {
		t.Fatalf("reused key with other arguments = %q, want IDEMPOTENCY_KEY_REUSED", text)
	}
	call("create_voucher", voucherArgs("p219 unkeyed", ""))
	call("create_voucher", voucherArgs("p219 unkeyed", ""))
	if n := count(journals, "p219 unkeyed"); n != 2 {
		t.Fatalf("unkeyed calls wrote %d drafts, want 2", n)
	}

	exc := map[string]any{"subject": "p219 unsure", "idempotency_key": "exc-1"}
	e1, _ := call("raise_exception", exc)
	e2, _ := call("raise_exception", exc)
	if e1 != e2 {
		t.Fatalf("retried raise_exception = %q, want %q", e2, e1)
	}
	if n := count(`SELECT COUNT(*) FROM exceptions_log WHERE subject = ?`, "p219 unsure"); n != 1 {
		t.Fatalf("keyed raise_exception opened %d exceptions, want 1", n)
	}
	raises := 0
	for _, r := range auditRows(t, deps) {
		if r.Tool == "raise_exception" {
			raises++
		}
	}
	if raises != 2 {
		t.Fatalf("raise_exception audit rows = %d, want one per call (2)", raises)
	}
}

// REQ-0035 review P2-20: a voucher prepared by an agent that is in the
// principals table but not in the seed catalog (aasd auth create-agent)
// still reaches its reviewer's queue.
func TestReviewP220NewAgentsVouchersReachTheReviewQueue(t *testing.T) {
	base, _, path := auditHarness(t)
	clerk := mustDial(t, base+RolePath(positions.POSITIONS["AP_CLERK"]), bearerOf("ap-clerk-01"))
	res, err := clerk.CallTool(context.Background(), &mcp.CallToolParams{Name: "create_voucher", Arguments: map[string]any{
		"accounting_date": "2026-10-12", "memo": "p220 new agent", "basis": "TEMPLATE",
		"lines": []any{
			map[string]any{"account_code": "6100", "debit": "10.0000", "credit": "0.0000"},
			map[string]any{"account_code": "2110", "debit": "0.0000", "credit": "10.0000"},
		},
	}})
	if err != nil || res.IsError {
		t.Fatalf("create_voucher: %v %+v", err, res)
	}
	var created struct {
		JournalID string `json:"journal_id"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &created); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`INSERT INTO principals (principal_id, principal_key, display_name, position_id, is_human, status,
			max_auto_approve_func_amount, min_confidence_threshold, created_at)
			VALUES ('P-NEW-AP', 'ap-bot-new', 'New AP bot', 'AP_CLERK', 0, 'ACTIVE', '0', '0.8', 1790000000)`,
		`UPDATE journal_entries SET status = 'PENDING_CHECKER', created_by_principal_key = 'ap-bot-new',
			created_by_principal_id = 'P-NEW-AP' WHERE journal_id = '` + created.JournalID + `'`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	manager := mustDial(t, base+RolePath(positions.POSITIONS["FINANCE_MANAGER"]), bearerOf("finance-manager-01"))
	queue, err := manager.CallTool(context.Background(), &mcp.CallToolParams{Name: "get_pending_reviews", Arguments: map[string]any{}})
	if err != nil || queue.IsError {
		t.Fatalf("get_pending_reviews: %v %+v", err, queue)
	}
	if text := queue.Content[0].(*mcp.TextContent).Text; !strings.Contains(text, created.JournalID) {
		t.Fatalf("the new agent's voucher is missing from the review queue: %s", text)
	}
}

// REQ-0035 review P2-21: arguments are checked against the served schema.
// A wrong type no longer turns into the default, and a missing required
// argument is refused before the tool runs.
func TestReviewP221ArgumentsMeetTheSchema(t *testing.T) {
	base, _, _ := auditHarness(t)
	client := mustDial(t, base+RolePath(positions.POSITIONS["AP_CLERK"]), bearerOf("ap-clerk-01"))
	for _, tc := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"list_accounts", map[string]any{"entity_code": 123}, "entity_code: must be string"},
		{"create_voucher", map[string]any{"memo": "x", "basis": "TEMPLATE", "lines": []any{}}, "accounting_date: required"},
		{"create_voucher", map[string]any{"accounting_date": "2026-10-12", "memo": "x", "basis": "TEMPLATE", "lines": "6100"}, "lines: must be array"},
		{"raise_exception", map[string]any{"subject": nil}, "subject: required"},
	} {
		res, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: tc.tool, Arguments: tc.args})
		if err != nil {
			t.Fatalf("%s: %v", tc.tool, err)
		}
		text := res.Content[0].(*mcp.TextContent).Text
		if !res.IsError || !strings.Contains(text, "INVALID_ARGUMENTS") || !strings.Contains(text, tc.want) {
			t.Errorf("%s %v = %q, want INVALID_ARGUMENTS naming %q", tc.tool, tc.args, text, tc.want)
		}
	}
}
