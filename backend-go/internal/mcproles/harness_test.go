package mcproles

// The shared P4 gate harness: seed the Go store from the generator's
// seed.json, mount every surface on one httptest server, and expose the
// go-sdk client helpers the tests dial with. The seeding writes raw rows
// through the same SQL shapes the adapters use (the test-only raw-disk
// path, like storetest's TamperChain); production code never does this.

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	_ "modernc.org/sqlite"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/domain/voucher"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/store"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/store/sqlite"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/migrations"
	"github.com/pressly/goose/v3"
)

// fixtureDir resolves backend-go/fixtures/mcp from this test's location.
func fixtureDir(t *testing.T) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve test file path")
	}
	return filepath.Join(filepath.Dir(thisFile), "..", "..", "fixtures", "mcp")
}

// seedDoc mirrors the generator's seed.json.
type seedDoc struct {
	Entity       map[string]any    `json:"entity"`
	Period       string            `json:"period"`
	Chart        []map[string]any  `json:"chart"`
	TrialBalance []map[string]any  `json:"trial_balance"`
	Journals     []json.RawMessage `json:"journals"`
	PostedLines  []map[string]any  `json:"posted_lines"`
	AuditRows    []map[string]any  `json:"audit_rows"`
	Exceptions   []map[string]any  `json:"exceptions"`
	Principals   []struct {
		PrincipalID    string `json:"principal_id"`
		PrincipalKey   string `json:"principal_key"`
		DisplayName    string `json:"display_name"`
		PositionID     string `json:"position_id"`
		IsHuman        bool   `json:"is_human"`
		Status         string `json:"status"`
		MaxAutoApprove string `json:"max_auto_approve_func_amount"`
		MinConfidence  string `json:"min_confidence_threshold"`
		CreatedAt      int64  `json:"created_at"`
	} `json:"principals"`
	Credentials []struct {
		CredentialID string `json:"credential_id"`
		PrincipalID  string `json:"principal_id"`
		TokenPrefix  string `json:"token_prefix"`
		TokenHash    string `json:"token_hash"`
		IssuedAt     int64  `json:"issued_at"`
		ExpiresAt    int64  `json:"expires_at"`
		LastUsedAt   *int64 `json:"last_used_at"`
		RevokedAt    *int64 `json:"revoked_at"`
	} `json:"credentials"`
}

// fixedClock is the harness's clock: the wall's and the tools' Now. The
// base date keeps every audit row the test writes AFTER the seeded rows
// (created_at 2026-10-01) and in a deterministic order (one minute per
// call).
var fixedClock = struct {
	current time.Time
}{
	current: time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC),
}

func harnessNow() time.Time {
	fixedClock.current = fixedClock.current.Add(time.Minute)
	return fixedClock.current
}

