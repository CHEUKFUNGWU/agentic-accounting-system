package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/ledger"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/localization"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/positions"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/money"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
)

func (s *Server) handleListDocuments(w http.ResponseWriter, r *http.Request) {
	entity, ok := requiredQuery(w, r, "entity_code")
	if !ok {
		return
	}
	status := r.URL.Query().Get("status")
	rows, err := s.deps.Store.Documents(r.Context(), store.DocumentsQuery{EntityCode: entity, Status: status})
	if err != nil {
		internalServerError(w)
		return
	}
	if rows == nil {
		rows = []store.Document{}
	}
	counts := map[string]int{}
	for _, row := range rows {
		counts[row.Status]++
	}
	writeJSON(w, 200, map[string]any{"documents": rows, "counts": counts})
}

func formValue(r *http.Request, key string) (string, bool) {
	if r.MultipartForm == nil {
		return "", false
	}
	vals, ok := r.MultipartForm.Value[key]
	if !ok || len(vals) == 0 {
		return "", false
	}
	return vals[0], true
}

func (s *Server) handleCreateDocument(w http.ResponseWriter, r *http.Request) {
	limitUpload(w, r)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		if uploadTooLarge(err) {
			writeDetail(w, 413, "FILE_TOO_LARGE: 單一單據上限 15 MB。")
			return
		}
		writeDetail(w, 400, err.Error())
		return
	}
	var details []any
	file, fh, fileErr := r.FormFile("file")
	if fileErr != nil {
		details = append(details, validationEntry([]any{"body", "file"}, "Field required", "missing", nil, nil))
	}
	entityCode, hasEntity := formValue(r, "entity_code")
	if !hasEntity {
		details = append(details, validationEntry([]any{"body", "entity_code"}, "Field required", "missing", nil, nil))
	}
	if len(details) > 0 {
		if file != nil {
			_ = file.Close()
		}
		writeAPIError(w, errValidation(details))
		return
	}
	if apiErr := checkEntity(principalFromContext(r.Context()), entityCode); apiErr != nil {
		writeAPIError(w, apiErr)
		if file != nil {
			_ = file.Close()
		}
		return
	}
	defer file.Close()
	p := principalFromContext(r.Context())
	docType := strings.ToUpper(func() string {
		if v, ok := formValue(r, "doc_type"); ok && v != "" {
			return v
		}
		return "OTHER"
	}())
	switch docType {
	case "INVOICE", "RECEIPT", "BILL", "BANK_SLIP", "CONTRACT", "OTHER":
	default:
		writeDetail(w, 400, "INVALID_DOC_TYPE: '"+docType+"'")
		return
	}
	content, err := io.ReadAll(io.LimitReader(file, maxUploadBytes+1))
	if err != nil {
		internalServerError(w)
		return
	}
	if len(content) == 0 {
		writeDetail(w, 400, "EMPTY_FILE: 檔案是空的。")
		return
	}
	if len(content) > maxUploadBytes {
		writeDetail(w, 413, "FILE_TOO_LARGE: 單一單據上限 15 MB。")
		return
	}
	ent, err := s.deps.Store.Entity(r.Context(), entityCode)
	if err != nil {
		writeDetail(w, 404, "ENTITY_NOT_FOUND: '"+entityCode+"'")
		return
	}
	filename := fh.Filename
	if filename == "" {
		filename = "document"
	}
	contentType := fh.Header.Get("Content-Type")
	stored, err := s.saveAttachment(entityCode, filename, content, contentType, p.Row.PrincipalKey)
	if err != nil {
		writeDetail(w, 400, err.Error())
		return
	}
	docDate, _ := formValue(r, "doc_date")
	if docDate == "" {
		docDate = formatISODate(s.deps.now())
	}
	cpName, _ := formValue(r, "counterparty_name")
	cpLabel := strings.TrimSpace(cpName)
	var cpID *string
	if cpLabel != "" {
		cps, err := s.deps.Store.ListCounterparties(r.Context(), entityCode, "")
		if err != nil {
			internalServerError(w)
			return
		}
		lookup, err := ledger.ResolveCounterparty(cps, cpLabel)
		if err == nil && lookup.Found {
			id := lookup.Counterparty.CounterpartyID
			cpID = &id
		}
	}
	amountStr, _ := formValue(r, "amount")
	if amountStr == "" {
		amountStr = "0"
	}
	amt, err := money.Parse(amountStr)
	if err != nil {
		internalServerError(w)
		return
	}
	amt, err = localization.Q4(amt)
	if err != nil {
		internalServerError(w)
		return
	}
	currency, _ := formValue(r, "currency")
	if currency == "" {
		currency = ent.Currency
	}
	note, _ := formValue(r, "note")
	now := s.deps.now()
	rec := store.Document{
		DocumentID: s.deps.newID(), EntityCode: entityCode, DocType: docType,
		DocDate: docDate, CounterpartyID: cpID, CounterpartyName: cpLabel,
		Amount: amt.String(), Currency: currency, Status: "NEW",
		Filename: fmt.Sprint(stored["name"]), StoredName: fmt.Sprint(stored["stored_name"]),
		Mime: fmt.Sprint(stored["mime"]), Size: int64(len(content)),
		SHA256: fmt.Sprint(stored["sha256"]), UploadedBy: p.Row.PrincipalKey, Note: note,
	}
	res, err := s.deps.Store.ClaimDocument(r.Context(), store.ClaimDocumentCommand{
		Record: rec, Content: content, At: pyISO(now),
	})
	if err != nil {
		storeErrorResponse(w, err)
		return
	}
	doc := res.Document
	if fresh, err := s.deps.Store.Document(r.Context(), doc.DocumentID); err == nil {
		doc = fresh
	}
	writeJSON(w, 200, map[string]any{"document": doc})
}

