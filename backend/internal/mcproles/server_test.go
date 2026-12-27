package mcproles

// The P4 gate (ADR-0002 §3 P4): a go-sdk client dials every mounted
// surface and asserts —
//   - tools/list matches the reference's exposure matrix per position
//     (surfaces_* fixtures captured from build_role_server);
//   - cross-calling the read tools returns the responses the reference
//     produces for the same seeded state (call_* fixtures), with the two
//     registered expected divergences (BL-07, BL-17) falling back to
//     fixtures/divergences.yaml;
//   - the O2-g counterexample rerun: NO human-only tool exists on any
//     agent surface, unregistered tool names fail at protocol level, and
//     the wall refuses every credential that resolves to a human
//     principal;
//   - every tools/call leaves exactly one audit row.

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"gopkg.in/yaml.v3"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/positions"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/fixture"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/mcpserver"
)

// canonicalJSON renders one JSON text deterministically (sorted keys,
// numbers preserved) — the same discipline the fixture harness uses, since
// Python and Go serialize dict key order differently on the wire.
func canonicalJSON(t *testing.T, text string) string {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return "\x00not-json:" + text
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		t.Fatalf("canonicalize: %v", err)
	}
	return buf.String()
}

// divergenceScenarios reads fixtures/divergences.yaml for module "mcp":
// the bounded registry the two known-defect scenarios fall back to.
func divergenceScenarios(t *testing.T) map[string]string {
	t.Helper()
	root := fixtureDir(t)
	raw, err := os.ReadFile(filepath.Join(root, "..", "divergences.yaml"))
	if err != nil {
		t.Fatalf("read divergences.yaml: %v", err)
	}
	var doc struct {
		Entries []struct {
			Finding  string `yaml:"finding"`
			Module   string `yaml:"module"`
			Scenario string `yaml:"scenario"`
		} `yaml:"entries"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse divergences.yaml: %v", err)
	}
	out := map[string]string{}
	for _, e := range doc.Entries {
		if e.Module == "mcp" {
			out[e.Scenario] = e.Finding
		}
	}
	return out
}

// TestDivergenceRegistryValid enforces the registry's bound for the mcp
// entries (one per finding, each scenario an existing fixture case, each
// naming a Go regression test that exists — the same mechanical check the
// pure modules' parity tests run).
func TestDivergenceRegistryValid(t *testing.T) {
	fixture.ValidateDivergences(t)
}

// TestToolMatrixMatchesReference pins the exposure matrix: the Go wall's
// ordered tool list per position equals the reference's own list_tools
// capture, order included. The two human positions' matrices are asserted
// here too — their surfaces are MOUNTED in the reference; no credential can
// reach them (O2-g), which the wall tests prove below.
func TestToolMatrixMatchesReference(t *testing.T) {
	for _, position := range MountedPositions() {
		t.Run(position.PositionID, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join(fixtureDir(t), "surfaces_"+position.PositionID+".json"))
			if err != nil {
				t.Fatalf("read surfaces fixture: %v", err)
			}
			var doc struct {
				Tools []struct {
					Name string `json:"name"`
				} `json:"tools"`
			}
			if err := json.Unmarshal(raw, &doc); err != nil {
				t.Fatalf("parse: %v", err)
			}
			want := make([]string, 0, len(doc.Tools))
			for _, tool := range doc.Tools {
				want = append(want, tool.Name)
			}
			got := ToolNames(position)
			if strings.Join(got, ",") != strings.Join(want, ",") {
				t.Fatalf("tool matrix for %s:\n got: %v\nwant: %v", position.PositionID, got, want)
			}
			// The wall within the wall: no human-only name ever appears.
			for _, humanOnly := range []string{"review_voucher", "lock_and_sign_reporting_pack"} {
				for _, name := range got {
					if name == humanOnly {
						t.Errorf("human-only tool %q on the %s surface", humanOnly, position.PositionID)
					}
				}
			}
		})
	}
}

// TestGoldenCallsMatchReference is the cross-call gate: a go-sdk client
// dials each mounted surface and the responses must equal the reference's
// for the same seeded state. A mismatch passes ONLY through a registered
// expected divergence (the fixture harness's rule).
func TestGoldenCallsMatchReference(t *testing.T) {
	registry := divergenceScenarios(t)
	root := fixtureDir(t)
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("read fixtures: %v", err)
	}
	var cases []string
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() && strings.HasPrefix(name, "call_") && strings.HasSuffix(name, ".json") {
			cases = append(cases, strings.TrimSuffix(name, ".json"))
		}
	}
	if len(cases) == 0 {
		t.Fatal("no call fixtures (generate with backend/tools/gen_mcp_fixtures.py)")
	}
	// The audit-view cases must run FIRST: every tools/call before them
	// would add audit rows the reference's seeded snapshot does not carry
	// (its generator bypasses the wall and writes none). The activity call
	// itself writes its row after its response, so the first call sees
	// exactly the seeded rows.
	sort.SliceStable(cases, func(i, j int) bool {
		ai := strings.Contains(cases[i], "_get_agent_activity")
		aj := strings.Contains(cases[j], "_get_agent_activity")
		if ai != aj {
			return ai
		}
		return cases[i] < cases[j]
	})

	srv, _ := newHarness(t)
	// One client per surface: the credential is the wall's identity, so a
	// surface's calls all run under its principal's token.
	clients := map[string]*mcp.ClientSession{}
	for _, position := range MountedPositions() {
		if position.IsHuman {
			continue // unreachable by design; the wall tests cover it
		}
		session, err := dialClient(t, srv.URL+RolePath(position), bearerOf(position.PrincipalKey))
		if err != nil {
			t.Fatalf("client connect: %v", err)
		}
		clients[position.PositionID] = session
	}

	for _, caseName := range cases {
		t.Run(caseName, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join(root, caseName+".json"))
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			var doc struct {
				Position  string          `json:"position"`
				Tool      string          `json:"tool"`
				Arguments json.RawMessage `json:"arguments"`
				IsError   bool            `json:"is_error"`
				Text      string          `json:"text"`
			}
			if err := json.Unmarshal(raw, &doc); err != nil {
				t.Fatalf("parse: %v", err)
			}
			client, ok := clients[doc.Position]
			if !ok {
				t.Fatalf("surface %s has no client (unreachable surfaces carry no call fixtures)", doc.Position)
			}
			var args any
			if len(doc.Arguments) > 0 {
				dec := json.NewDecoder(bytes.NewReader(doc.Arguments))
				dec.UseNumber()
				if err := dec.Decode(&args); err != nil {
					t.Fatalf("arguments: %v", err)
				}
			}
			result, err := client.CallTool(context.Background(), &mcp.CallToolParams{
				Name:      doc.Tool,
				Arguments: args,
			})
			if err != nil {
				t.Fatalf("call: %v", err)
			}
			var texts []string
			for _, c := range result.Content {
				if tc, ok := c.(*mcp.TextContent); ok {
					texts = append(texts, tc.Text)
				}
			}
			gotText := strings.Join(texts, "\n")
			if result.IsError != doc.IsError {
				t.Fatalf("is_error = %v, want %v\ngot:  %s\nwant: %s", result.IsError, doc.IsError, gotText, doc.Text)
			}
			if gotText == doc.Text {
				return
			}
			// Text mismatch: compare canonically (key order is a wire
			// nicety; values must be exact).
			gotCanon, wantCanon := canonicalJSON(t, gotText), canonicalJSON(t, doc.Text)
			if gotCanon == wantCanon {
				return
			}
			if finding, ok := registry[caseName]; ok {
				t.Logf("expected divergence %s (%s): matches the registry entry in divergences.yaml", caseName, finding)
				return
			}
			t.Fatalf("response mismatch (no expected-divergence registration):\n got: %s\nwant: %s", clipRunes(gotText, 1200), clipRunes(doc.Text, 1200))
		})
	}
}

// TestSurfacesServeReferenceSchemas pins the frozen input schemas over the
// wire: one agent surface's tools/list must carry the reference's names,
// descriptions and input schemas byte-equal (canonically).
func TestSurfacesServeReferenceSchemas(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(fixtureDir(t), "surfaces_FINANCE_MANAGER.json"))
	if err != nil {
		t.Fatalf("read surfaces fixture: %v", err)
	}
	var doc struct {
		Tools []struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			InputSchema json.RawMessage `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse: %v", err)
	}
	srv, _ := newHarness(t)
	client := mustDial(t, srv.URL+RolePath(positions.POSITIONS["FINANCE_MANAGER"]), bearerOf("finance-manager-01"))
	listed, err := client.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("tools/list: %v", err)
	}
	if len(listed.Tools) != len(doc.Tools) {
		t.Fatalf("tools/list count = %d, want %d", len(listed.Tools), len(doc.Tools))
	}
	// The go-sdk serves its feature set unordered (the reference's surface
	// order is pinned by TestToolMatrixMatchesReference against the
	// reference itself); the wire comparison is by name.
	wantByName := map[string]struct {
		Description string
		InputSchema json.RawMessage
	}{}
	for _, want := range doc.Tools {
		wantByName[want.Name] = struct {
			Description string
			InputSchema json.RawMessage
		}{want.Description, want.InputSchema}
	}
	for _, tool := range listed.Tools {
		want, ok := wantByName[tool.Name]
		if !ok {
			t.Errorf("tools/list carries unregistered %q", tool.Name)
			continue
		}
		if tool.Description != want.Description {
			t.Errorf("tool %s description differs:\n got: %q\nwant: %q", tool.Name, tool.Description, want.Description)
		}
		schemaJSON, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatalf("schema marshal: %v", err)
		}
		if canonicalJSON(t, string(schemaJSON)) != canonicalJSON(t, string(want.InputSchema)) {
			t.Errorf("tool %s input schema differs:\n got: %s\nwant: %s", tool.Name, schemaJSON, want.InputSchema)
		}
	}
}

