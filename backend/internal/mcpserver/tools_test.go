package mcpserver

// The write-path and finding regressions the golden fixtures cannot reach
// (their responses carry uuids, clocks, or the BL-36 draft number the
// reference allocated and the Go port deliberately does not). The absorbed
// findings pin their fixes here: BL-05 (atomic document conversion),
// BL-07 (scoped projections), BL-08 (evidence ownership and
// active-evidence). Approvals in these tests run under a HUMAN principal
// through the store's posting command — agents never approve; the MCP
// surfaces carry no review tool at all (O2-g).

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	_ "modernc.org/sqlite"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/positions"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/posting"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/voucher"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store/sqlite"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/migrations"
)

// newToolDeps seeds a fresh store with one entity (AU-OPC-01), a chart and
// trial balance, then returns the dependencies with a fixed clock and
// sequential IDs.
func newToolDeps(t *testing.T) (*Dependencies, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tools.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	ctx := context.Background()
	sqlFS, err := migrations.SQLiteFS()
	if err != nil {
		t.Fatalf("fs: %v", err)
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, db, sqlFS)
	if err != nil {
		t.Fatalf("goose: %v", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	seed := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("seed: %v\nquery: %s", err, query)
		}
	}
	seed(`INSERT INTO entities (entity_code, legal_name, entity_structure, jurisdiction,
		currency, accounting_standard, tax_id, reporting_status, created_at)
		VALUES ('AU-OPC-01', 'Fixture Entity', 'OPC_LIMITED', 'AU', 'AUD', 'AASB_TIER2',
		'51824753556', 'READY', '2026-10-01 00:00:00')`)
	// Posting needs a stored period (REQ-0035 review P2-4).
	seed(`INSERT INTO fiscal_periods (period_id, entity_code, period_code, fiscal_year, period_number,
		start_date, end_date, status, created_at) VALUES ('AU-OPC-01:2026-10', 'AU-OPC-01', '2026-10',
		2026, 10, '2026-10-01', '2026-10-31', 'OPEN', '2026-10-01 00:00:00')`)
	chart := []struct{ code, name, typ, fs, balance string }{
		{"1110", "Cash", "ASSET", "CASH", "DEBIT"},
		{"1210", "Receivables", "ASSET", "AR", "DEBIT"},
		{"1420", "Prepayments", "ASSET", "PREPAY_TAX", "DEBIT"},
		{"2110", "Payables", "LIABILITY", "AP_ACCRUAL", "CREDIT"},
		{"2190", "Owner current", "LIABILITY", "DIRECTOR_LOAN", "CREDIT"},
		{"3100", "Capital", "EQUITY", "EQUITY", "CREDIT"},
		{"4100", "Revenue", "REVENUE", "REVENUE", "CREDIT"},
		{"5100", "Cost of sales", "EXPENSE", "COGS", "DEBIT"},
		{"6100", "Operating expenses", "EXPENSE", "OPEX", "DEBIT"},
		{"7500", "Income tax", "EXPENSE", "TAX_EXPENSE", "DEBIT"},
	}
	for _, a := range chart {
		seed(`INSERT INTO chart_of_accounts (account_id, entity_code, parent_account_id,
			account_code, account_name, account_type, normal_balance, fs_category,
			default_statement_ref, cash_flow_activity, is_control_account, allow_manual_je,
			tax_code_default, is_active, effective_from, effective_to, created_at)
			VALUES (?, 'AU-OPC-01', NULL, ?, ?, ?, ?, ?, 'TB', 'OPERATING_WC', 0, 1,
			NULL, 1, NULL, NULL, '2026-10-01 00:00:00')`,
			"AU-OPC-01:"+a.code, a.code, a.name, a.typ, a.balance, a.fs)
		seed(`INSERT INTO trial_balance_accounts (entity_code, account_code, account_name,
			account_type, fs_category, statement_ref, cash_flow_activity, opening_balance,
			period_op_debit, period_op_credit, adjustment_debit, adjustment_credit)
			VALUES ('AU-OPC-01', ?, ?, ?, ?, 'TB', 'OPERATING_WC', '0.0000',
			'0.0000', '0.0000', '0.0000', '0.0000')`,
			a.code, a.name, a.typ, a.fs)
	}
	db.Close()

	st, err := sqlite.New(path, sqlite.Options{EvidenceDir: filepath.Join(t.TempDir(), "attachments")})
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	idSeq := 0
	d := &Dependencies{
		Store:        st,
		EvidenceRoot: filepath.Join(t.TempDir(), "attachments"),
		Now:          func() time.Time { return time.Date(2026, 10, 20, 9, 0, 0, 0, time.UTC) },
		NewID: func() string {
			idSeq++
			return fmt.Sprintf("fixed-id-%03d", idSeq)
		},
	}
	return d, path
}

// sessionOf builds the session the wall would resolve for a position.
func sessionOf(positionID string) context.Context {
	p := positions.POSITIONS[positionID]
	return WithSession(context.Background(), Session{
		Position:     p,
		PrincipalKey: p.PrincipalKey,
		PrincipalID:  "fixed-" + p.PrincipalKey,
		CredentialID: "cred-test",
	})
}

// call runs one tool under one position's session.
func call(t *testing.T, d *Dependencies, session, tool string, args map[string]any) (any, error) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("args: %v", err)
	}
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("args decode: %v", err)
	}
	return Handlers()[tool](sessionOf(session), d, decoded)
}

// refusalCode extracts a *ToolError's code.
func refusalCode(err error) string {
	te, ok := err.(*ToolError)
	if !ok {
		return ""
	}
	return te.Code
}

// humanApprover is the human principal the posting command runs under
// (agents never approve — engineering workflow §3).
var humanApprover = posting.Approver{PrincipalID: "human-cpa", PrincipalKey: "cpa-griffin"}