func validateToVoucherBody(body map[string]any, raw map[string]json.RawMessage) (debit, credit, memo string, ae *apiError) {
	details := []any{}
	for _, f := range []struct {
		key string
		dst *string
	}{{"debit_account_code", &debit}, {"credit_account_code", &credit}, {"memo", &memo}} {
		if v, present := body[f.key]; present && v != nil {
			s, ok := v.(string)
			if !ok {
				details = append(details, validationEntry([]any{"body", f.key}, "Input should be a valid string", "string_type", v, nil))
			} else {
				*f.dst = s
			}
		} else if present && v == nil {
			details = append(details, validationEntry([]any{"body", f.key}, "Input should be a valid string", "string_type", nil, nil))
		}
	}
	for key := range raw {
		if key != "debit_account_code" && key != "credit_account_code" && key != "memo" {
			details = append(details, validationEntry([]any{"body", key}, "Extra inputs are not permitted", "extra_forbidden", body[key], nil))
		}
	}
	if len(details) > 0 {
		return "", "", "", errValidation(details)
	}
	return debit, credit, memo, nil
}

func (s *Server) handleDocumentToVoucher(w http.ResponseWriter, r *http.Request) {
	body, raw, ae := decodeJSONObject(w, r)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	debit, credit, memo, ae := validateToVoucherBody(body, raw)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	docID := chi.URLParam(r, "documentID")
	doc, err := s.deps.Store.Document(r.Context(), docID)
	if err != nil {
		if store.KindOf(err) == store.KindDocumentNotFound {
			writeDetail(w, 404, "DOCUMENT_NOT_FOUND: '"+docID+"'")
			return
		}
		internalServerError(w)
		return
	}
	p := principalFromContext(r.Context())
	if debit == "" || credit == "" {
		writeDetail(w, 400, "ACCOUNTS_REQUIRED: 需要借方與貸方科目。")
		return
	}
	chart, err := s.deps.Store.Chart(r.Context(), doc.EntityCode, true)
	if err != nil {
		internalServerError(w)
		return
	}
	if ledger.AccountByCode(chart, debit) == nil || ledger.AccountByCode(chart, credit) == nil {
		writeDetail(w, 400, "COA_MISSING_ACCOUNT: 科目不存在於科目表。")
		return
	}
	amt, err := money.Parse(func() string {
		if doc.Amount == "" {
			return "0"
		}
		return doc.Amount
	}())
	if err != nil {
		internalServerError(w)
		return
	}
	amt, err = localization.Q4(amt)
	if err != nil {
		internalServerError(w)
		return
	}
	zero, _ := money.Parse("0")
	if amt.Cmp(zero) <= 0 {
		writeDetail(w, 400, "AMOUNT_REQUIRED: 單據金額為零，無法產生分錄。請先補上金額。")
		return
	}
	if len(positions.OutOfScope(p.Position, []string{debit, credit})) > 0 {
		writeDetail(w, 403, "ACCOUNT_OUT_OF_SCOPE")
		return
	}
	res, err := s.deps.Store.ClaimDocumentForVoucher(r.Context(), store.ClaimDocumentForVoucherCommand{
		DocumentID: docID, DebitAccountCode: debit, CreditAccountCode: credit,
		Memo: memo, MakerPrincipalKey: p.Row.PrincipalKey, MakerPrincipalID: p.Row.PrincipalID,
		At: pyISO(s.deps.now()),
	})
	if err != nil {
		var se *store.Error
		if errors.As(err, &se) && se.Kind == store.KindDocumentNotFound {
			writeDetail(w, 404, "DOCUMENT_NOT_FOUND: '"+docID+"'")
			return
		}
		storeErrorResponse(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"journal_id": res.JournalID, "voucher_no": nil, "status": "DRAFT"})
}

func (s *Server) handleVoidDocument(w http.ResponseWriter, r *http.Request) {
	body, _, ae := decodeOptionalJSONObject(w, r)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	reason := ""
	if v, ok := body["reason"]; ok && v != nil {
		reason = fmt.Sprint(v)
	}
	if strings.TrimSpace(reason) == "" {
		writeDetail(w, 400, "REASON_REQUIRED: 作廢必須填寫理由。")
		return
	}
	docID := chi.URLParam(r, "documentID")
	if _, err := s.deps.Store.VoidDocument(r.Context(), store.VoidDocumentCommand{
		DocumentID: docID, Reason: strings.TrimSpace(reason),
	}); err != nil {
		var se *store.Error
		if errors.As(err, &se) && se.Kind == store.KindDocumentNotFound {
			writeDetail(w, 404, "DOCUMENT_NOT_FOUND: '"+docID+"'")
			return
		}
		storeErrorResponse(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"document_id": docID, "status": "VOID"})
}

func (s *Server) handleDownloadDocument(w http.ResponseWriter, r *http.Request) {
	docID := chi.URLParam(r, "documentID")
	doc, err := s.deps.Store.Document(r.Context(), docID)
	if err != nil {
		if store.KindOf(err) == store.KindDocumentNotFound {
			writeDetail(w, 404, "DOCUMENT_NOT_FOUND: '"+docID+"'")
			return
		}
		internalServerError(w)
		return
	}
	path, ok := s.attachmentPath(doc.EntityCode, doc.StoredName)
	if !ok {
		writeDetail(w, 404, "ATTACHMENT_NOT_FOUND")
		return
	}
	content, err := os.ReadFile(path)
	if err != nil {
		writeDetail(w, 404, "ATTACHMENT_NOT_FOUND")
		return
	}
	writeEvidenceFile(w, path, storedDisplayName(doc.StoredName), content)
}
