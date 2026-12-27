package mcpserver

// The prepare tools: create_voucher, propose_entry_from_document,
// attach_evidence, submit_voucher, void_voucher, reverse_voucher. Each
// ports one mcp_roles.py implementation; the absorbed findings land here:
//   - BL-08: attach_evidence refuses out-of-scope vouchers (the
//     ownership/scope check) and submit_voucher counts only ACTIVE evidence
//     (real content-addressed attachments), never truthy tombstones;
//   - BL-07: every draft a scoped position writes stays inside its own
//     scope (the create/attach gates);
//   - BL-36: drafts carry no voucher number (the owner decision — the
//     reference's next_voucher_no defect is not ported), so every response
//     field the reference filled with a draft number renders null.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/ledger"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/positions"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/voucher"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/money"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
)

// periodOf ports period_of: the accounting date's canonical period.
func periodOf(accountingDate string) (string, error) {
	return ledger.ValidatePostingDate(accountingDate, nil)
}

// create_voucher ports _create_voucher (the db_session=None path; the
// proposal-carrying form runs through the propose tool's store command).
func create_voucher(ctx context.Context, d *Dependencies, args map[string]json.RawMessage) (any, error) {
	sess, err := CurrentSession(ctx)
	if err != nil {
		return nil, err
	}
	position := sess.Position
	if !position.CanPrepare {
		return nil, toolerrf(CodeSODRoleViolation, "%s 不能製單。", position.TitleZh)
	}
	entityCode := argString(args, "entity_code", DefaultEntity)
	accountingDate := argString(args, "accounting_date", "")
	memo := argString(args, "memo", "")
	basis := strings.ToUpper(argString(args, "basis", ""))
	uncertain, err := argStringList(args, "uncertain")
	if err != nil {
		return nil, err
	}
	attachments, err := argObjList(args, "attachments")
	if err != nil {
		return nil, err
	}
	rawLines, err := argObjList(args, "lines")
	if err != nil {
		return nil, err
	}

	// Refuse a locked period at creation, not at posting time (the
	// reference's comment): a draft that can never be posted is a trap.
	period, err := periodOf(accountingDate)
	if err != nil {
		return nil, &ToolError{Message: ledgerMessage(err)}
	}
	periods, err := d.Store.Periods(ctx, entityCode)
	if err != nil {
		return nil, err
	}
	if _, err := ledger.AssertWritable(entityCode, period, &accountingDate, periods); err != nil {
		return nil, &ToolError{Message: ledgerMessage(err)}
	}

	if !bases[basis] {
		sorted := sortedBases()
		return nil, toolerrf(CodeBasisRequired,
			"必須聲明這筆分錄的判定基礎（%s）。判定基礎決定這筆分錄能不能由機器自行產生。",
			strings.Join(sorted, ", "))
	}
	// 代理人不可以假裝自己很確定 (the reference's comment): a JUDGEMENT
	// basis must declare what the declarer was unsure about.
	if basis == "JUDGEMENT" && len(uncertain) == 0 {
		return nil, toolerrf(CodeUncertaintyUndeclared,
			"判定基礎為 JUDGEMENT 時，必須在 uncertain 列出你不確定的地方，"+
				"由複核人判斷。不確定不是錯，隱藏不確定才是。")
	}

	parsed, totalDR, _, err := parseAndBalance(rawLines)
	if err != nil {
		return nil, err
	}

	// 製單範圍 (the reference's comment): a position answers for the
	// accounts it owns.
	codes := make([]string, 0, len(parsed))
	for _, l := range parsed {
		codes = append(codes, l.AccountCode)
	}
	outside := positions.OutOfScope(position, codes)
	if len(outside) > 0 {
		shown := scopeShown(position)
		return nil, toolerrf(CodeAccountOutOfScope,
			"%s 只能編制 %s 的分錄，但這張憑證包含 %s。請交對應崗位編制。",
			position.TitleZh, shown, strings.Join(outside, ", "))
	}

	_, accounts, err := d.accountMap(ctx, entityCode)
	if err != nil {
		return nil, err
	}
	var missing []string
	for _, code := range codes {
		if _, ok := accounts[code]; !ok {
			missing = append(missing, code)
		}
	}
	if len(missing) > 0 {
		return nil, toolerrf(CodeCOAMissingAccount, "科目 %s 不存在於科目表。", strings.Join(missing, ", "))
	}
	stored := storedLinesJSON(parsed)

	evidence := []any{}
	for _, item := range attachments {
		content, err := decodeBase64Field(item, "content_base64")
		if err != nil {
			return nil, err
		}
		record, err := d.SaveAttachment(entityCode, jsonStr(item["filename"]), content,
			jsonStr(item["mime"]), sess.PrincipalKey)
		if err != nil {
			return nil, err
		}
		evidence = append(evidence, record)
	}

	// The declarer's own uncertainty is carried into the record so the
	// reviewer sees what the machine was unsure about (the reference's
	// comment).
	reasoning := ""
	if len(uncertain) > 0 {
		reasoning = "UNCERTAIN: " + strings.Join(uncertain, "；")
	}
	currency := "AUD"
	if entity, err := d.Store.Entity(ctx, entityCode); err == nil && entity.Currency != "" {
		currency = entity.Currency
	}

	journalID := d.newID()
	draft := voucher.Snapshot{
		"journal_id":               rawOf(journalID),
		"entity_code":              rawOf(entityCode),
		"period":                   rawOf(period),
		"accounting_date":          rawOf(accountingDate),
		"currency":                 rawOf(currency),
		"status":                   rawOf("DRAFT"),
		"source_module":            rawOf("GL_MANUAL"),
		"basis":                    rawOf(basis),
		"memo":                     rawOf(strings.TrimSpace(memo)),
		"total_debit":              rawOf(totalDR.String()),
		"total_credit":             rawOf(totalDR.String()),
		"lines":                    rawOf(stored),
		"evidence_uris":            rawOf(evidence),
		"created_by_principal_key": rawOf(sess.PrincipalKey),
		"created_by_principal_id":  rawOf(sess.PrincipalID),
		"ai_confidence_score":      rawOf("1.0000"),
		"ai_reasoning_summary":     rawOf(reasoning),
	}
	// BL-36: no voucher_no on a draft — the number is allocated at posting
	// under the store's unique allocation (the divergence from the
	// reference's draft-time number, owner decision SRC-0027).
	nextStep := "attach_evidence（提交複核前必須有原始單據）"
	if len(evidence) > 0 {
		nextStep = "submit_voucher"
	}
	response := NewObj(
		"journal_id", journalID,
		// BL-36 divergence: the reference served the draft-time number here.
		"voucher_no", nil,
		"status", "DRAFT",
		"total_debit", totalDR.String(),
		"attachment_count", len(evidence),
		"next_step", nextStep,
	)
	return d.saveDraftOnce(ctx, sess, "create_voucher", entityCode, args, draft, response)
}