// seedDraft inserts one draft through the store with the given line pairs
// ("debit-side account", "credit-side account") and one evidence record
// keyed by sha ("" = none).
func seedDraft(t *testing.T, d *Dependencies, id, status, preparerKey string, lines [][2]string, evidenceSHA string) voucher.Snapshot {
	t.Helper()
	entryLines := make([]map[string]any, 0, len(lines))
	// A line marked "" is a debit and any other mark a credit. When no line
	// is marked, the last line is the credit, so the seeded entry balances
	// against its 80/80 header (the posting invariants refuse anything else,
	// REQ-0035 review P2-3).
	anyCredit := false
	for _, pair := range lines {
		anyCredit = anyCredit || pair[1] != ""
	}
	for i, pair := range lines {
		debit, credit := "0.0000", "0.0000"
		if pair[1] == "" && (anyCredit || i < len(lines)-1) {
			debit = "80.0000"
		} else {
			credit = "80.0000"
		}
		entryLines = append(entryLines, map[string]any{
			"line_number": i + 1, "account_code": pair[0], "account_name": "",
			"debit": debit, "credit": credit, "memo": "seeded",
		})
	}
	snap := voucher.Snapshot{
		"journal_id":               rawOf(id),
		"entity_code":              rawOf("AU-OPC-01"),
		"period":                   rawOf("2026-10"),
		"accounting_date":          rawOf("2026-10-12"),
		"currency":                 rawOf("AUD"),
		"status":                   rawOf(status),
		"source_module":            rawOf("GL_MANUAL"),
		"entry_layer":              rawOf("OPERATIONAL"),
		"basis":                    rawOf("TEMPLATE"),
		"memo":                     rawOf("seeded draft"),
		"total_debit":              rawOf("80.0000"),
		"total_credit":             rawOf("80.0000"),
		"lines":                    rawOf(entryLines),
		"evidence_uris":            rawOf(evidenceRecords(evidenceSHA)),
		"created_by_principal_key": rawOf(preparerKey),
		"created_by_principal_id":  rawOf("fixed-" + preparerKey),
	}
	if _, err := d.Store.SaveJournal(context.Background(), store.SaveJournalCommand{Entry: snap, At: "2026-10-12T08:00:00+00:00"}); err != nil {
		t.Fatalf("seed draft %s: %v", id, err)
	}
	return snap
}

// postDraft seals a draft through the store's posting command under the
// human approver (the frozen chain and the persisted lines this system's
// controls require).
func postDraft(t *testing.T, d *Dependencies, id string) store.PostResult {
	t.Helper()
	ctx := context.Background()
	snap, err := d.Store.Journal(ctx, id)
	if err != nil {
		t.Fatalf("load %s: %v", id, err)
	}
	snap["status"] = rawOf("PENDING_CHECKER")
	if _, err := d.Store.SaveJournal(ctx, store.SaveJournalCommand{Entry: snap, At: "2026-10-12T09:00:00+00:00"}); err != nil {
		t.Fatalf("submit %s: %v", id, err)
	}
	snap, err = d.Store.Journal(ctx, id)
	if err != nil {
		t.Fatalf("reload %s: %v", id, err)
	}
	res, err := d.Store.PostVoucher(ctx, store.PostVoucherCommand{
		JournalID: id, Submitted: snap, Approver: humanApprover,
		PostedAt: "2026-10-12T10:00:00+00:00",
	})
	if err != nil {
		t.Fatalf("post %s: %v", id, err)
	}
	return res
}

func evidenceRecords(sha string) []map[string]any {
	if sha == "" {
		return []map[string]any{}
	}
	return []map[string]any{{
		"kind": "voucher_attachment", "name": "seed.pdf",
		"stored_name": sha[:16] + "-seed.pdf", "mime": "application/pdf",
		"size": 10, "sha256": sha, "uploaded_by": "ap-clerk-01",
		"uploaded_at": "2026-10-12T08:00:00+00:00",
	}}
}

const TestSHA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// TestBL07ScopedProjectionHidesOutOfScopeVouchers is the regression the
// divergence registry names for the mcp module: a scoped clerk's list
// contains only vouchers it could defend, and an out-of-scope get_voucher
// refuses instead of serving another preparer's bank/revenue lines.
func TestBL07ScopedProjectionHidesOutOfScopeVouchers(t *testing.T) {
	d, _ := newToolDeps(t)
	seedDraft(t, d, "jv-in-scope", "DRAFT", "ap-clerk-01", [][2]string{{"2110", ""}, {"6100", ""}}, TestSHA)
	seedDraft(t, d, "jv-out-of-scope", "DRAFT", "cashier-01", [][2]string{{"1110", ""}, {"4100", ""}}, TestSHA)

	result, err := call(t, d, "AP_CLERK", "list_vouchers", nil)
	if err != nil {
		t.Fatalf("list_vouchers: %v", err)
	}
	list := result.(*Obj)
	count, _ := list.Get("count")
	if count.(int) != 1 {
		t.Fatalf("scoped list count = %v, want 1 (only the AP clerk's own voucher)", count)
	}
	vouchers, _ := list.Get("vouchers")
	first := vouchers.([]any)[0].(*Obj)
	if id, _ := first.Get("journal_id"); id != "jv-in-scope" {
		t.Fatalf("scoped list holds %v, want jv-in-scope", id)
	}

	// The out-of-scope voucher refuses instead of leaking its lines.
	_, err = call(t, d, "AP_CLERK", "get_voucher", map[string]any{"journal_id": "jv-out-of-scope"})
	if refusalCode(err) != CodeAccountOutOfScope {
		t.Fatalf("out-of-scope get_voucher = %v, want %s", err, CodeAccountOutOfScope)
	}

	// The read-all position sees both.
	result, err = call(t, d, "GL_ACCOUNTANT", "list_vouchers", nil)
	if err != nil {
		t.Fatalf("read-all list: %v", err)
	}
	if count, _ := result.(*Obj).Get("count"); count.(int) != 2 {
		t.Fatalf("read-all list count = %v, want 2", count)
	}
}