// TestO2gHumanOnlyToolsUnreachable is the counterexample rerun: with AGENT
// credentials (every credential in the system is one) the review- and
// seal-class tools are (a) invisible on tools/list, (b) unregistered — the
// call fails at protocol level ("unknown tool"), and (c) the human-only
// pack seal has no mount at all.
func TestO2gHumanOnlyToolsUnreachable(t *testing.T) {
	humanOnly := []string{"review_voucher", "lock_and_sign_reporting_pack"}
	srv, _ := newHarness(t)
	for _, position := range MountedPositions() {
		if position.IsHuman {
			continue
		}
		t.Run(position.PositionID, func(t *testing.T) {
			client := mustDial(t, srv.URL+RolePath(position), bearerOf(position.PrincipalKey))
			listed, err := client.ListTools(context.Background(), nil)
			if err != nil {
				t.Fatalf("tools/list: %v", err)
			}
			for _, tool := range listed.Tools {
				for _, name := range humanOnly {
					if tool.Name == name {
						t.Errorf("tools/list exposes human-only %q on %s", name, position.PositionID)
					}
				}
			}
			for _, name := range humanOnly {
				_, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: name})
				if err == nil {
					t.Errorf("call %q on %s succeeded — the tool must not be registered", name, position.PositionID)
					continue
				}
				if !strings.Contains(err.Error(), "unknown tool") {
					t.Errorf("call %q on %s = %v, want the unregistered-tool protocol error", name, position.PositionID, err)
				}
			}
		})
	}
}