// saveDraftOnce saves a tool's draft, under its idempotency receipt when
// the call sent an idempotency_key (REQ-0035 review P2-19): a replay
// returns the first call's answer and saves nothing.
func (d *Dependencies) saveDraftOnce(ctx context.Context, sess Session, tool, entity string,
	args map[string]json.RawMessage, draft voucher.Snapshot, response any) (any, error) {
	cmd := store.SaveJournalCommand{Entry: draft, At: isoOf(d.now())}
	receipt := toolReceiptFor(sess, tool, entity, args)
	if receipt != nil {
		save, err := receipt.save(response)
		if err != nil {
			return nil, err
		}
		cmd.Receipt = save
	}
	res, err := d.Store.SaveJournal(ctx, cmd)
	if err != nil {
		return nil, err
	}
	if res.Replayed {
		return receipt.replay(res.Outcome)
	}
	return response, nil
}

// sortedBases renders the BASES set the refusal lists (sorted, as the
// reference's join(sorted(BASES))).
func sortedBases() []string {
	sorted := make([]string, 0, len(bases))
	for b := range bases {
		sorted = append(sorted, b)
	}
	sort.Strings(sorted)
	return sorted
}

// parseAndBalance refuses non-numeric and over-precise amounts (P6-CX-01,
// P6-CX-02), then runs vouchers.parse_lines + assert_balanced over the raw
// payload lines; VoucherError refusals pass through as the reference's
// user-facing text (ToolError(str(e))).
func parseAndBalance(rawLines []map[string]json.RawMessage) ([]voucher.StoredLine, money.Money, money.Money, error) {
	in := make([]voucher.RawLine, 0, len(rawLines))
	for _, raw := range rawLines {
		in = append(in, voucher.RawLine{
			AccountCode:  jsonStr(raw["account_code"]),
			AccountName:  jsonStr(raw["account_name"]),
			Debit:        jsonScalar(raw["debit"]),
			Credit:       jsonScalar(raw["credit"]),
			Memo:         jsonStr(raw["memo"]),
			Counterparty: jsonStr(raw["counterparty"]),
		})
	}
	if err := voucher.ValidateLineAmounts(in); err != nil {
		return nil, moneyZero(), moneyZero(), &ToolError{Message: err.Error()}
	}
	parsed, err := voucher.ParseLines(in)
	if err != nil {
		return nil, moneyZero(), moneyZero(), &ToolError{Message: err.Error()}
	}
	totalDR, totalCR, err := voucher.AssertBalanced(parsed)
	if err != nil {
		return nil, moneyZero(), moneyZero(), &ToolError{Message: err.Error()}
	}
	return parsed, totalDR, totalCR, nil
}