// TestBL08AttachScopeGate: a scoped position attaches only inside its own
// scope (the audit's evidence-ownership scenario), and a finalized voucher
// refuses attachments outright.
func TestBL08AttachScopeGate(t *testing.T) {
	d, _ := newToolDeps(t)
	seedDraft(t, d, "jv-ap", "DRAFT", "ap-clerk-01", [][2]string{{"2110", ""}, {"6100", ""}}, "")
	seedDraft(t, d, "jv-bank", "DRAFT", "cashier-01", [][2]string{{"1110", ""}, {"4100", ""}}, "")

	content := base64.StdEncoding.EncodeToString([]byte("evidence bytes"))
	res, err := call(t, d, "AP_CLERK", "attach_evidence", map[string]any{
		"journal_id": "jv-ap", "filename": "receipt.pdf", "content_base64": content,
	})
	if err != nil {
		t.Fatalf("in-scope attach: %v", err)
	}
	if n, _ := res.(*Obj).Get("attachment_count"); n.(int) != 1 {
		t.Fatalf("attachment_count = %v, want 1", n)
	}

	// The other preparer's bank voucher refuses (BL-08).
	_, err = call(t, d, "AP_CLERK", "attach_evidence", map[string]any{
		"journal_id": "jv-bank", "filename": "receipt.pdf", "content_base64": content,
	})
	if refusalCode(err) != CodeAccountOutOfScope {
		t.Fatalf("out-of-scope attach = %v, want %s", err, CodeAccountOutOfScope)
	}

	// A finalized voucher refuses outright.
	seedDraft(t, d, "jv-posted", "PENDING_CHECKER", "ap-clerk-01", [][2]string{{"2110", ""}, {"6100", ""}}, "")
	postDraft(t, d, "jv-posted")
	_, err = call(t, d, "AP_CLERK", "attach_evidence", map[string]any{
		"journal_id": "jv-posted", "filename": "receipt.pdf", "content_base64": content,
	})
	if refusalCode(err) != CodeVoucherImmutable {
		t.Fatalf("posted attach = %v, want %s", err, CodeVoucherImmutable)
	}
}

// TestBL08ActiveEvidenceAtSubmit: only a real content-addressed attachment
// satisfies the evidence requirement — the audit's truthy tombstone does
// not.
func TestBL08ActiveEvidenceAtSubmit(t *testing.T) {
	d, _ := newToolDeps(t)
	seedDraft(t, d, "jv-tombstone", "DRAFT", "ap-clerk-01", [][2]string{{"2110", ""}, {"6100", ""}}, "")
	// Overwrite the evidence with a truthy tombstone (the audit's defect).
	ctx := context.Background()
	snap, err := d.Store.Journal(ctx, "jv-tombstone")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	snap["evidence_uris"] = rawOf([]map[string]any{{
		"kind": "statement_reference", "name": "schedule", "stored_name": "schedule",
		"mime": "application/vnd.statement", "size": 0, "sha256": "",
		"uploaded_by": "ap-clerk-01", "uploaded_at": "2026-10-12T08:00:00+00:00",
	}})
	if _, err := d.Store.SaveJournal(ctx, store.SaveJournalCommand{Entry: snap, At: "2026-10-12T08:01:00+00:00"}); err != nil {
		t.Fatalf("tombstone save: %v", err)
	}
	if _, err := call(t, d, "AP_CLERK", "submit_voucher", map[string]any{"journal_id": "jv-tombstone"}); refusalCode(err) != CodeEvidenceRequiredViolation {
		t.Fatalf("tombstone submit = %v, want %s (the BL-08 fix)", err, CodeEvidenceRequiredViolation)
	}

	// A draft with a real attachment submits, and routes to the chief
	// accountant.
	seedDraft(t, d, "jv-real", "DRAFT", "ap-clerk-01", [][2]string{{"2110", ""}, {"6100", ""}}, TestSHA)
	res, err := call(t, d, "AP_CLERK", "submit_voucher", map[string]any{"journal_id": "jv-real"})
	if err != nil {
		t.Fatalf("real submit: %v", err)
	}
	obj := res.(*Obj)
	if status, _ := obj.Get("status"); status != "PENDING_CHECKER" {
		t.Errorf("status = %v", status)
	}
	if awaiting, _ := obj.Get("awaiting_review_by"); awaiting != "GL_ACCOUNTANT" {
		t.Errorf("awaiting_review_by = %v, want GL_ACCOUNTANT (positions.RequiredReviewer)", awaiting)
	}
}

// TestOwnershipGuards: only the preparer submits or voids their own draft;
// states and reasons guard the rest.
func TestOwnershipGuards(t *testing.T) {
	d, _ := newToolDeps(t)
	seedDraft(t, d, "jv-mine", "DRAFT", "ap-clerk-01", [][2]string{{"2110", ""}, {"6100", ""}}, TestSHA)
	seedDraft(t, d, "jv-theirs", "DRAFT", "cashier-01", [][2]string{{"1110", ""}, {"4100", ""}}, TestSHA)

	if _, err := call(t, d, "AP_CLERK", "void_voucher", map[string]any{"journal_id": "jv-theirs", "reason": "x"}); refusalCode(err) != CodeNotYourVoucher {
		t.Fatalf("void another's = %v, want %s", err, CodeNotYourVoucher)
	}
	if _, err := call(t, d, "AP_CLERK", "submit_voucher", map[string]any{"journal_id": "jv-theirs"}); refusalCode(err) != CodeNotYourVoucher {
		t.Fatalf("submit another's = %v, want %s", err, CodeNotYourVoucher)
	}
	if _, err := call(t, d, "AP_CLERK", "void_voucher", map[string]any{"journal_id": "jv-mine", "reason": "duplicate"}); err != nil {
		t.Fatalf("void: %v", err)
	}
	if _, err := call(t, d, "AP_CLERK", "void_voucher", map[string]any{"journal_id": "jv-mine", "reason": "again"}); refusalCode(err) != CodeCannotVoid {
		t.Fatalf("re-void = %v, want %s", err, CodeCannotVoid)
	}
	if _, err := call(t, d, "AP_CLERK", "void_voucher", map[string]any{"journal_id": "jv-theirs", "reason": "  "}); refusalCode(err) != CodeReasonRequired {
		t.Fatalf("empty reason = %v, want %s", err, CodeReasonRequired)
	}
	if _, err := call(t, d, "AP_CLERK", "get_voucher", map[string]any{"journal_id": "jv-gone"}); refusalCode(err) != CodeVoucherNotFound {
		t.Fatalf("missing voucher = %v, want %s", err, CodeVoucherNotFound)
	}
}