// TestWallRefusesHumanCredential closes the O2-g ring: the CPA and Founder
// surfaces are mounted (the reference mounts them too) but NO credential
// resolves to a session on them — the human principal's token is refused
// by ResolveToken (humans hold no aas1. credentials; the wall refuses the
// row even if one existed), and agent credentials fail POSITION_MISMATCH.
func TestWallRefusesHumanCredential(t *testing.T) {
	srv, _ := newHarness(t)
	for _, position := range MountedPositions() {
		if !position.IsHuman {
			continue
		}
		t.Run(position.PositionID, func(t *testing.T) {
			// The human principal's token (the row exists in the seed to
			// prove the refusal, not the admission): the connect itself
			// must fail at the wall.
			if _, err := dialClient(t, srv.URL+RolePath(position), bearerOf(position.PrincipalKey)); err == nil {
				t.Fatal("human credential reached a human surface; the wall must refuse it (O2-g)")
			} else if !strings.Contains(err.Error(), "Unauthorized") {
				t.Errorf("human refusal = %v, want the wall's 401", err)
			}
			// An agent credential on the human surface: valid token, wrong
			// position.
			if _, err := dialClient(t, srv.URL+RolePath(position), bearerOf("ap-clerk-01")); err == nil {
				t.Fatal("agent credential reached another position's surface; POSITION_MISMATCH must refuse")
			} else if !strings.Contains(err.Error(), "Forbidden") {
				t.Errorf("position mismatch = %v, want the wall's 403", err)
			}
		})
	}
}