// newHarness builds one seeded store and its mounted surfaces on an
// httptest server. The bearer header for a position's principal is
// "aas1.test-<principal-key>" (seed.json's credential tokens).
func newHarness(t *testing.T) (*httptest.Server, *Dependencies) {
	t.Helper()
	root := fixtureDir(t)
	raw, err := os.ReadFile(filepath.Join(root, "seed.json"))
	if err != nil {
		t.Fatalf("read seed.json (generate with backend-go/tools/gen_mcp_fixtures.py): %v", err)
	}
	var seed seedDoc
	if err := json.Unmarshal(raw, &seed); err != nil {
		t.Fatalf("parse seed.json: %v", err)
	}

	path := filepath.Join(t.TempDir(), "mcp-fixture.db")
	seedDatabase(t, path, &seed)

	st, err := sqlite.New(path, sqlite.Options{EvidenceDir: filepath.Join(t.TempDir(), "attachments")})
	if err != nil {
		t.Fatalf("open seeded store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	deps := &Dependencies{
		Store:        st,
		EvidenceRoot: filepath.Join(t.TempDir(), "attachments"),
		Now:          harnessNow,
	}
	mux := http.NewServeMux()
	if err := Mount(mux, deps); err != nil {
		t.Fatalf("Mount: %v", err)
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, deps
}

func seedDatabase(t *testing.T, path string, seed *seedDoc) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	defer db.Close()
	ctx := context.Background()
	// The migration set to head (0008 included), exactly as a deployment
	// would carry.
	if err := applyMigrations(ctx, db); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("seed exec: %v\nquery: %s", err, query)
		}
	}

	// Entity.
	entity := seed.Entity
	exec(`INSERT INTO entities (entity_code, legal_name, entity_structure, jurisdiction,
		currency, accounting_standard, tax_id, reporting_status, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, '2026-10-01 00:00:00')`,
		entity["entity_code"], entity["legal_name"], entity["entity_structure"],
		entity["jurisdiction"], entity["currency"], entity["accounting_standard"],
		entity["tax_id"], entity["reporting_status"])

	// Chart.
	for _, a := range seed.Chart {
		exec(`INSERT INTO chart_of_accounts (account_id, entity_code, parent_account_id,
			account_code, account_name, account_type, normal_balance, fs_category,
			default_statement_ref, cash_flow_activity, is_control_account, allow_manual_je,
			tax_code_default, is_active, effective_from, effective_to, created_at)
			VALUES (?, ?, NULL, ?, ?, ?, ?, ?, 'TB', 'OPERATING_WC', 0, 1, NULL, 1, NULL, NULL,
			'2026-10-01 00:00:00')`,
			fmt.Sprintf("%s:%s", seed.Entity["entity_code"], a["account_code"]),
			seed.Entity["entity_code"], a["account_code"], a["account_name"],
			a["account_type"], a["account_type"], a["fs_category"])
	}

	// Legacy trial balance rows (the frozen surface's account source).
	for _, r := range seed.TrialBalance {
		exec(`INSERT INTO trial_balance_accounts (entity_code, account_code, account_name,
			account_type, fs_category, statement_ref, cash_flow_activity, opening_balance,
			period_op_debit, period_op_credit, adjustment_debit, adjustment_credit)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			seed.Entity["entity_code"], r["account_code"], r["account_name"],
			r["account_type"], r["fs_category"], r["statement_ref"], r["cash_flow_activity"],
			r["opening_balance"], r["period_op_debit"], r["period_op_credit"],
			r["adjustment_debit"], r["adjustment_credit"])
	}

	// Journals: every seeded snapshot through the store's own snapshot →
	// column mapping, posted lines beside them.
	for _, snapRaw := range seed.Journals {
		var snap voucher.Snapshot
		if err := json.Unmarshal(snapRaw, &snap); err != nil {
			t.Fatalf("seed journal unmarshal: %v", err)
		}
		delete(snap, "revision") // the insert path writes revision 0
		doc, err := store.JournalDocFromSnapshot(snap)
		if err != nil {
			t.Fatalf("seed journal doc: %v", err)
		}
		pairs, err := store.JournalDocPairs(doc, store.SQLiteTS)
		if err != nil {
			t.Fatalf("seed journal pairs: %v", err)
		}
		var cols, ph []string
		var args []any
		for _, p := range pairs {
			cols = append(cols, p.Col)
			ph = append(ph, "?")
			args = append(args, p.Val)
		}
		cols = append(cols, "revision")
		ph = append(ph, "?")
		args = append(args, 0)
		exec(`INSERT INTO journal_entries (`+strings.Join(cols, ", ")+`) VALUES (`+strings.Join(ph, ", ")+`)`, args...)
	}
	for _, l := range seed.PostedLines {
		exec(`INSERT INTO journal_lines (line_id, journal_id, entity_code, line_number,
			account_id, account_code, account_name, period_code, entry_layer, accounting_date,
			tx_currency, exchange_rate, tx_debit, tx_credit, func_debit, func_credit,
			counterparty_id, counterparty_name, tax_code_id, func_tax_amount, business_use_pct,
			statement_ref, memo, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			l["line_id"], l["journal_id"], l["entity_code"], l["line_number"], l["account_id"],
			l["account_code"], l["account_name"], l["period_code"], l["entry_layer"],
			l["accounting_date"], l["tx_currency"], l["exchange_rate"], l["tx_debit"],
			l["tx_credit"], l["func_debit"], l["func_credit"], l["counterparty_id"],
			l["counterparty_name"], l["tax_code_id"], l["func_tax_amount"],
			l["business_use_pct"], l["statement_ref"], l["memo"], "2026-10-15 00:00:00")
	}

	// Audit rows and exceptions, verbatim.
	for _, a := range seed.AuditRows {
		exec(`INSERT INTO mcp_audit_logs (log_id, position, principal_key, tool, outcome,
			error_code, error_message, entity_code, journal_id, params_json,
			document_sha256s, duration_ms, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			a["log_id"], a["position"], a["principal_key"], a["tool"], a["outcome"],
			a["error_code"], a["error_message"], a["entity_code"], a["journal_id"],
			a["params_json"], a["document_sha256s"], a["duration_ms"], sqliteTSOf(a["created_at"]))
	}
	for _, e := range seed.Exceptions {
		exec(`INSERT INTO exceptions_log (exception_id, entity_code, journal_id, subject,
			detail, raised_by_principal_key, raised_by_position, status,
			resolved_by_principal_key, resolution_note, created_at, resolved_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			e["exception_id"], e["entity_code"], e["journal_id"], e["subject"], e["detail"],
			e["raised_by_principal_key"], e["raised_by_position"], e["status"],
			e["resolved_by_principal_key"], e["resolution_note"],
			sqliteTSOf(e["created_at"]), sqliteTSOf(e["resolved_at"]))
	}

	// Auth rows.
	for _, p := range seed.Principals {
		human := 0
		if p.IsHuman {
			human = 1
		}
		exec(`INSERT INTO principals (principal_id, principal_key, display_name,
			position_id, is_human, status, max_auto_approve_func_amount,
			min_confidence_threshold, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			p.PrincipalID, p.PrincipalKey, p.DisplayName, p.PositionID, human, p.Status,
			p.MaxAutoApprove, p.MinConfidence, p.CreatedAt)
	}
	for _, c := range seed.Credentials {
		exec(`INSERT INTO api_credentials (credential_id, principal_id, token_prefix,
			token_hash, issued_at, expires_at, last_used_at, revoked_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			c.CredentialID, c.PrincipalID, c.TokenPrefix, c.TokenHash, c.IssuedAt,
			c.ExpiresAt, c.LastUsedAt, c.RevokedAt)
	}
}

// sqliteTSOf renders the seed's ISO timestamps in the SQLite storage form.
func sqliteTSOf(v any) any {
	s, ok := v.(string)
	if !ok || s == "" {
		return nil
	}
	ts, err := store.SQLiteTS(s)
	if err != nil {
		return s
	}
	return ts
}

// bearerOf is the seeded credential token of a principal key.
func bearerOf(principalKey string) string { return "aas1.test-" + principalKey }

// dialClient connects one go-sdk client to the mounted surface with the
// given bearer credential on every request (the gate's cross-calling
// client). A failed connect IS the wall's refusal for wrong credentials —
// the caller decides whether that is fatal. Stateless servers answer no
// standalone SSE stream, so the session runs POST-only.
func dialClient(t *testing.T, serverURL, bearer string) (*mcp.ClientSession, error) {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "p4-gate-client", Version: "1.0.0"}, nil)
	transport := &mcp.StreamableClientTransport{
		Endpoint: serverURL,
		HTTPClient: &http.Client{Transport: bearerTransport{
			base:   http.DefaultTransport,
			bearer: bearer,
		}},
		DisableStandaloneSSE: true,
	}
	session, err := client.Connect(context.Background(), transport, nil)
	if err != nil {
		return nil, err
	}
	t.Cleanup(func() { _ = session.Close() })
	return session, nil
}

// mustDial is dialClient for the paths that require a live session.
func mustDial(t *testing.T, serverURL, bearer string) *mcp.ClientSession {
	t.Helper()
	session, err := dialClient(t, serverURL, bearer)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	return session
}

// bearerTransport injects the Authorization header the wall resolves.
type bearerTransport struct {
	base   http.RoundTripper
	bearer string
}

func (t bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Header.Set("Authorization", "Bearer "+t.bearer)
	return t.base.RoundTrip(clone)
}

// applyMigrations brings a fresh raw database to the goose head (the same
// set the store adapter's Migrate applies on adoption).
func applyMigrations(ctx context.Context, db *sql.DB) error {
	sqlFS, err := migrations.SQLiteFS()
	if err != nil {
		return err
	}
	p, err := goose.NewProvider(goose.DialectSQLite3, db, sqlFS)
	if err != nil {
		return err
	}
	_, err = p.Up(ctx)
	return err
}