// TestReverseVoucherRules: only a posted voucher reverses; a reversal
// cannot reverse; the mirror draft links its original; out-of-scope lines
// refuse.
func TestReverseVoucherRules(t *testing.T) {
	d, _ := newToolDeps(t)
	seedDraft(t, d, "jv-posted", "PENDING_CHECKER", "cashier-01", [][2]string{{"1110", ""}, {"4100", ""}}, TestSHA)
	postDraft(t, d, "jv-posted")

	if _, err := call(t, d, "CASHIER", "reverse_voucher", map[string]any{"journal_id": "jv-posted", "reason": ""}); refusalCode(err) != CodeReasonRequired {
		t.Fatalf("empty reason = %v, want %s", err, CodeReasonRequired)
	}
	// A DRAFT cannot reverse.
	seedDraft(t, d, "jv-draft", "DRAFT", "ap-clerk-01", [][2]string{{"2110", ""}, {"6100", ""}}, "")
	if _, err := call(t, d, "AP_CLERK", "reverse_voucher", map[string]any{"journal_id": "jv-draft", "reason": "x"}); refusalCode(err) != CodeCannotReverse {
		t.Fatalf("reverse draft = %v, want %s", err, CodeCannotReverse)
	}
	// Out of the cashier's scope: the 4100 leg refuses.
	if _, err := call(t, d, "CASHIER", "reverse_voucher", map[string]any{"journal_id": "jv-posted", "reason": "dup"}); refusalCode(err) != CodeAccountOutOfScope {
		t.Fatalf("out-of-scope reverse = %v, want %s", err, CodeAccountOutOfScope)
	}
	// The finance manager (scope "*") reverses: a linked mirror draft
	// appears. The GL accountant's own scope (2190/3100) refuses this
	// voucher — "請交對應崗位或會計主任沖銷" applies to them too. The
	// reference's response carries no journal_id (its keys: voucher_no,
	// reverses, status, message), so the mirror is found by its link.
	res, err := call(t, d, "FINANCE_MANAGER", "reverse_voucher", map[string]any{"journal_id": "jv-posted", "reason": "duplicate posting"})
	if err != nil {
		t.Fatalf("reverse: %v", err)
	}
	if reverses, _ := res.(*Obj).Get("reverses"); reverses == "" {
		t.Fatalf("reverse result = %+v", res)
	}
	journals, err := d.Store.Journals(context.Background(), store.JournalsQuery{EntityCode: "AU-OPC-01"})
	if err != nil {
		t.Fatalf("journals: %v", err)
	}
	var mirrorID string
	for _, j := range journals {
		if snapString(j, "reversal_of_journal_id") == "jv-posted" {
			mirrorID = snapString(j, "journal_id")
		}
	}
	if mirrorID == "" {
		t.Fatal("no reversal draft linked to jv-posted")
	}
	// REQ-0035 review P3-8: the answer names the new draft.
	if got, _ := res.(*Obj).Get("journal_id"); got != mirrorID {
		t.Fatalf("reverse result journal_id = %v, want the new draft %s", got, mirrorID)
	}
	snap, err := d.Store.Journal(context.Background(), mirrorID)
	if err != nil {
		t.Fatalf("mirror draft missing: %v", err)
	}
	if got := snapString(snap, "source_module"); got != "REVERSAL" {
		t.Errorf("source_module = %s", got)
	}
	if got := snapString(snap, "reversal_of_journal_id"); got != "jv-posted" {
		t.Errorf("reversal_of_journal_id = %s", got)
	}
	// Reversing the posted reversal refuses (the reference's compatibility
	// limit, carried verbatim).
	snap["status"] = rawOf("PENDING_CHECKER")
	if _, err := d.Store.SaveJournal(context.Background(), store.SaveJournalCommand{Entry: snap, At: "2026-10-20T09:00:00+00:00"}); err != nil {
		t.Fatalf("submit mirror: %v", err)
	}
	loaded, err := d.Store.Journal(context.Background(), mirrorID)
	if err != nil {
		t.Fatalf("reload mirror: %v", err)
	}
	if _, err := d.Store.PostVoucher(context.Background(), store.PostVoucherCommand{
		JournalID: mirrorID, Submitted: loaded, Approver: humanApprover,
		PostedAt: "2026-10-20T09:30:00+00:00",
	}); err != nil {
		t.Fatalf("post mirror: %v", err)
	}
	if _, err := call(t, d, "FINANCE_MANAGER", "reverse_voucher", map[string]any{"journal_id": mirrorID, "reason": "x"}); refusalCode(err) != CodeReversalInvalid {
		t.Fatalf("reversing a reversal = %v, want %s", err, CodeReversalInvalid)
	}
}