// decodeBase64Field decodes one base64 content field (BAD_ATTACHMENT on
// garbage).
func decodeBase64Field(item map[string]json.RawMessage, field string) ([]byte, error) {
	value := jsonStr(item[field])
	content, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return nil, toolerrf(CodeBadAttachment, "'%s' 不是有效的 base64。", jsonStr(item["filename"]))
	}
	return content, nil
}

// propose_entry_from_document ports _propose_entry_from_document: the
// document-first path. The declared sha256 binds the proposal to the exact
// uploaded bytes; the store command makes require_unused + insert-draft +
// link-source one transaction (the BL-05 atomicity), so two concurrent
// conversions of one NEW document produce exactly one voucher and one
// link.
func propose_entry_from_document(ctx context.Context, d *Dependencies, args map[string]json.RawMessage) (any, error) {
	sess, err := CurrentSession(ctx)
	if err != nil {
		return nil, err
	}
	position := sess.Position
	if !position.CanPrepare {
		return nil, toolerrf(CodeSODRoleViolation, "%s 不能製單。", position.TitleZh)
	}
	accountingDate := argString(args, "accounting_date", "")
	memo := argString(args, "memo", "")
	document, err := argObjMap(args, "document")
	if err != nil {
		return nil, err
	}
	documentKind := argString(args, "document_kind", "")
	declaredSHA256 := argString(args, "declared_sha256", "")
	matchedTo := argString(args, "matched_to", "")
	uncertain, err := argStringList(args, "uncertain")
	if err != nil {
		return nil, err
	}
	rawLines, err := argObjList(args, "proposed_lines")
	if err != nil {
		return nil, err
	}
	extractedFields, err := argObjMap(args, "extracted_fields")
	if err != nil {
		return nil, err
	}

	filename := jsonStr(document["filename"])
	if filename == "" {
		filename = "document"
	}
	contentB64 := jsonStr(document["content_base64"])
	if contentB64 == "" {
		return nil, toolerrf(CodeMissingDocument, "缺少 document.content_base64。")
	}
	content, err := base64.StdEncoding.DecodeString(contentB64)
	if err != nil {
		return nil, toolerrf(CodeBadAttachment, "document.content_base64 不是有效的 base64。")
	}
	if len(content) == 0 {
		return nil, toolerrf(CodeEmptyDocument, "文件是空的。")
	}

	actualSHA256 := store.TokenDigest(string(content))
	if declaredSHA256 == "" {
		return nil, toolerrf(CodeDocumentHashRequired,
			"必須聲明 declared_sha256 —— 你讀取的那份文件的 sha256。（上傳內容的實際 sha256 為 %s）",
			actualSHA256)
	}
	if strings.ToLower(declaredSHA256) != actualSHA256 {
		return nil, toolerrf(CodeDocumentHashMismatch,
			"declared_sha256 與上傳內容不符。宣告 %s…，實際 %s…。提案必須綁定到具體那份文件，不能張冠李戴。",
			clip(declaredSHA256, 16), clip(actualSHA256, 16))
	}
	// The reference's `if not extracted_fields` refuses the empty dict too
	// (mcp_roles.py:599): a proposal with nothing read is not a proposal.
	if extractedFields == nil || len(extractedFields) == 0 {
		return nil, toolerrf(CodeExtractionRequired,
			"必須提供 extracted_fields —— 你從這份文件讀到的欄位（例如 vendor / amount / date / tax）。"+
				"複核人要比對的是你讀到了什麼。")
	}

	proposal := NewObj(
		"document_kind", firstNonEmpty(documentKind, "unknown"),
		"document_name", filename,
		"document_sha256", actualSHA256,
		"matched_to", nilIfEmpty(matchedTo),
		"extracted_fields", rawJSONValue(extractedFields),
		"uncertain", stringsListAny(uncertain),
		"proposed_by_position", position.PositionID,
		"proposed_at", isoOf(d.now()),
	)
	proposalJSON, err := json.Marshal(proposal)
	if err != nil {
		return nil, err
	}

	// The evidence record the draft carries (the document itself).
	record, err := d.SaveAttachment(DefaultEntity, filename, content, jsonStr(document["mime"]), sess.PrincipalKey)
	if err != nil {
		return nil, err
	}

	// The shared draft build (the reference calls _create_voucher with a
	// db_session): the same validations run, then one store command commits
	// draft + source link atomically.
	basis := "EXTRACTED"
	if matchedTo != "" {
		basis = "MATCHED"
	}
	prepared, err := d.prepareProposalDraft(ctx, sess, prepareDraftInput{
		accountingDate: accountingDate,
		memo:           memo,
		basis:          basis,
		rawLines:       rawLines,
		uncertain:      uncertain,
		proposalJSON:   string(proposalJSON),
		evidence:       []any{record},
	})
	if err != nil {
		return nil, err
	}

	// One store transaction: require_unused + insert-draft + link-source
	// (BL-05). DOCUMENT_ALREADY_USED refuses the second conversion of the
	// same exact source.
	if _, err := d.Store.ClaimDocumentForProposal(ctx, store.ClaimDocumentForProposalCommand{
		EntityCode:   DefaultEntity,
		SourceSHA256: actualSHA256,
		Draft:        prepared.draft,
		At:           isoOf(d.now()),
	}); err != nil {
		if store.KindOf(err) == store.KindDocumentAlreadyUsed {
			return nil, &ToolError{Message: "DOCUMENT_ALREADY_USED: Exact source already has a journal."}
		}
		return nil, err
	}

	return NewObj(
		"journal_id", prepared.journalID,
		"voucher_no", nil, // BL-36 divergence: numbers exist only on posted vouchers
		"status", prepared.status,
		"total_debit", prepared.totalDebit,
		"attachment_count", 1,
		"next_step", "submit_voucher",
		"proposal", proposal,
		"message", ("提案已建立並綁定文件雜湊。複核人會比對 extracted_fields 與原始單據，" +
			"再決定核准、駁回或升級。"),
	), nil
}

