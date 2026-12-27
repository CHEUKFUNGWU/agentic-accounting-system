package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/positions"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/voucher"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/money"
)

func snapPutRaw(m map[string]json.RawMessage, key string, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		panic("api: snapshot marshal: " + err.Error())
	}
	m[key] = b
}

func cloneSnap(m map[string]json.RawMessage) map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(m))
	for k, v := range m {
		out[k] = append(json.RawMessage(nil), v...)
	}
	return out
}

func snapshotToMap(m map[string]json.RawMessage) map[string]any {
	out := map[string]any{}
	raw, err := json.Marshal(m)
	if err != nil {
		return out
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	_ = dec.Decode(&out)
	return out
}

func (s *Server) cacheJournal(m map[string]json.RawMessage) {
	id := snapStr(m, "journal_id")
	if id == "" {
		return
	}
	s.journalMu.Lock()
	defer s.journalMu.Unlock()
	if _, exists := s.journalCache[id]; !exists {
		s.journalOrder = append(s.journalOrder, id)
	}
	s.journalCache[id] = snapshotToMap(m)
}

func arrayLenRaw(v json.RawMessage) int {
	var list []any
	if len(v) == 0 || json.Unmarshal(v, &list) != nil {
		return 0
	}
	return len(list)
}

func decodeRawArray(v json.RawMessage) []any {
	var list []any
	if len(v) == 0 {
		return []any{}
	}
	dec := json.NewDecoder(strings.NewReader(string(v)))
	dec.UseNumber()
	if err := dec.Decode(&list); err != nil || list == nil {
		return []any{}
	}
	return list
}

func rawLineMaps(v json.RawMessage) ([]map[string]json.RawMessage, error) {
	var items []map[string]json.RawMessage
	if len(v) == 0 || string(v) == "null" {
		return []map[string]json.RawMessage{}, nil
	}
	if err := json.Unmarshal(v, &items); err != nil {
		return nil, err
	}
	if items == nil {
		items = []map[string]json.RawMessage{}
	}
	return items, nil
}

func rawStringField(m map[string]json.RawMessage, key, def string) string {
	raw, ok := m[key]
	if !ok || len(raw) == 0 || string(raw) == "null" {
		return def
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return def
}

func rawNumberString(m map[string]json.RawMessage, key string) string {
	raw, ok := m[key]
	if !ok || len(raw) == 0 || string(raw) == "null" {
		return "0"
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if s == "" {
			return "0"
		}
		return s
	}
	return strings.TrimSpace(string(raw))
}

func storedLinesFromSnapshot(snap map[string]json.RawMessage) ([]voucher.StoredLine, error) {
	items, err := rawLineMaps(snap["lines"])
	if err != nil {
		return nil, err
	}
	out := make([]voucher.StoredLine, 0, len(items))
	for _, m := range items {
		line := voucher.StoredLine{
			AccountCode:    rawStringField(m, "account_code", ""),
			AccountName:    rawStringField(m, "account_name", ""),
			Memo:           rawStringField(m, "memo", ""),
			Counterparty:   rawStringField(m, "counterparty", ""),
			TaxCode:        rawStringField(m, "tax_code", ""),
			BusinessUsePct: rawStringField(m, "business_use_pct", "1.0000"),
		}
		if raw, ok := m["line_number"]; ok {
			var n json.Number
			if json.Unmarshal(raw, &n) == nil {
				line.LineNumber, _ = n.Int64()
			}
		}
		if line.Debit, err = money.Parse(rawNumberString(m, "debit")); err != nil {
			return nil, err
		}
		if line.Credit, err = money.Parse(rawNumberString(m, "credit")); err != nil {
			return nil, err
		}
		if raw, ok := m["func_debit"]; ok {
			if line.FuncDebit, err = money.Parse(rawNumberString(map[string]json.RawMessage{"x": raw}, "x")); err != nil {
				return nil, err
			}
		}
		if raw, ok := m["func_credit"]; ok {
			if line.FuncCredit, err = money.Parse(rawNumberString(map[string]json.RawMessage{"x": raw}, "x")); err != nil {
				return nil, err
			}
		}
		out = append(out, line)
	}
	return out, nil
}

func storedLinesToAny(lines []voucher.StoredLine) []any {
	out := make([]any, 0, len(lines))
	for _, l := range lines {
		out = append(out, map[string]any{
			"line_number": l.LineNumber, "account_code": l.AccountCode,
			"account_name": l.AccountName, "debit": l.Debit.String(),
			"credit": l.Credit.String(), "memo": l.Memo,
			"counterparty": l.Counterparty, "tax_code": l.TaxCode,
			"business_use_pct": l.BusinessUsePct,
		})
	}
	return out
}

func reversalLinesToAny(lines []voucher.ReversalLine) []any {
	out := make([]any, 0, len(lines))
	for _, l := range lines {
		m := map[string]any{
			"line_number": l.LineNumber, "account_code": l.AccountCode,
			"account_name": l.AccountName, "debit": l.Debit, "credit": l.Credit,
			"func_debit": l.FuncDebit, "func_credit": l.FuncCredit,
			"tx_currency": l.TxCurrency, "exchange_rate": l.ExchangeRate,
			"counterparty_id": l.CounterpartyID, "counterparty": l.Counterparty,
			"tax_code_id": l.TaxCodeID, "func_tax_amount": l.FuncTaxAmount,
			"business_use_pct": l.BusinessUsePct, "statement_ref": l.StatementRef,
			"memo": l.Memo,
		}
		if l.TaxCode != nil {
			m["tax_code"] = *l.TaxCode
		}
		out = append(out, m)
	}
	return out
}

func voucherFromSnapshot(snap map[string]json.RawMessage) (voucher.Voucher, error) {
	v := voucher.Voucher{
		JournalID:      snapStr(snap, "journal_id"),
		EntityCode:     snapStr(snap, "entity_code"),
		SourceModule:   snapStr(snap, "source_module"),
		Status:         voucher.Status(snapStr(snap, "status")),
		AccountingDate: snapStr(snap, "accounting_date"),
		Currency:       snapStr(snap, "currency"),
		Period:         snapStr(snap, "period"),
		Memo:           snapStr(snap, "memo"),
		EntryLayer:     snapStr(snap, "entry_layer"),
	}
	if raw, ok := snap["revision"]; ok {
		var n json.Number
		if json.Unmarshal(raw, &n) == nil {
			v.Revision, _ = n.Int64()
		}
	}
	if raw, ok := snap["total_debit"]; ok {
		_ = json.Unmarshal(raw, &v.TotalDebit)
	}
	if raw, ok := snap["total_credit"]; ok {
		_ = json.Unmarshal(raw, &v.TotalCredit)
	}
	if s := snapStr(snap, "reversal_of_journal_id"); s != "" {
		v.ReversalOfJournalID = &s
	}
	if raw, ok := snap["voucher_no"]; ok && len(raw) > 0 && string(raw) != "null" {
		var no string
		if json.Unmarshal(raw, &no) == nil && no != "" {
			v.VoucherNo = &no
		}
	}
	lines, err := storedLinesFromSnapshot(snap)
	if err != nil {
		return voucher.Voucher{}, err
	}
	v.Lines = lines
	return v, nil
}

func (s *Server) makerIdentity(ctx context.Context, p *Principal) (positions.AgentIdentity, *apiError) {
	role := roleForPosition(p.Position.PositionID)
	id := positions.AgentIdentity{
		PrincipalID: p.Row.PrincipalID, AgentName: p.Row.DisplayName,
		Role: positions.AgentRole(role),
	}
	var err error
	if id.MaxAutoApproveFuncAmount, err = money.Parse(p.Row.MaxAutoApproveFuncAmount); err != nil {
		return positions.AgentIdentity{}, errDetail(500, err.Error())
	}
	if id.MinConfidenceThreshold, err = money.Parse(p.Row.MinConfidenceThreshold); err != nil {
		return positions.AgentIdentity{}, errDetail(500, err.Error())
	}
	return id, nil
}

// controlAccounts lists the entity's control accounts. A read failure is
// an error, never an empty set: an empty set would skip the control-account
// separation (REQ-0035 review P2-24).
func (s *Server) controlAccounts(ctx context.Context, entity string) (map[string]bool, error) {
	rows, err := s.deps.Store.TrialBalance(ctx, entity)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, r := range rows {
		if voucher.IsControlFSCategory(r.FSCategory) {
			out[r.AccountCode] = true
		}
	}
	return out, nil
}

func (s *Server) accountNames(ctx context.Context, entity string) (map[string]string, *apiError) {
	rows, err := s.deps.Store.TrialBalance(ctx, entity)
	if err != nil {
		return nil, errDetail(500, err.Error())
	}
	out := map[string]string{}
	for _, r := range rows {
		out[r.AccountCode] = r.AccountName
	}
	return out, nil
}

func (s *Server) assertAccountsExist(ctx context.Context, entity string, lines []voucher.StoredLine) *apiError {
	names, _ := s.accountNames(ctx, entity)
	var missing []string
	for _, l := range lines {
		if _, ok := names[l.AccountCode]; !ok {
			missing = append(missing, l.AccountCode)
		}
	}
	if len(missing) > 0 {
		return errDetail(400, "COA_MISSING_ACCOUNT: 科目 "+strings.Join(missing, ", ")+" 不存在於科目表。")
	}
	return nil
}

func fillAccountNames(ctx context.Context, s *Server, entity string, lines []voucher.StoredLine) *apiError {
	names, ae := s.accountNames(ctx, entity)
	if ae != nil {
		return ae
	}
	for i := range lines {
		lines[i].AccountName = names[lines[i].AccountCode]
	}
	return nil
}

func (s *Server) saveAttachment(entity, filename string, content []byte, contentType, uploadedBy string) (map[string]any, error) {
	root := s.deps.EvidenceRoot
	if root == "" {
		root = filepath.Join(s.dataDir(), "attachments")
	}
	dir := filepath.Join(root, entity)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	sum := sha256.Sum256(content)
	sha := hex.EncodeToString(sum[:])
	safeRe := regexp.MustCompile(`[^0-9A-Za-z._\p{Han}-]+`)
	base := filepath.Base(filename)
	if base == "" || base == "." || base == string(filepath.Separator) {
		base = "attachment"
	}
	safe := safeRe.ReplaceAllString(base, "_")
	if rs := []rune(safe); len(rs) > 120 {
		safe = string(rs[:120])
	}
	stored := sha[:16] + "-" + safe
	target := filepath.Join(dir, stored)
	if existing, err := os.ReadFile(target); err == nil {
		if string(existing) != string(content) {
			return nil, fmt.Errorf("DOCUMENT_HASH_MISMATCH: Existing evidence bytes differ.")
		}
	} else if err := os.WriteFile(target, content, 0o644); err != nil {
		return nil, err
	}
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	return map[string]any{
		"kind": "voucher_attachment", "name": safe, "stored_name": stored,
		"mime": contentType, "size": len(content), "sha256": sha,
		"uploaded_by": uploadedBy, "uploaded_at": pyISO(s.deps.now()),
	}, nil
}

// storedDisplayName drops the content-hash prefix saveAttachment adds.
func storedDisplayName(stored string) string {
	if i := strings.IndexByte(stored, '-'); i == 16 {
		return stored[i+1:]
	}
	return stored
}

func (s *Server) attachmentPath(entity, storedName string) (string, bool) {
	if strings.ContainsAny(storedName, "/\\") || strings.HasPrefix(storedName, ".") {
		return "", false
	}
	root := s.deps.EvidenceRoot
	if root == "" {
		root = filepath.Join(s.dataDir(), "attachments")
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", false
	}
	p := filepath.Join(root, entity, storedName)
	pAbs, err := filepath.Abs(p)
	if err != nil {
		return "", false
	}
	if !strings.HasPrefix(pAbs, rootAbs+string(filepath.Separator)) {
		return "", false
	}
	fi, err := os.Stat(pAbs)
	if err != nil || fi.IsDir() {
		return "", false
	}
	return pAbs, true
}

// inlineEvidenceTypes are the only evidence types a browser may display in
// place. Everything else, including whatever MIME type the uploader claimed,
// downloads as an opaque attachment (review P0-2).
var inlineEvidenceTypes = map[string]string{
	".pdf": "application/pdf", ".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg",
}

// writeEvidenceFile serves uploaded evidence so it can never run as a page on
// the API origin: an agent's file must not act with a reviewer's session.
// Images are sandboxed; PDF is left to the browser's viewer, which does not
// run document script on the page's origin and refuses a sandboxed response.
func writeEvidenceFile(w http.ResponseWriter, path, displayName string, content []byte) {
	ext := strings.ToLower(filepath.Ext(path))
	contentType, inline := inlineEvidenceTypes[ext]
	disposition := "attachment"
	if inline {
		disposition = "inline"
	} else {
		contentType = "application/octet-stream"
	}
	if displayName == "" {
		displayName = filepath.Base(path)
	}
	h := w.Header()
	h.Set("Content-Type", contentType)
	h.Set("X-Content-Type-Options", "nosniff")
	if cd := mime.FormatMediaType(disposition, map[string]string{"filename": displayName}); cd != "" {
		h.Set("Content-Disposition", cd)
	} else {
		h.Set("Content-Disposition", disposition)
	}
	if ext == ".pdf" {
		h.Set("Content-Security-Policy", "default-src 'none'")
	} else {
		h.Set("Content-Security-Policy", "default-src 'none'; img-src 'self'; style-src 'unsafe-inline'; sandbox")
	}
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	markSkipNoStore(w)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(content)
}

// ---------------------------------------------------------------------------
// Pydantic-shaped body validation for voucher models
// ---------------------------------------------------------------------------

type rawLineReq struct {
	AccountCode, Debit, Credit, Memo, Counterparty, TaxCode, BusinessUsePct string
}

func validateLineItems(v any, prefix []any) ([]rawLineReq, []any) {
	if v == nil {
		return nil, nil
	}
	list, ok := v.([]any)
	if !ok {
		return nil, []any{validationEntry(prefix, "Input should be a valid list", "list_type", v, nil)}
	}
	out := make([]rawLineReq, 0, len(list))
	var errs []any
	allowed := map[string]bool{"account_code": true, "debit": true, "credit": true, "memo": true, "counterparty": true, "tax_code": true, "business_use_pct": true}
	for i, raw := range list {
		item, ok := raw.(map[string]any)
		if !ok {
			errs = append(errs, validationEntry(append(append([]any{}, prefix...), i),
				"Input should be a valid dictionary or object to extract fields from", "model_attributes_type", raw, nil))
			continue
		}
		req := rawLineReq{Debit: "0.0000", Credit: "0.0000", BusinessUsePct: "1.0000"}
		if _, exists := item["account_code"]; !exists {
			errs = append(errs, validationEntry(append(append([]any{}, prefix...), i, "account_code"),
				"Field required", "missing", item, nil))
		}
		stringFields := []struct {
			key string
			dst *string
			def string
		}{
			{"account_code", &req.AccountCode, ""},
			{"debit", &req.Debit, "0.0000"},
			{"credit", &req.Credit, "0.0000"},
			{"memo", &req.Memo, ""},
			{"counterparty", &req.Counterparty, ""},
			{"tax_code", &req.TaxCode, ""},
			{"business_use_pct", &req.BusinessUsePct, "1.0000"},
		}
		for _, f := range stringFields {
			if key, exists := item[f.key]; exists {
				if key == nil {
					// VoucherLineRequest strings are not Optional; null is a type error.
					if f.key != "account_code" {
						errs = append(errs, validationEntry(append(append([]any{}, prefix...), i, f.key),
							"Input should be a valid string", "string_type", nil, nil))
					}
				} else if str, ok := key.(string); ok {
					*f.dst = str
				} else {
					errs = append(errs, validationEntry(append(append([]any{}, prefix...), i, f.key),
						"Input should be a valid string", "string_type", key, nil))
				}
			}
		}
		for key := range item {
			if !allowed[key] {
				// VoucherLineRequest ignores extra inputs (default model config).
			}
		}
		out = append(out, req)
	}
	return out, errs
}

func rawLinesFromReqs(reqs []rawLineReq) []voucher.RawLine {
	out := make([]voucher.RawLine, 0, len(reqs))
	for _, r := range reqs {
		out = append(out, voucher.RawLine{
			AccountCode: r.AccountCode, Debit: r.Debit, Credit: r.Credit,
			Memo: r.Memo, Counterparty: r.Counterparty, TaxCode: r.TaxCode,
			BusinessUsePct: r.BusinessUsePct,
		})
	}
	return out
}

// parseVoucherLines refuses non-numeric, out-of-range and over-precise
// amounts (P6-CX-01, P6-CX-02) before running the reference's parse_lines.
func parseVoucherLines(raw []voucher.RawLine) ([]voucher.StoredLine, error) {
	if err := voucher.ValidateLineAmounts(raw); err != nil {
		return nil, err
	}
	return voucher.ParseLines(raw)
}

func voucherErrorDetail(err error) *apiError {
	if ve, ok := err.(*voucher.VoucherError); ok {
		return errDetail(400, ve.Error())
	}
	return nil
}

func pyVoucherNo(snap map[string]json.RawMessage) string {
	if raw, ok := snap["voucher_no"]; ok && len(raw) > 0 && string(raw) != "null" {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return s
		}
	}
	return "None"
}

func formatISODate(t time.Time) string { return t.UTC().Format("2006-01-02") }