// TestProposeEntryFromDocument pins the document-first path: the declared
// hash binds to the bytes; one document converts once (BL-05 atomicity —
// the duplicate propose refuses with the reference's DOCUMENT_ALREADY_USED
// text); the linked document flips to POSTED with the draft's ID.
func TestProposeEntryFromDocument(t *testing.T) {
	d, _ := newToolDeps(t)
	content := []byte("invoice bytes for the proposal")
	sha := store.TokenDigest(string(content))
	args := func() map[string]any {
		return map[string]any{
			"accounting_date": "2026-10-12",
			"memo":            "cloud invoice",
			"document": map[string]any{
				"filename":       "cloud-invoice.pdf",
				"content_base64": base64.StdEncoding.EncodeToString(content),
				"mime":           "application/pdf",
			},
			"document_kind":    "invoice",
			"extracted_fields": map[string]any{"vendor": "Cloud Ltd", "amount": "30.0000"},
			"declared_sha256":  sha,
			"proposed_lines": []any{
				map[string]any{"account_code": "6100", "debit": "30.0000", "credit": "0.0000", "memo": "cloud"},
				map[string]any{"account_code": "2110", "debit": "0.0000", "credit": "30.0000", "memo": "cloud"},
			},
			"uncertain": []any{"稅額是否含運費"},
		}
	}

	// Structural refusals, in the reference's order.
	wrong := args()
	wrong["declared_sha256"] = strings.Repeat("bb", 32)
	if _, err := call(t, d, "AP_CLERK", "propose_entry_from_document", wrong); refusalCode(err) != CodeDocumentHashMismatch {
		t.Fatalf("wrong sha = %v, want %s", err, CodeDocumentHashMismatch)
	}
	missing := args()
	missing["declared_sha256"] = ""
	if _, err := call(t, d, "AP_CLERK", "propose_entry_from_document", missing); refusalCode(err) != CodeDocumentHashRequired {
		t.Fatalf("missing sha = %v, want %s", err, CodeDocumentHashRequired)
	}
	noFields := args()
	noFields["extracted_fields"] = nil
	if _, err := call(t, d, "AP_CLERK", "propose_entry_from_document", noFields); refusalCode(err) != CodeExtractionRequired {
		t.Fatalf("missing extraction = %v, want %s", err, CodeExtractionRequired)
	}
	// base64("") renders the empty string, so the reference's falsy read
	// refuses MISSING_DOCUMENT before its EMPTY_DOCUMENT branch can fire —
	// mirrored exactly.
	empty := args()
	empty["document"].(map[string]any)["content_base64"] = ""
	if _, err := call(t, d, "AP_CLERK", "propose_entry_from_document", empty); refusalCode(err) != CodeMissingDocument {
		t.Fatalf("empty document = %v, want %s", err, CodeMissingDocument)
	}

	// The happy path: the proposal binds the document, the draft lands.
	res, err := call(t, d, "AP_CLERK", "propose_entry_from_document", args())
	if err != nil {
		t.Fatalf("propose: %v", err)
	}
	obj := res.(*Obj)
	journalID, _ := obj.Get("journal_id")
	snap, err := d.Store.Journal(context.Background(), journalID.(string))
	if err != nil {
		t.Fatalf("draft missing: %v", err)
	}
	if snapString(snap, "basis") != "EXTRACTED" {
		t.Errorf("basis = %s, want EXTRACTED (no matched_to)", snapString(snap, "basis"))
	}
	if snapString(snap, "proposal_json") == "" {
		t.Error("proposal_json missing on the draft")
	}

	// The exact source is now used: a second propose of the same document
	// refuses atomically (BL-05).
	if _, err := call(t, d, "AP_CLERK", "propose_entry_from_document", args()); err == nil ||
		!strings.Contains(err.Error(), "DOCUMENT_ALREADY_USED") {
		t.Fatalf("duplicate propose = %v, want DOCUMENT_ALREADY_USED", err)
	}
}

// TestCreateVoucherGuards pins the declaration discipline: basis required,
// JUDGEMENT must declare uncertainty, scope and chart refusals carry the
// reference's texts, and the stored draft is DRAFT with no BL-36 number.
func TestCreateVoucherGuards(t *testing.T) {
	d, dbPath := newToolDeps(t)
	good := func() map[string]any {
		return map[string]any{
			"accounting_date": "2026-10-12",
			"memo":            "office supplies",
			"basis":           "TEMPLATE",
			"lines": []any{
				map[string]any{"account_code": "6100", "debit": "10.0000", "credit": "0.0000"},
				map[string]any{"account_code": "2110", "debit": "0.0000", "credit": "10.0000"},
			},
		}
	}
	if _, err := call(t, d, "AP_CLERK", "create_voucher", good()); err != nil {
		t.Fatalf("happy create: %v", err)
	}
	noBasis := good()
	noBasis["basis"] = "GUESS"
	if _, err := call(t, d, "AP_CLERK", "create_voucher", noBasis); refusalCode(err) != CodeBasisRequired {
		t.Fatalf("bad basis = %v, want %s", err, CodeBasisRequired)
	}
	judgement := good()
	judgement["basis"] = "JUDGEMENT"
	if _, err := call(t, d, "AP_CLERK", "create_voucher", judgement); refusalCode(err) != CodeUncertaintyUndeclared {
		t.Fatalf("undeclared judgement = %v, want %s", err, CodeUncertaintyUndeclared)
	}
	outside := good()
	outside["lines"] = []any{
		map[string]any{"account_code": "1110", "debit": "10.0000", "credit": "0.0000"},
		map[string]any{"account_code": "6100", "debit": "0.0000", "credit": "10.0000"},
	}
	if _, err := call(t, d, "AP_CLERK", "create_voucher", outside); refusalCode(err) != CodeAccountOutOfScope {
		t.Fatalf("out-of-scope create = %v, want %s", err, CodeAccountOutOfScope)
	}
	// The missing-account refusal sits BEHIND the scope gate (the
	// reference's order), so it needs an in-scope code: the finance
	// manager's "*" scope admits 9999 and the chart check refuses.
	missingCoa := good()
	missingCoa["lines"] = []any{
		map[string]any{"account_code": "9999", "debit": "10.0000", "credit": "0.0000"},
		map[string]any{"account_code": "6100", "debit": "0.0000", "credit": "10.0000"},
	}
	if _, err := call(t, d, "FINANCE_MANAGER", "create_voucher", missingCoa); refusalCode(err) != CodeCOAMissingAccount {
		t.Fatalf("missing account = %v, want %s", err, CodeCOAMissingAccount)
	}
	// A locked period refuses at creation (the reference's rule). The row
	// seeds through the same SQLite file the adapter opened (WAL: a second
	// writer waits on the busy_timeout, as any deployment would).
	lockedDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw: %v", err)
	}
	if _, err := lockedDB.Exec(`INSERT INTO fiscal_periods (period_id, entity_code, period_code,
		fiscal_year, period_number, start_date, end_date, status, created_at)
		VALUES ('AU-OPC-01:2026-09', 'AU-OPC-01', '2026-09', 2026, 9, '2026-09-01',
		'2026-09-30', 'LOCKED', '2026-10-01 00:00:00')`); err != nil {
		t.Fatalf("seed locked period: %v", err)
	}
	lockedDB.Close()
	locked := good()
	locked["accounting_date"] = "2026-09-15"
	_, lockErr := call(t, d, "AP_CLERK", "create_voucher", locked)
	if lockErr == nil || !strings.Contains(lockErr.Error(), "PERIOD_LOCKED") {
		t.Fatalf("locked period = %v, want the PERIOD_LOCKED refusal", lockErr)
	}
	// A position that cannot prepare refuses (handler-level SOD check).
	if _, err := call(t, d, "AUDITOR_READONLY", "create_voucher", good()); refusalCode(err) != CodeSODRoleViolation {
		t.Fatalf("auditor create = %v, want %s", err, CodeSODRoleViolation)
	}
	// P6-CX-01 and P6-CX-02: non-numeric and over-precise amounts are
	// refused with a line-numbered message, never rounded or answered as an
	// internal error.
	for _, amount := range []string{"NaN", "ten", "10.00001"} {
		bad := good()
		bad["lines"] = []any{
			map[string]any{"account_code": "6100", "debit": amount, "credit": "0.0000"},
			map[string]any{"account_code": "2110", "debit": "0.0000", "credit": amount},
		}
		_, err := call(t, d, "AP_CLERK", "create_voucher", bad)
		if err == nil || !strings.HasPrefix(err.Error(), "第 1 行借方金額") {
			t.Fatalf("amount %q = %v, want the line 1 amount refusal", amount, err)
		}
	}
}