// attach_evidence ports _attach_evidence with the BL-08 scope gate: a
// scoped position may only attach to vouchers whose accounts it owns (the
// audit's scenario — an AP clerk attaching to another preparer's
// bank/equity voucher — refuses here).
func attach_evidence(ctx context.Context, d *Dependencies, args map[string]json.RawMessage) (any, error) {
	sess, err := CurrentSession(ctx)
	if err != nil {
		return nil, err
	}
	journalID := argString(args, "journal_id", "")
	filename := argString(args, "filename", "")
	contentB64 := argString(args, "content_base64", "")
	mime := argString(args, "mime", "")

	snap, err := d.scopedJournal(ctx, journalID)
	if err != nil {
		if store.KindOf(err) == store.KindVoucherNotFound {
			return nil, toolerrf(CodeVoucherNotFound, "'%s'", journalID)
		}
		return nil, err
	}
	status := snapString(snap, "status")
	if status != "DRAFT" && status != "REJECTED" {
		return nil, toolerrf(CodeVoucherImmutable,
			"憑證 %s 狀態為 %s，不可再附加單據。請以沖銷分錄更正後重開。",
			snapString(snap, "voucher_no"), status)
	}
	// BL-08: the attach surface is position-scoped like every projection.
	codes := lineAccountCodes(snap)
	if outside := positions.OutOfScope(sess.Position, codes); len(outside) > 0 {
		return nil, toolerrf(CodeAccountOutOfScope,
			"這張憑證涉及 %s，不在 %s 的範圍，不可附加單據。",
			strings.Join(outside, ", "), sess.Position.TitleZh)
	}
	// BL-08: only the preparer attaches evidence to a draft (REQ-0035
	// review P1-9): a reviewer supplying the maker's evidence, or a second
	// agent of the same position, breaks the separation the submit and
	// void tools already enforce.
	if snapString(snap, "created_by_principal_id") != sess.PrincipalID {
		return nil, toolerrf(CodeNotYourVoucher, "只能為自己編制的憑證附加單據。這張由 %s 編制。",
			snapString(snap, "created_by_principal_key"))
	}
	content, err := base64.StdEncoding.DecodeString(contentB64)
	if err != nil {
		return nil, toolerrf(CodeBadAttachment, "content_base64 不是有效的 base64。")
	}
	if len(content) == 0 {
		return nil, toolerrf(CodeEmptyFile, "檔案是空的。")
	}

	record, err := d.SaveAttachment(snapString(snap, "entity_code"), filename, content, mime, sess.PrincipalKey)
	if err != nil {
		return nil, err
	}
	evidence, _ := snapRaw(snap, "evidence_uris").([]any)
	evidence = append(evidence, record)
	snap["evidence_uris"] = rawOf(evidence)
	if _, err := d.Store.SaveJournal(ctx, store.SaveJournalCommand{Entry: snap, At: isoOf(d.now())}); err != nil {
		return nil, err
	}
	sha, _ := record.Get("sha256")
	stored, _ := record.Get("stored_name")
	return NewObj(
		"stored_name", stored,
		"sha256", sha,
		"attachment_count", len(evidence),
	), nil
}