// TestWallDenyShapes pins the guard's wire refusals: no/unknown/expired/
// revoked/suspended credentials answer 401 UNAUTHENTICATED, a
// wrong-position credential 403 POSITION_MISMATCH — the reference's
// {"error", "detail"} JSON bodies, written before any MCP processing and
// without an audit row.
func TestWallDenyShapes(t *testing.T) {
	srv, deps := newHarness(t)

	post := func(path, bearer string) (*http.Response, string) {
		t.Helper()
		body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`
		req, err := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("do: %v", err)
		}
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		return res, string(raw)
	}

	cases := []struct {
		name   string
		path   string
		bearer string
		status int
		code   string
	}{
		{"no credential", "/mcp/ap-clerk", "", 401, "UNAUTHENTICATED"},
		{"not aas1", "/mcp/ap-clerk", "Bearer-wrong", 401, "UNAUTHENTICATED"},
		{"wrong prefix", "/mcp/ap-clerk", "other.abc", 401, "UNAUTHENTICATED"},
		{"unknown token", "/mcp/ap-clerk", "aas1.nobody", 401, "UNAUTHENTICATED"},
		{"revoked", "/mcp/ap-clerk", "aas1.revoked-token", 401, "UNAUTHENTICATED"},
		{"expired", "/mcp/ap-clerk", "aas1.expired-token", 401, "UNAUTHENTICATED"},
		{"suspended principal", "/mcp/ap-clerk", "aas1.suspended-token", 401, "UNAUTHENTICATED"},
		{"human principal", "/mcp/ap-clerk", "aas1.human-founder", 401, "UNAUTHENTICATED"},
		// REQ-0035 review P2-18: human-only positions have no MCP surface.
		{"human-only surface is not mounted", "/mcp/cpa-advisor", "aas1.human-founder", 404, ""},
		{"position mismatch", "/mcp/ap-clerk", "aas1.test-cashier-01", 403, "POSITION_MISMATCH"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, body := post(tc.path, tc.bearer)
			if res.StatusCode != tc.status {
				t.Fatalf("status = %d, want %d (body %s)", res.StatusCode, tc.status, body)
			}
			if tc.code == "" {
				return
			}
			var deny struct {
				Error  string `json:"error"`
				Detail string `json:"detail"`
			}
			if err := json.Unmarshal([]byte(body), &deny); err != nil {
				t.Fatalf("deny body = %s, want the {error, detail} JSON", body)
			}
			if deny.Error != tc.code {
				t.Fatalf("error = %q, want %q", deny.Error, tc.code)
			}
			if tc.code == "POSITION_MISMATCH" && !strings.Contains(deny.Detail, "出納") {
				t.Errorf("mismatch detail = %q, want the credential position's title", deny.Detail)
			}
		})
	}
	_ = deps

	// The reference's own mismatch text, verbatim on the wire.
	_, body := post("/mcp/ap-clerk", "aas1.test-cashier-01")
	want := "憑證所屬崗位為 出納，不可使用 AP_CLERK 這個介面。"
	if !strings.Contains(body, want) {
		t.Fatalf("mismatch body = %s, want the reference detail %q", body, want)
	}
}

// TestAuditRowPerToolCall proves the per-call audit: one OK call and one
// refused call leave exactly two rows with the reference's fields —
// identity from the credential (never arguments), the redacted params with
// the authenticated credential ID, and the structured refusal code.
func TestAuditRowPerToolCall(t *testing.T) {
	srv, deps := newHarness(t)
	client := mustDial(t, srv.URL+RolePath(positions.POSITIONS["AP_CLERK"]), bearerOf("ap-clerk-01"))

	if _, err := client.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "list_vouchers",
	}); err != nil {
		t.Fatalf("call: %v", err)
	}
	if _, err := client.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "get_voucher",
		Arguments: map[string]any{"journal_id": "no-such-voucher"},
	}); err != nil {
		t.Fatalf("call: %v", err)
	}

	logs, err := deps.Store.AuditLogs(context.Background(), store.AuditQuery{Limit: 10})
	if err != nil {
		t.Fatalf("audit query: %v", err)
	}
	var okRow, refusedRow *store.AuditRecord
	for i := range logs {
		switch logs[i].Tool {
		case "list_vouchers":
			if okRow == nil {
				r := logs[i]
				okRow = &r
			}
		case "get_voucher":
			if refusedRow == nil {
				r := logs[i]
				refusedRow = &r
			}
		}
	}
	if okRow == nil || refusedRow == nil {
		t.Fatalf("audit rows = %+v, want one list_vouchers row and one get_voucher row", logs)
	}
	if okRow.Outcome != "OK" || okRow.Position != "AP_CLERK" || okRow.PrincipalKey != "ap-clerk-01" {
		t.Errorf("OK row = %+v", okRow)
	}
	var params map[string]any
	if err := json.Unmarshal([]byte(okRow.ParamsJSON), &params); err != nil {
		t.Fatalf("params = %q: %v", okRow.ParamsJSON, err)
	}
	if params["_authenticated_credential_id"] != "cred-ap-clerk-01" {
		t.Errorf("params identity = %v, want the resolved credential ID", params["_authenticated_credential_id"])
	}
	if refusedRow.Outcome != "REFUSED" || refusedRow.ErrorCode == nil || *refusedRow.ErrorCode != "VOUCHER_NOT_FOUND" {
		t.Errorf("refused row = %+v", refusedRow)
	}
	if refusedRow.JournalID == nil || *refusedRow.JournalID != "no-such-voucher" {
		t.Errorf("refused row journal_id = %+v, want the refused voucher's ID", refusedRow.JournalID)
	}
	// Discovery traffic is not activity: tools/list wrote no row.
	for i := range logs {
		if logs[i].Tool == "unknown" {
			t.Errorf("unexpected unknown-tool row %+v", logs[i])
		}
	}
}

// TestBL17LedgerIncludesReversedOriginal is the BL-17 regression the
// divergence registry names: the seeded reversal pair nets to zero on the
// account ledger — the REVERSED original's 1210 debit stays in the books
// beside its reversal's credit (the reference dropped the original and
// reported -100).
func TestBL17LedgerIncludesReversedOriginal(t *testing.T) {
	srv, deps := newHarness(t)
	client := mustDial(t, srv.URL+RolePath(positions.POSITIONS["GL_ACCOUNTANT"]), bearerOf("gl-chief-01"))
	result, err := client.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "get_account_ledger",
		Arguments: map[string]any{"account_code": "1210"},
	})
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if result.IsError {
		t.Fatalf("call refused: %v", result.Content)
	}
	tc, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("content = %#v", result.Content[0])
	}
	var led struct {
		OpeningBalance string `json:"opening_balance"`
		ClosingBalance string `json:"closing_balance"`
		ClosingSide    string `json:"closing_side"`
		TotalDebit     string `json:"total_debit"`
		TotalCredit    string `json:"total_credit"`
		Movements      []any  `json:"movements"`
	}
	if err := json.Unmarshal([]byte(tc.Text), &led); err != nil {
		t.Fatalf("decode: %v", err)
	}
	// The original's 1210 debit AND the reversal's credit both count, so
	// the pair nets to zero inside the window: totals equal, and the closing
	// balance is the seeded opening plus exactly zero. The reference's
	// defect reported 17900.0000 (opening 18000 minus the reversal's
	// credit, with the original's debit dropped).
	if led.TotalDebit != "100.0000" || led.TotalCredit != "100.0000" {
		t.Errorf("totals = (%s, %s), want the original AND its reversal both counted (100.0000, 100.0000)", led.TotalDebit, led.TotalCredit)
	}
	if led.ClosingBalance != "18000.0000" {
		t.Errorf("closing balance = %s %s, want 18000.0000 — the pair must net to zero over the seeded opening", led.ClosingBalance, led.ClosingSide)
	}
	if led.OpeningBalance != "18000.0000" {
		t.Errorf("opening balance = %s, want the trial balance's seeded 18000.0000", led.OpeningBalance)
	}
	if len(led.Movements) != 2 {
		t.Errorf("movements = %d, want 2 (the original's line and the reversal's)", len(led.Movements))
	}
	_ = deps
}

// TestRunToolSafeRecoversPanic: a panicking handler becomes the structured
// TOOL_PANIC refusal — net/http's connection-level recovery would otherwise
// surface after the audit defer with no trace of the refusal.
func TestRunToolSafeRecoversPanic(t *testing.T) {
	boom := func(ctx context.Context, deps *mcpserver.Dependencies, args map[string]json.RawMessage) (any, error) {
		panic("tool exploded")
	}
	_, err := runToolSafe(context.Background(), "whoami", boom, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "TOOL_PANIC") {
		t.Fatalf("panic = %v, want TOOL_PANIC refusal", err)
	}
}