// TestExceptionsFlow pins the human queue: raise → list (OPEN default,
// RESOLVED filter) → resolve with a note; the note and unknown-ID refusals
// carry the reference's codes.
func TestExceptionsFlow(t *testing.T) {
	d, _ := newToolDeps(t)
	res, err := call(t, d, "AP_CLERK", "raise_exception", map[string]any{
		"subject": "無法判斷的費用", "detail": "vendor unknown", "journal_id": "jv-x",
	})
	if err != nil {
		t.Fatalf("raise: %v", err)
	}
	if status, _ := res.(*Obj).Get("status"); status != "OPEN" {
		t.Fatalf("raise status = %v", status)
	}
	list, err := call(t, d, "FINANCE_MANAGER", "list_exceptions", nil)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if n, _ := list.(*Obj).Get("count"); n.(int) != 1 {
		t.Fatalf("open list = %v", n)
	}
	if _, err := call(t, d, "FINANCE_MANAGER", "resolve_exception", map[string]any{"exception_id": "nope", "note": "n"}); refusalCode(err) != CodeExceptionNotFound {
		t.Fatalf("unknown exception = %v, want %s", err, CodeExceptionNotFound)
	}
	if _, err := call(t, d, "FINANCE_MANAGER", "resolve_exception", map[string]any{"exception_id": "fixed-id-001", "note": ""}); refusalCode(err) != CodeNoteRequired {
		t.Fatalf("empty note = %v, want %s", err, CodeNoteRequired)
	}
	resolved, err := call(t, d, "FINANCE_MANAGER", "resolve_exception", map[string]any{
		"exception_id": "fixed-id-001", "note": "已按 AUD 入帳",
	})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	// REQ-0035 review P2-22: the agent's resolve is a proposal; the
	// exception stays OPEN for a person to close.
	if by, _ := resolved.(*Obj).Get("proposed_by"); by != "finance-manager-01" {
		t.Fatalf("proposed_by = %v", by)
	}
	if st, _ := resolved.(*Obj).Get("status"); st != "OPEN" {
		t.Fatalf("status after an agent's resolve = %v, want OPEN", st)
	}
	open, err := d.Store.ListExceptions(context.Background(), store.ExceptionsQuery{Status: "OPEN"})
	if err != nil {
		t.Fatal(err)
	}
	stillOpen := false
	for _, e := range open {
		if e.ExceptionID == "fixed-id-001" {
			stillOpen = true
		}
	}
	if !stillOpen {
		t.Fatalf("an agent's resolve closed the exception")
	}
	proposals, err := d.Store.ExceptionProposals(context.Background(), DefaultEntity)
	if err != nil || len(proposals) != 1 || proposals[0].Note != "已按 AUD 入帳" || proposals[0].ProposedByPosition != "FINANCE_MANAGER" {
		t.Fatalf("proposals = %+v, %v", proposals, err)
	}
}