// submit_voucher ports _submit_voucher with the BL-08 active-evidence fix:
// only a real content-addressed attachment (kind voucher_attachment with a
// sha256) satisfies the evidence requirement — a truthy tombstone (the
// audit's defect) does not.
func submit_voucher(ctx context.Context, d *Dependencies, args map[string]json.RawMessage) (any, error) {
	sess, err := CurrentSession(ctx)
	if err != nil {
		return nil, err
	}
	journalID := argString(args, "journal_id", "")
	snap, err := d.scopedJournal(ctx, journalID)
	if err != nil {
		if store.KindOf(err) == store.KindVoucherNotFound {
			return nil, toolerrf(CodeVoucherNotFound, "'%s'", journalID)
		}
		return nil, err
	}
	status := snapString(snap, "status")
	if status != "DRAFT" && status != "REJECTED" {
		return nil, toolerrf(CodeInvalidState, "憑證狀態為 %s，不可提交。", status)
	}
	if snapString(snap, "created_by_principal_id") != sess.PrincipalID {
		return nil, toolerrf(CodeNotYourVoucher, "只能提交自己編制的憑證。這張由 %s 編制。",
			snapString(snap, "created_by_principal_key"))
	}
	// BL-08: active evidence only.
	evidence, _ := snapRaw(snap, "evidence_uris").([]any)
	active := 0
	for _, raw := range evidence {
		rec, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		// The evidence for a reversal IS the voucher being reversed: its
		// reversal_of record carries the original's entry_hash as the
		// content digest (api_vouchers.py:475). Without counting it here a
		// reversal draft could never be submitted (controls P1-1).
		if (strOf(rec["kind"]) == "voucher_attachment" || strOf(rec["kind"]) == "reversal_of") &&
			strOf(rec["sha256"]) != "" {
			active++
		}
	}
	if active == 0 {
		return nil, toolerrf(CodeEvidenceRequiredViolation, "提交複核前必須附上至少一張原始單據。")
	}

	reviewer := sess.Position
	if preparer, ok := d.positionForPrincipal(ctx, snapString(snap, "created_by_principal_key")); ok {
		reviewer = positions.RequiredReviewer(preparer)
	}
	snap["status"] = rawOf("PENDING_CHECKER")
	snap["submitted_at"] = rawOf(isoOf(d.now()))
	snap["reject_reason"] = rawOf(nil)
	if _, err := d.Store.SaveJournal(ctx, store.SaveJournalCommand{Entry: snap, At: isoOf(d.now())}); err != nil {
		return nil, err
	}
	return NewObj(
		"voucher_no", snapOptString(snap, "voucher_no"),
		"status", "PENDING_CHECKER",
		"awaiting_review_by", reviewer.PositionID,
		"message", "已提交。製單人不可複核自己編制的憑證。",
	), nil
}

// void_voucher ports _void_voucher: voiding rather than deleting, because
// the number must not be reused (the reference's docstring). BL-36: the
// draft carries no number yet; the row stays, marked VOID, with the reason.
func void_voucher(ctx context.Context, d *Dependencies, args map[string]json.RawMessage) (any, error) {
	sess, err := CurrentSession(ctx)
	if err != nil {
		return nil, err
	}
	journalID := argString(args, "journal_id", "")
	reason := argString(args, "reason", "")
	if strings.TrimSpace(reason) == "" {
		return nil, toolerrf(CodeReasonRequired, "作廢必須填寫理由。")
	}
	snap, err := d.scopedJournal(ctx, journalID)
	if err != nil {
		if store.KindOf(err) == store.KindVoucherNotFound {
			return nil, toolerrf(CodeVoucherNotFound, "'%s'", journalID)
		}
		return nil, err
	}
	status := snapString(snap, "status")
	if status != "DRAFT" && status != "REJECTED" {
		return nil, toolerrf(CodeCannotVoid,
			"只有草稿或已駁回的憑證可以作廢（目前 %s）。已過賬的憑證只能沖銷。", status)
	}
	if snapString(snap, "created_by_principal_id") != sess.PrincipalID {
		return nil, toolerrf(CodeNotYourVoucher, "只能作廢自己編制的憑證（這張由 %s 編制）。",
			snapString(snap, "created_by_principal_key"))
	}
	snap["status"] = rawOf("VOID")
	snap["reject_reason"] = rawOf("作廢：" + strings.TrimSpace(reason))
	if _, err := d.Store.SaveJournal(ctx, store.SaveJournalCommand{Entry: snap, At: isoOf(d.now())}); err != nil {
		return nil, err
	}
	return NewObj(
		"voucher_no", snapOptString(snap, "voucher_no"),
		"status", "VOID",
		"message", "已作廢。憑證號保留、不得重用，號碼不會出現空隙。",
	), nil
}