// TestGetPendingReviews pins the queue's may_review filter: the chief
// accountant sees the clerk's pending work (never their own), and each row
// carries the preparer's position and the proposal's uncertainty count.
func TestGetPendingReviews(t *testing.T) {
	d, _ := newToolDeps(t)
	seedDraft(t, d, "jv-queue", "PENDING_CHECKER", "cashier-01", [][2]string{{"1110", ""}, {"4100", ""}}, TestSHA)
	// The chief accountant's own pending work must not appear to them.
	seedDraft(t, d, "jv-own", "PENDING_CHECKER", "gl-chief-01", [][2]string{{"2190", ""}, {"3100", ""}}, TestSHA)
	ctx := context.Background()
	snap, err := d.Store.Journal(ctx, "jv-own")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	snap["proposal_json"] = rawOf(`{"uncertain": ["a", "b"]}`)
	if _, err := d.Store.SaveJournal(ctx, store.SaveJournalCommand{Entry: snap, At: "2026-10-12T08:30:00+00:00"}); err != nil {
		t.Fatalf("proposal save: %v", err)
	}

	res, err := call(t, d, "GL_ACCOUNTANT", "get_pending_reviews", nil)
	if err != nil {
		t.Fatalf("queue: %v", err)
	}
	queue, _ := res.(*Obj).Get("queue")
	rows := queue.([]any)
	if len(rows) != 1 {
		t.Fatalf("queue = %d rows, want 1 (the reviewer's own work never appears)", len(rows))
	}
	row := rows[0].(*Obj)
	if id, _ := row.Get("journal_id"); id != "jv-queue" {
		t.Errorf("queue holds %v", id)
	}
	if prepared, _ := row.Get("prepared_by_position"); prepared != "CASHIER" {
		t.Errorf("prepared_by_position = %v", prepared)
	}
}

// TestReversalDraftSubmits: the evidence for a reversal IS the voucher being
// reversed (its reversal_of record carries the original's entry hash) —
// submit_voucher must count it as active evidence, or the correction
// workflow dead-ends (controls P1-1).
func TestReversalDraftSubmits(t *testing.T) {
	d, _ := newToolDeps(t)
	seedDraft(t, d, "jv-rev-src", "PENDING_CHECKER", "cashier-01", [][2]string{{"1110", ""}, {"4100", ""}}, TestSHA)
	postDraft(t, d, "jv-rev-src")

	res, err := call(t, d, "FINANCE_MANAGER", "reverse_voucher", map[string]any{"journal_id": "jv-rev-src", "reason": "duplicate posting"})
	if err != nil {
		t.Fatalf("reverse: %v", err)
	}
	reverses, _ := res.(*Obj).Get("reverses")
	if reverses == "" {
		t.Fatalf("reverse result = %+v", res)
	}
	journals, err := d.Store.Journals(context.Background(), store.JournalsQuery{EntityCode: "AU-OPC-01"})
	if err != nil {
		t.Fatalf("journals: %v", err)
	}
	reversalID := ""
	for _, j := range journals {
		if v, ok := j["reversal_of_journal_id"]; ok && strOfRaw(v) == "jv-rev-src" && strOfRaw(j["status"]) == "DRAFT" {
			reversalID = strOfRaw(j["journal_id"])
		}
	}
	if reversalID == "" {
		t.Fatalf("no reversal draft found in %+v", journals)
	}
	// The reversal draft submits on its reversal_of evidence alone.
	if _, err := call(t, d, "FINANCE_MANAGER", "submit_voucher", map[string]any{"journal_id": reversalID}); err != nil {
		t.Fatalf("submit reversal draft = %v, want the reversal_of record to count as active evidence", err)
	}
}

func strOfRaw(raw json.RawMessage) string {
	var s string
	_ = json.Unmarshal(raw, &s)
	return s
}

// TestProposeRefusesEmptyExtraction: the reference's `if not extracted_fields`
// refuses the empty dict (mcp_roles.py:599) — a proposal with nothing read is
// not a proposal.
func TestProposeRefusesEmptyExtraction(t *testing.T) {
	d, _ := newToolDeps(t)
	seedDraft(t, d, "jv-doc", "DRAFT", "cashier-01", [][2]string{{"6100", ""}, {"1110", ""}}, TestSHA)
	content := []byte("extraction probe")
	sum := sha256.Sum256(content)
	if _, err := call(t, d, "CASHIER", "propose_entry_from_document", map[string]any{
		"accounting_date": "2026-10-15", "memo": "m", "document_kind": "receipt",
		"document":         map[string]any{"filename": "r.pdf", "content_base64": base64.StdEncoding.EncodeToString(content), "mime": "application/pdf"},
		"extracted_fields": map[string]any{}, "declared_sha256": hex.EncodeToString(sum[:]),
		"proposed_lines": []any{map[string]any{"account_code": "6100", "debit": "10.0000"}},
	}); refusalCode(err) != CodeExtractionRequired {
		t.Fatalf("empty extraction = %v, want %s", err, CodeExtractionRequired)
	}
}

// TestReviewP19AttachEvidenceNeedsThePreparer: REQ-0035 review P1-9. A
// principal whose scope covers the draft but who did not prepare it (the
// finance manager, scope "*", who may later review it) cannot add evidence.
func TestReviewP19AttachEvidenceNeedsThePreparer(t *testing.T) {
	d, _ := newToolDeps(t)
	seedDraft(t, d, "jv-ap", "DRAFT", "ap-clerk-01", [][2]string{{"2110", ""}, {"6100", ""}}, "")
	content := base64.StdEncoding.EncodeToString([]byte("evidence bytes"))
	_, err := call(t, d, "FINANCE_MANAGER", "attach_evidence", map[string]any{
		"journal_id": "jv-ap", "filename": "receipt.pdf", "content_base64": content,
	})
	if refusalCode(err) != CodeNotYourVoucher {
		t.Fatalf("another principal's attach = %v, want %s", err, CodeNotYourVoucher)
	}
	snap, err := d.Store.Journal(context.Background(), "jv-ap")
	if err != nil {
		t.Fatal(err)
	}
	if ev, _ := snapRaw(snap, "evidence_uris").([]any); len(ev) != 0 {
		t.Fatalf("evidence after a refused attach = %v, want none", ev)
	}
}

// REQ-0035 review P1-13: a role server works in the desktop entity only. A
// call naming another entity is refused, and another entity's voucher reads
// as not found, whether the bot reads it or writes to it.
func TestReviewP113ToolsStayInTheDefaultEntity(t *testing.T) {
	d, path := newToolDeps(t)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO entities (entity_code, legal_name, entity_structure, jurisdiction,
		currency, accounting_standard, tax_id, reporting_status, created_at)
		VALUES ('HK-OPC-01', 'Other Entity', 'OPC_LIMITED', 'HK', 'HKD', 'HKFRS', '1', 'READY', '2026-10-01 00:00:00')`); err != nil {
		t.Fatal(err)
	}
	snap := seedDraft(t, d, "jv-au", "DRAFT", "ap-clerk-01", [][2]string{{"2110", ""}, {"6100", ""}}, "")
	other := voucher.Snapshot{}
	for k, v := range snap {
		other[k] = v
	}
	other["journal_id"] = rawOf("jv-hk")
	other["entity_code"] = rawOf("HK-OPC-01")
	other["currency"] = rawOf("HKD")
	if _, err := d.Store.SaveJournal(context.Background(), store.SaveJournalCommand{Entry: other, At: "2026-10-12T08:00:00+00:00"}); err != nil {
		t.Fatalf("seed other entity draft: %v", err)
	}

	for _, tc := range []struct{ tool, entity string }{
		{"list_vouchers", "HK-OPC-01"},
		{"list_accounts", "HK-OPC-01"},
		{"get_reporting_pack", "HK-OPC-01"},
		{"list_exceptions", "HK-OPC-01"},
		{"list_vouchers", ""},
		{"raise_exception", "HK-OPC-01"},
	} {
		args := map[string]any{"entity_code": tc.entity, "subject": "s", "detail": "d"}
		if _, err := call(t, d, "FINANCE_MANAGER", tc.tool, args); refusalCode(err) != CodeEntityOutOfScope {
			t.Errorf("%s with entity %q = %v, want %s", tc.tool, tc.entity, err, CodeEntityOutOfScope)
		}
	}
	if _, err := call(t, d, "FINANCE_MANAGER", "get_voucher", map[string]any{"journal_id": "jv-hk"}); refusalCode(err) != CodeVoucherNotFound {
		t.Errorf("get_voucher on another entity = %v, want %s", err, CodeVoucherNotFound)
	}
	if _, err := call(t, d, "AP_CLERK", "submit_voucher", map[string]any{"journal_id": "jv-hk"}); refusalCode(err) != CodeVoucherNotFound {
		t.Errorf("submit_voucher on another entity = %v, want %s", err, CodeVoucherNotFound)
	}
	if _, err := call(t, d, "FINANCE_MANAGER", "get_voucher", map[string]any{"journal_id": "jv-au"}); err != nil {
		t.Errorf("get_voucher in the served entity: %v", err)
	}
	if _, err := call(t, d, "FINANCE_MANAGER", "list_vouchers", map[string]any{"entity_code": "AU-OPC-01"}); err != nil {
		t.Errorf("list_vouchers in the served entity: %v", err)
	}

	hk, err := d.Store.RaiseException(context.Background(), store.RaiseExceptionCommand{Record: store.Exception{
		ExceptionID: "exc-hk", EntityCode: "HK-OPC-01", Subject: "s", Detail: "d",
		RaisedByPrincipalKey: "x", RaisedByPosition: "GL_ACCOUNTANT", Status: "OPEN",
	}, At: "2026-10-12T08:00:00+00:00"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := call(t, d, "FINANCE_MANAGER", "resolve_exception", map[string]any{"exception_id": hk.ExceptionID, "note": "done"}); refusalCode(err) != CodeExceptionNotFound {
		t.Errorf("resolve_exception on another entity = %v, want %s", err, CodeExceptionNotFound)
	}
}

// REQ-0035 review P3-9: an empty voucher is visible only to its creator,
// and the account ledger fills a blank line memo with the voucher's memo
// only for a voucher the caller may open.
func TestReviewP39ReadsFailClosed(t *testing.T) {
	empty := voucher.Snapshot{"lines": rawOf([]any{}), "created_by_principal_key": rawOf("ap-clerk-01")}
	clerk := Session{Position: positions.POSITIONS["AP_CLERK"], PrincipalKey: "ap-clerk-01"}
	other := Session{Position: positions.POSITIONS["CASHIER"], PrincipalKey: "cashier-01"}
	if !voucherVisible(clerk, empty) || voucherVisible(other, empty) {
		t.Fatal("an empty voucher must be visible to its creator only")
	}

	d, _ := newToolDeps(t)
	ctx := context.Background()
	seedDraft(t, d, "jv-memo", "PENDING_CHECKER", "cashier-01", [][2]string{{"6100", ""}, {"1110", ""}}, TestSHA)
	snap, err := d.Store.Journal(ctx, "jv-memo")
	if err != nil {
		t.Fatal(err)
	}
	snap["lines"] = rawOf([]map[string]any{
		{"line_number": 1, "account_code": "6100", "account_name": "", "debit": "80.0000", "credit": "0.0000", "memo": ""},
		{"line_number": 2, "account_code": "1110", "account_name": "", "debit": "0.0000", "credit": "80.0000", "memo": ""},
	})
	snap["memo"] = rawOf("bank fee for the director")
	if _, err := d.Store.SaveJournal(ctx, store.SaveJournalCommand{Entry: snap, At: "2026-10-12T08:30:00+00:00"}); err != nil {
		t.Fatal(err)
	}
	postDraft(t, d, "jv-memo")
	memoSeen := func(position string) bool {
		res, err := call(t, d, position, "get_account_ledger", map[string]any{"account_code": "6100"})
		if err != nil {
			t.Fatalf("%s ledger: %v", position, err)
		}
		text, _ := EncodeResult(res)
		return strings.Contains(text, "bank fee for the director")
	}
	if memoSeen("AP_CLERK") {
		t.Fatal("the payables accountant read the memo of a voucher it cannot open")
	}
	if !memoSeen("GL_ACCOUNTANT") {
		t.Fatal("the chief accountant lost the voucher memo")
	}
}