// reverse_voucher ports _reverse_voucher: a mirror-image DRAFT that
// reverses a posted voucher; nothing is ever deleted. The posted reversal
// (with the original's flip and the chain seal) is the store's PostVoucher
// transaction, reached through the human review path — never here.
func reverse_voucher(ctx context.Context, d *Dependencies, args map[string]json.RawMessage) (any, error) {
	sess, err := CurrentSession(ctx)
	if err != nil {
		return nil, err
	}
	journalID := argString(args, "journal_id", "")
	reason := argString(args, "reason", "")
	if strings.TrimSpace(reason) == "" {
		return nil, toolerrf(CodeReasonRequired, "沖銷必須填寫理由。")
	}
	snap, err := d.scopedJournal(ctx, journalID)
	if err != nil {
		if store.KindOf(err) == store.KindVoucherNotFound {
			return nil, toolerrf(CodeVoucherNotFound, "'%s'", journalID)
		}
		return nil, err
	}
	if snapString(snap, "status") != "POSTED" {
		return nil, toolerrf(CodeCannotReverse, "只有已過賬憑證可沖銷（目前 %s）。", snapString(snap, "status"))
	}
	if snapString(snap, "reversal_of_journal_id") != "" || snapString(snap, "source_module") == "REVERSAL" {
		return nil, toolerrf(CodeReversalInvalid, "reversing a posted reversal is not supported.")
	}

	original, err := postingParse(snap)
	if err != nil {
		return nil, err
	}
	rows, err := d.Store.LedgerLines(ctx, store.LedgerLinesQuery{EntityCode: original.EntityCode})
	if err != nil {
		return nil, err
	}
	var originalRows []voucher.LedgerLine
	for _, r := range rows {
		if r.JournalID == original.JournalID {
			originalRows = append(originalRows, r)
		}
	}
	lines, err := voucher.BuildReversalLines(original, originalRows, reason)
	if err != nil {
		return nil, &ToolError{Message: err.Error()}
	}
	originalCodes := make([]string, 0, len(lines))
	for _, l := range lines {
		originalCodes = append(originalCodes, l.AccountCode)
	}
	if outside := positions.OutOfScope(sess.Position, originalCodes); len(outside) > 0 {
		return nil, toolerrf(CodeAccountOutOfScope,
			"這張憑證涉及 %s，不在 %s 的範圍，請交對應崗位或會計主任沖銷。",
			strings.Join(outside, ", "), sess.Position.TitleZh)
	}

	entityCode := snapString(snap, "entity_code")
	// The reference dates the reversal with LOCAL date.today()
	// (mcp_roles.py:759), not UTC — a near-midnight reversal must land in
	// the operator's calendar day.
	accountingDate := d.now().Local().Format("2006-01-02")
	period, err := periodOf(accountingDate)
	if err != nil {
		return nil, &ToolError{Message: ledgerMessage(err)}
	}
	periods, err := d.Store.Periods(ctx, entityCode)
	if err != nil {
		return nil, err
	}
	if _, err := ledger.AssertWritable(entityCode, period, &accountingDate, periods); err != nil {
		return nil, &ToolError{Message: ledgerMessage(err)}
	}

	// 沖銷的證據就是被沖銷的那張憑證本身 (the reference's comment).
	reversalEvidence := NewObj(
		"kind", "reversal_of",
		"name", fmt.Sprintf("%s.voucher", snapString(snap, "voucher_no")),
		"stored_name", original.JournalID,
		"mime", "application/vnd.agentic-accounting.voucher",
		"size", 0,
		"sha256", snapString(snap, "entry_hash"),
		"uploaded_by", sess.PrincipalKey,
		"uploaded_at", isoSecondsOf(d.now()),
	)
	draftID := d.newID()
	draft := voucher.Snapshot{
		"journal_id":               rawOf(draftID),
		"entity_code":              rawOf(entityCode),
		"period":                   rawOf(period),
		"accounting_date":          rawOf(accountingDate),
		"currency":                 rawOf(snapString(snap, "currency")),
		"status":                   rawOf("DRAFT"),
		"source_module":            rawOf("REVERSAL"),
		"entry_layer":              rawOf(snapString(snap, "entry_layer")),
		"basis":                    rawOf("MANUAL"),
		"memo":                     rawOf(fmt.Sprintf("沖銷憑證 %s：%s", snapString(snap, "voucher_no"), reason)),
		"total_debit":              rawOf(snapString(snap, "total_credit")),
		"total_credit":             rawOf(snapString(snap, "total_debit")),
		"lines":                    rawOf(reversalLinesAny(lines)),
		"evidence_uris":            rawOf([]any{reversalEvidence}),
		"created_by_principal_key": rawOf(sess.PrincipalKey),
		"created_by_principal_id":  rawOf(sess.PrincipalID),
		"reversal_of_journal_id":   rawOf(original.JournalID),
		"ai_confidence_score":      rawOf("1.0000"),
		"ai_reasoning_summary":     rawOf(""),
	}
	response := NewObj(
		// The new draft's ID, so the agent can attach, submit or follow it
		// (REQ-0035 review P3-8).
		"journal_id", draftID,
		// BL-36 divergence: the draft carries no number until posting.
		"voucher_no", nil,
		"reverses", snapOptString(snap, "voucher_no"),
		"status", "DRAFT",
		"message", "已建立沖銷憑證（原憑證不會被刪除或修改）。提交後仍需複核。",
	)
	return d.saveDraftOnce(ctx, sess, "reverse_voucher", entityCode, args, draft, response)
}

// ---------------------------------------------------------------------------
// shared draft plumbing
// ---------------------------------------------------------------------------

// prepareDraftInput is the propose path's draft build (the reference
// passes a db_session into _create_voucher; here the validations run the
// same way and the commit happens in the store command).
type prepareDraftInput struct {
	accountingDate string
	memo           string
	basis          string
	rawLines       []map[string]json.RawMessage
	uncertain      []string
	proposalJSON   string
	evidence       []any
}

type preparedDraft struct {
	journalID  string
	status     string
	totalDebit string
	draft      voucher.Snapshot
}

func (d *Dependencies) prepareProposalDraft(ctx context.Context, sess Session, in prepareDraftInput) (preparedDraft, error) {
	position := sess.Position
	period, err := periodOf(in.accountingDate)
	if err != nil {
		return preparedDraft{}, &ToolError{Message: ledgerMessage(err)}
	}
	periods, err := d.Store.Periods(ctx, DefaultEntity)
	if err != nil {
		return preparedDraft{}, err
	}
	if _, err := ledger.AssertWritable(DefaultEntity, period, &in.accountingDate, periods); err != nil {
		return preparedDraft{}, &ToolError{Message: ledgerMessage(err)}
	}
	if !bases[in.basis] {
		return preparedDraft{}, toolerrf(CodeBasisRequired,
			"必須聲明這筆分錄的判定基礎（%s）。判定基礎決定這筆分錄能不能由機器自行產生。",
			strings.Join(sortedBases(), ", "))
	}
	if in.basis == "JUDGEMENT" && len(in.uncertain) == 0 {
		return preparedDraft{}, toolerrf(CodeUncertaintyUndeclared,
			"判定基礎為 JUDGEMENT 時，必須在 uncertain 列出你不確定的地方，"+
				"由複核人判斷。不確定不是錯，隱藏不確定才是。")
	}
	parsed, totalDR, _, err := parseAndBalance(in.rawLines)
	if err != nil {
		return preparedDraft{}, err
	}
	codes := make([]string, 0, len(parsed))
	for _, l := range parsed {
		codes = append(codes, l.AccountCode)
	}
	if outside := positions.OutOfScope(position, codes); len(outside) > 0 {
		return preparedDraft{}, toolerrf(CodeAccountOutOfScope,
			"%s 只能編制 %s 的分錄，但這張憑證包含 %s。請交對應崗位編制。",
			position.TitleZh, scopeShown(position), strings.Join(outside, ", "))
	}
	_, accounts, err := d.accountMap(ctx, DefaultEntity)
	if err != nil {
		return preparedDraft{}, err
	}
	var missing []string
	for _, code := range codes {
		if _, ok := accounts[code]; !ok {
			missing = append(missing, code)
		}
	}
	if len(missing) > 0 {
		return preparedDraft{}, toolerrf(CodeCOAMissingAccount, "科目 %s 不存在於科目表。", strings.Join(missing, ", "))
	}
	for i := range parsed {
		if a, ok := accounts[parsed[i].AccountCode]; ok {
			if name, ok := a.Get("account_name"); ok {
				parsed[i].AccountName = name.(string)
			}
		}
	}
	// The evidence is already attached by the caller (the document itself),
	// mirroring _create_voucher's attachments parameter.
	evidence := in.evidence
	if evidence == nil {
		evidence = []any{}
	}
	reasoning := ""
	if len(in.uncertain) > 0 {
		reasoning = "UNCERTAIN: " + strings.Join(in.uncertain, "；")
	}
	currency := "AUD"
	if entity, err := d.Store.Entity(ctx, DefaultEntity); err == nil && entity.Currency != "" {
		currency = entity.Currency
	}
	journalID := d.newID()
	draft := voucher.Snapshot{
		"journal_id":               rawOf(journalID),
		"entity_code":              rawOf(DefaultEntity),
		"period":                   rawOf(period),
		"accounting_date":          rawOf(in.accountingDate),
		"currency":                 rawOf(currency),
		"status":                   rawOf("DRAFT"),
		"source_module":            rawOf("GL_MANUAL"),
		"basis":                    rawOf(in.basis),
		"memo":                     rawOf(strings.TrimSpace(in.memo)),
		"total_debit":              rawOf(totalDR.String()),
		"total_credit":             rawOf(totalDR.String()),
		"lines":                    rawOf(storedLinesJSON(parsed)),
		"evidence_uris":            rawOf(evidence),
		"created_by_principal_key": rawOf(sess.PrincipalKey),
		"created_by_principal_id":  rawOf(sess.PrincipalID),
		"proposal_json":            rawOf(in.proposalJSON),
		"ai_confidence_score":      rawOf("1.0000"),
		"ai_reasoning_summary":     rawOf(reasoning),
	}
	return preparedDraft{
		journalID:  journalID,
		status:     "DRAFT",
		totalDebit: totalDR.String(),
		draft:      draft,
	}, nil
}

// scopeShown renders the position's scope for refusal text
// ("', '.join(sorted(scope)) or '（無）'").
func scopeShown(p positions.Position) string {
	scope := append([]string{}, p.AccountScope...)
	sort.Strings(scope)
	shown := strings.Join(scope, ", ")
	if shown == "" {
		shown = "（無）"
	}
	return shown
}

// lineAccountCodes reads the voucher's line account codes.
func lineAccountCodes(snap voucher.Snapshot) []string {
	lines, _ := snapRaw(snap, "lines").([]any)
	codes := make([]string, 0, len(lines))
	for _, raw := range lines {
		if line, ok := raw.(map[string]any); ok {
			codes = append(codes, strOf(line["account_code"]))
		}
	}
	return codes
}

func storedLinesJSON(lines []voucher.StoredLine) []map[string]any {
	out := make([]map[string]any, 0, len(lines))
	for _, l := range lines {
		row := map[string]any{
			"line_number":  l.LineNumber,
			"account_code": l.AccountCode,
			"account_name": l.AccountName,
			"debit":        l.Debit.String(),
			"credit":       l.Credit.String(),
			"memo":         l.Memo,
		}
		if l.Counterparty != "" {
			row["counterparty"] = l.Counterparty
		}
		out = append(out, row)
	}
	return out
}

func reversalLinesAny(lines []voucher.ReversalLine) []any {
	out := make([]any, 0, len(lines))
	for _, l := range lines {
		b, err := json.Marshal(l)
		if err != nil {
			continue
		}
		var v any
		if err := json.Unmarshal(b, &v); err == nil {
			out = append(out, v)
		}
	}
	return out
}

// postingParse adapts a snapshot to the voucher value the reversal rules
// read (the reference passes the journal dict into build_reversal_lines
// via post_voucher's loader; the value fields here are exactly what that
// loader extracts).
func postingParse(snap voucher.Snapshot) (voucher.Voucher, error) {
	v := voucher.NewDraft(snapString(snap, "journal_id"), snapString(snap, "entity_code"))
	v.Status = voucher.Status(snapString(snap, "status"))
	v.AccountingDate = snapString(snap, "accounting_date")
	v.Currency = snapString(snap, "currency")
	v.Period = snapString(snap, "period")
	v.Memo = snapString(snap, "memo")
	v.SourceModule = snapString(snap, "source_module")
	v.EntryLayer = snapString(snap, "entry_layer")
	if no := snapString(snap, "voucher_no"); no != "" {
		v.VoucherNo = &no
	}
	if link := snapString(snap, "reversal_of_journal_id"); link != "" {
		v.ReversalOfJournalID = &link
	}
	td, err := money.Parse(orZero(snapString(snap, "total_debit")))
	if err != nil {
		return v, fmt.Errorf("mcpserver: total_debit: %w", err)
	}
	tc, err := money.Parse(orZero(snapString(snap, "total_credit")))
	if err != nil {
		return v, fmt.Errorf("mcpserver: total_credit: %w", err)
	}
	v.TotalDebit, v.TotalCredit = td, tc
	lines, _ := snapRaw(snap, "lines").([]any)
	for _, raw := range lines {
		line, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		dr, err := q4Of(line["debit"])
		if err != nil {
			return v, err
		}
		cr, err := q4Of(line["credit"])
		if err != nil {
			return v, err
		}
		v.Lines = append(v.Lines, voucher.StoredLine{
			LineNumber:   int64Of(line["line_number"]),
			AccountCode:  strOf(line["account_code"]),
			AccountName:  strOf(line["account_name"]),
			Debit:        dr,
			Credit:       cr,
			FuncDebit:    dr,
			FuncCredit:   cr,
			Memo:         strOf(line["memo"]),
			Counterparty: strOf(line["counterparty"]),
		})
	}
	return v, nil
}

func int64Of(v any) int64 {
	if n, ok := v.(json.Number); ok {
		i, err := n.Int64()
		if err == nil {
			return i
		}
	}
	return 0
}

func clip(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n])
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func stringsListAny(in []string) []any {
	out := make([]any, 0, len(in))
	for _, s := range in {
		out = append(out, s)
	}
	return out
}

// rawJSONValue decodes a raw argument object for embedding into a result
// (numbers stay json.Number — never float64).
func rawJSONValue(m map[string]json.RawMessage) any {
	dec := json.NewDecoder(strings.NewReader(string(rawOf(m))))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return map[string]any{}
	}
	return v
}

func orZero(s string) string {
	if s == "" {
		return "0"
	}
	return s
}

// isoOf renders the clock the way Python's datetime.now(UTC).isoformat()
// does on the wire ("+00:00" suffix, never "Z").
func isoOf(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05+00:00") }

func isoSecondsOf(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05+00:00")
}
