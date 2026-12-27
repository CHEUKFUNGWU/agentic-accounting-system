package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/ledger"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/localization"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/positions"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/workflow"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/money"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
)

// WorkspaceError is the Monolith API's classified refusal (the reference's
// WorkspaceError(message, status)).
type WorkspaceError struct {
	Message string
	Status  int
}

func (e *WorkspaceError) Error() string { return e.Message }

func wsErr(msg string, status ...int) *WorkspaceError {
	st := 422
	if len(status) > 0 {
		st = status[0]
	}
	return &WorkspaceError{Message: msg, Status: st}
}

// WorkspaceActor is the authenticated REST principal the command executes as.
type WorkspaceActor struct {
	PrincipalKey string
	Position     positions.Position
	IsHuman      bool
	CredentialID string
}

// MonolithService ports core/monolith.py: the server-owned aggregate and its
// revision-checked command transaction.
type MonolithService struct {
	Store store.Store
	Now   func() time.Time
	NewID func() string
}

func (s *MonolithService) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now().UTC()
}
func (s *MonolithService) newUUID() string {
	if s.NewID != nil {
		return s.NewID()
	}
	return NewUUID()
}
func (s *MonolithService) uuidHex() string {
	return strings.ReplaceAll(s.newUUID(), "-", "")
}

// Load returns the decoded workspace state and its revision.
func (s *MonolithService) Load(ctx context.Context) (map[string]any, int64, error) {
	payload, _, rev, err := s.Store.LoadWorkspace(ctx)
	if err != nil {
		return nil, 0, err
	}
	var state map[string]any
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.UseNumber()
	if err := dec.Decode(&state); err != nil {
		return nil, 0, err
	}
	return state, rev, nil
}

func (s *MonolithService) LoadWithRevision(ctx context.Context) (map[string]any, int64, error) {
	state, rev, err := s.Load(ctx)
	if err != nil {
		return nil, 0, err
	}
	state["revision"] = json.Number(strconv.FormatInt(rev, 10))
	s.deriveWorkspaceView(state)
	return state, rev, nil
}

// deriveWorkspaceView applies the BL-35 query-time receivable aging: the
// stored bucket is never trusted; it is derived from dueDate as of the
// workspace period's end, and overdue open invoices read Overdue. Paid
// invoices carry no aging exposure (the reference renders Current).
func (s *MonolithService) deriveWorkspaceView(state map[string]any) {
	period, _ := state["period"].(string)
	span, err := ledger.PeriodBounds(period)
	if err != nil {
		return
	}
	receivables, _ := state["receivables"].([]any)
	for _, raw := range receivables {
		r, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		status, _ := r["status"].(string)
		if status == "Paid" {
			r["agingBucket"] = "Current"
			continue
		}
		due, _ := r["dueDate"].(string)
		bucket, _, err := workflow.DeriveAgingBucket(due, span.End)
		if err != nil {
			continue
		}
		r["agingBucket"] = bucket
		if bucket == "Current" {
			if status == "Overdue" {
				r["status"] = "Open"
			}
		} else {
			r["status"] = "Overdue"
		}
	}
}

// TrialBalance is the monolith workspace's own signed-balance proof.
func (s *MonolithService) TrialBalance(ctx context.Context) (map[string]any, error) {
	state, rev, err := s.Load(ctx)
	if err != nil {
		return nil, err
	}
	tb, err := trialBalance(state, s.now())
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"workspaceId": state["workspaceId"], "period": state["period"],
		"revision": json.Number(strconv.FormatInt(rev, 10)),
	}
	for k, v := range tb {
		out[k] = v
	}
	return out, nil
}

// Execute is execute_command: replay receipt, optional revision, authorize
// action, apply, then compare-and-set save.
func (s *MonolithService) Execute(ctx context.Context, actor WorkspaceActor, action string, payload map[string]any, revision int64, commandID string) (map[string]any, error) {
	payloadBytes, _, rev, err := s.Store.LoadWorkspace(ctx)
	if err != nil {
		return nil, err
	}
	_ = payloadBytes
	// Reload receipts and payload together through LoadWorkspace.
	payloadRaw, receiptsRaw, currentRev, err := s.Store.LoadWorkspace(ctx)
	if err != nil {
		return nil, err
	}
	_ = payloadBytes
	_ = rev
	receipts := map[string]any{}
	if len(bytes.TrimSpace(receiptsRaw)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(receiptsRaw))
		dec.UseNumber()
		// Unreadable receipts fail closed (REQ-0035 review P2-17): ignoring
		// them would run a retried command a second time and the next save
		// would overwrite the receipts with what survived.
		if err := dec.Decode(&receipts); err != nil {
			return nil, wsErr("WORKSPACE_RECEIPTS_CORRUPT: The workspace's command receipts cannot be read; commands are refused until they are repaired.", 500)
		}
	}
	digest := workspaceDigest(actor.PrincipalKey, action, payload)
	if prev, ok := receipts[commandID]; ok {
		if prev != digest {
			return nil, wsErr("COMMAND_ID_REUSED: An idempotency key cannot identify different commands.", 409)
		}
		var state map[string]any
		dec := json.NewDecoder(bytes.NewReader(payloadRaw))
		dec.UseNumber()
		if err := dec.Decode(&state); err != nil {
			return nil, err
		}
		state["revision"] = json.Number(strconv.FormatInt(currentRev, 10))
		s.deriveWorkspaceView(state)
		return state, nil
	}
	if currentRev != revision {
		return nil, wsErr("STALE_REVISION: Another session changed this workspace. Refresh before retrying.", 409)
	}
	allowed := false
	granted := map[string]bool{}
	for _, a := range positions.MonolithCommands(actor.Position) {
		granted[a] = true
		if a == action {
			allowed = true
		}
	}
	if actor.Position.PositionID == "FINANCE_MANAGER" {
		granted["bill.void"], granted["bill.reject"] = true, true
		if action == "bill.void" || action == "bill.reject" {
			allowed = true
		}
	}
	// BL-31: a principal whose command set mixes payables recording with
	// payment or bank reconciliation runs nothing (review P1-2).
	if err := workflow.ValidateDutySeparation(granted); err != nil {
		return nil, wsErr(err.Error(), 403)
	}
	if !allowed {
		if action == "period.lock" || action == "period.unlock" {
			return nil, wsErr("MFA_REQUIRED", 403)
		}
		return nil, wsErr("COMMAND_NOT_AUTHORIZED", 403)
	}
	if !actor.IsHuman {
		switch action {
		// close.checklist attests a close step was done: a person's
		// sign-off, not an agent's (REQ-0035 review P2-7).
		case "journal.review", "bill.approve", "bill.void", "bill.reject", "close.checklist":
			return nil, wsErr("HUMAN_REVIEW_REQUIRED", 403)
		}
	}
	var state map[string]any
	dec := json.NewDecoder(bytes.NewReader(payloadRaw))
	dec.UseNumber()
	if err := dec.Decode(&state); err != nil {
		return nil, err
	}
	// BL-31 maker-checker for a bill: the approver must not be the bill's
	// creator outside solo mode (one active human principal). The creator is
	// read from the workspace audit trail, which records the bill creation.
	selfApproved := false
	if action == "bill.approve" {
		if payloadID, ok := payload["id"]; ok {
			if bill, err := findWSValue(state, "payables", payloadID); err == nil {
				creator, _ := bill["createdByPrincipalKey"].(string)
				if creator == "" {
					creator = billCreatorFromAudit(state, fmt.Sprint(bill["id"]))
				}
				// A bill whose creator is unknown cannot show that its
				// approver is someone else: refuse rather than skip the
				// maker-checker check (REQ-0035 review P2-9).
				if creator == "" {
					return nil, wsErr("SOD_CREATOR_UNKNOWN: The bill's creator is not recorded, so its approval cannot be separated from it. Void the bill and record it again.", 409)
				}
				if creator == actor.PrincipalKey {
					humans := 0
					if principals, perr := s.Store.Principals(ctx); perr == nil {
						for _, pr := range principals {
							if pr.IsHuman && pr.Status == "ACTIVE" {
								humans++
							}
						}
					}
					decision := positions.CheckSelfApproval(humans == 1, true, actor.IsHuman)
					if !decision.Allowed {
						if decision.Reason == positions.KindSODMakerCheckerViolation {
							return nil, wsErr("SOD_MAKER_CHECKER_VIOLATION: Approver Principal ID cannot equal Creator Principal ID.", 409)
						}
						return nil, wsErr(decision.Reason, 403)
					}
					selfApproved = decision.SelfApproved
				}
			}
		}
	}
	if actor.IsHuman {
		if err := s.applyCommand(state, action, payload, &actor); err != nil {
			return nil, err
		}
	} else {
		next, err := s.applyAgentCommand(state, action, payload, &actor)
		if err != nil {
			return nil, err
		}
		state = next
	}
	if selfApproved {
		if list, ok := state["payables"].([]any); ok {
			for _, raw := range list {
				if m, ok := raw.(map[string]any); ok && fmt.Sprint(m["id"]) == fmt.Sprint(payload["id"]) && m["status"] == "Approved" {
					m["selfApproved"] = true
					break
				}
			}
		}
	}
	receipts[commandID] = digest
	newPayload, err := json.Marshal(state)
	if err != nil {
		return nil, err
	}
	newReceipts, err := json.Marshal(receipts)
	if err != nil {
		return nil, err
	}
	ok, err := s.Store.SaveWorkspace(ctx, store.SaveWorkspaceCommand{
		ExpectedRevision: revision, Payload: newPayload, Receipts: newReceipts,
	})
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, wsErr("STALE_REVISION: Another session changed this workspace. Refresh before retrying.", 409)
	}
	state["revision"] = json.Number(strconv.FormatInt(revision+1, 10))
	s.deriveWorkspaceView(state)
	return state, nil
}

// applyAgentCommand runs a command for a principal that is not a person
// (review P1-1). Posting is approval, so an agent never posts: a command that
// would post to the ledger is recorded instead as a Draft proposal carrying
// the command, which a human posts through journal.review. A command that
// posts nothing (a reconciliation, a budget) applies as before. The command
// is first run on a copy, so an invalid command fails exactly as it would
// have, and the copy's side effects are discarded when it becomes a proposal.
func (s *MonolithService) applyAgentCommand(state map[string]any, action string, p map[string]any, actor *WorkspaceActor) (map[string]any, error) {
	probe, err := cloneWorkspace(state)
	if err != nil {
		return nil, err
	}
	if err := s.applyCommand(probe, action, p, actor); err != nil {
		return nil, err
	}
	posted := newPostedEntries(state, probe)
	if len(posted) == 0 {
		return probe, nil
	}
	var lines []any
	for _, e := range posted {
		entryLines, _ := e["lines"].([]any)
		for _, raw := range entryLines {
			l, _ := raw.(map[string]any)
			lines = append(lines, map[string]any{
				"accountCode": l["accountCode"], "debit": l["debit"], "credit": l["credit"], "description": l["description"],
			})
		}
	}
	first := posted[0]
	entry, err := s.appendEntry(state, actor, first["memo"], first["reference"], lines, first["date"], "Agent Proposal", "Draft", nil)
	if err != nil {
		return nil, err
	}
	entry["proposal"] = map[string]any{"action": action, "payload": p}
	s.audit(state, actor, "Journal Entry", "Propose Posting", entry["id"].(string),
		"Proposed "+action+" for human review; nothing posted", wsZero)
	return state, nil
}

// postProposal is journal.review for an agent's proposal: the reviewer posts
// the proposed command as its maker would have run it, against the current
// workspace, so every check runs again. The reviewer approves the lines they
// saw: if the command would now post anything else, nothing is posted.
func (s *MonolithService) postProposal(state, record, proposal map[string]any, reviewer *WorkspaceActor) error {
	action, _ := proposal["action"].(string)
	payload, _ := proposal["payload"].(map[string]any)
	if reviewer == nil {
		return wsErr("HUMAN_REVIEW_REQUIRED", 403)
	}
	if action == "" || payload == nil {
		return wsInvalidPayload()
	}
	makerKey, _ := record["createdByPrincipalKey"].(string)
	makerPos, _ := record["createdByPosition"].(string)
	position, ok := positions.POSITIONS[makerPos]
	if !ok || makerKey == "" {
		return wsErr("INVALID_PROPOSAL: The proposal does not name its maker.", 409)
	}
	maker := WorkspaceActor{PrincipalKey: makerKey, Position: position}
	list, _ := state["journalEntries"].([]any)
	filtered := make([]any, 0, len(list))
	for _, raw := range list {
		if m, ok := raw.(map[string]any); ok && m["id"] == record["id"] {
			continue
		}
		filtered = append(filtered, raw)
	}
	state["journalEntries"] = filtered
	before, err := cloneWorkspace(state)
	if err != nil {
		return err
	}
	if err := s.applyCommand(state, action, payload, &maker); err != nil {
		return err
	}
	posted := newPostedEntries(before, state)
	proposed, _ := record["lines"].([]any)
	var postedLines []any
	for _, e := range posted {
		l, _ := e["lines"].([]any)
		postedLines = append(postedLines, l...)
	}
	if !sameLines(proposed, postedLines) {
		return wsErr("PROPOSAL_CHANGED: The workspace changed since the agent proposed this posting; ask it to propose again.", 409)
	}
	for _, e := range posted {
		e["reviewedByPrincipalKey"] = reviewer.PrincipalKey
		e["proposalId"] = record["id"]
	}
	s.audit(state, reviewer, "Journal Entry", "Post Proposal", fmt.Sprint(record["id"]),
		"Human operator reviewed and posted the agent's "+action+" proposal", wsZero)
	return nil
}

func cloneWorkspace(state map[string]any) (map[string]any, error) {
	raw, err := json.Marshal(state)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

// newPostedEntries lists the posted journal entries in after that before
// does not hold.
func newPostedEntries(before, after map[string]any) []map[string]any {
	seen := map[any]bool{}
	if list, ok := before["journalEntries"].([]any); ok {
		for _, raw := range list {
			if m, ok := raw.(map[string]any); ok {
				seen[m["id"]] = true
			}
		}
	}
	var out []map[string]any
	if list, ok := after["journalEntries"].([]any); ok {
		for _, raw := range list {
			m, ok := raw.(map[string]any)
			if ok && !seen[m["id"]] && m["status"] == "Posted" {
				out = append(out, m)
			}
		}
	}
	return out
}

// sameLines compares two line lists as multisets of account and amounts.
func sameLines(a, b []any) bool {
	key := func(raw any) string {
		l, _ := raw.(map[string]any)
		dr, _ := wsMoneyDefault(l, "debit", wsZero)
		cr, _ := wsMoneyDefault(l, "credit", wsZero)
		return fmt.Sprint(l["accountCode"]) + "|" + dr.String() + "|" + cr.String()
	}
	if len(a) != len(b) {
		return false
	}
	count := map[string]int{}
	for _, l := range a {
		count[key(l)]++
	}
	for _, l := range b {
		k := key(l)
		if count[k] == 0 {
			return false
		}
		count[k]--
	}
	return true
}

func workspaceDigest(key, action string, payload map[string]any) string {
	arr := []any{key, action, payload}
	canon := pythonJSON(arr)
	sum := sha256.Sum256([]byte(canon))
	return hex.EncodeToString(sum[:])
}

// pythonJSON is json.dumps(v, sort_keys=True, separators=(",", ":"), ensure_ascii=True)
// for the value shapes commands carry.
func pythonJSON(v any) string {
	var b strings.Builder
	writePyJSON(&b, v, true)
	return b.String()
}

func writePyJSON(b *strings.Builder, v any, ascii bool) {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		if x {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case string:
		writePyString(b, x, ascii)
	case json.Number:
		b.WriteString(string(x))
	case int:
		b.WriteString(strconv.Itoa(x))
	case int64:
		b.WriteString(strconv.FormatInt(x, 10))
	case float64:
		b.WriteString(strconv.FormatFloat(x, 'g', -1, 64))
	case []any:
		b.WriteByte('[')
		for i, item := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			writePyJSON(b, item, ascii)
		}
		b.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			writePyString(b, k, ascii)
			b.WriteByte(':')
			writePyJSON(b, x[k], ascii)
		}
		b.WriteByte('}')
	default:
		panic(fmt.Sprintf("app: pythonJSON unsupported type %T", v))
	}
}

func writePyString(b *strings.Builder, s string, ascii bool) {
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		default:
			if r < 0x20 || (ascii && r > 0x7e) {
				if r <= 0xffff {
					b.WriteString(fmt.Sprintf(`\u%04x`, r))
				} else {
					r -= 0x10000
					b.WriteString(fmt.Sprintf(`\u%04x\u%04x`, 0xd800+r>>10, 0xdc00+r&0x3ff))
				}
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
}

// ---------------------------------------------------------------------------
// Value helpers
// ---------------------------------------------------------------------------

func wsGet(m map[string]any, key string) any { return m[key] }

func wsString(m map[string]any, key string) (string, bool) {
	v, ok := m[key]
	if !ok || v == nil {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}

func wsList(v any) ([]any, bool) {
	l, ok := v.([]any)
	return l, ok
}

func wsMap(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok
}

func moneyText(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return string(x)
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case bool:
		return ""
	default:
		return fmt.Sprint(v)
	}
}

var wsZero = mustMoney("0")
var wsFour = mustMoney("1000000000000")

func mustMoney(s string) money.Money {
	m, err := money.Parse(s)
	if err != nil {
		panic("app: constant decimal " + s + ": " + err.Error())
	}
	return m
}

func wsMoney(v any, positive, signed bool) (money.Money, error) {
	if _, isBool := v.(bool); isBool || v == nil {
		return money.Money{}, wsErr("INVALID_AMOUNT: Enter a finite amount within the supported range.")
	}
	s := moneyText(v)
	if s == "" {
		return money.Money{}, wsErr("INVALID_AMOUNT: Enter a finite amount within the supported range.")
	}
	m, err := money.Parse(s)
	if err != nil {
		return money.Money{}, wsErr("INVALID_AMOUNT: Enter a finite amount within the supported range.")
	}
	abs := m
	if abs.Cmp(wsZero) < 0 {
		abs = abs.Neg()
	}
	if abs.Cmp(wsFour) > 0 {
		return money.Money{}, wsErr("INVALID_AMOUNT: Enter a finite amount within the supported range.")
	}
	q, err := localization.Q4(m)
	if err != nil {
		return money.Money{}, wsErr("INVALID_AMOUNT: Enter a finite amount within the supported range.")
	}
	if !signed && q.Cmp(wsZero) < 0 {
		return money.Money{}, wsErr("INVALID_AMOUNT: Enter a finite amount within the supported range.")
	}
	if positive && q.Cmp(wsZero) <= 0 {
		return money.Money{}, wsErr("INVALID_AMOUNT: Enter a finite amount within the supported range.")
	}
	return q, nil
}

func wsText(v any, field string, limit int) (string, error) {
	s, ok := v.(string)
	if !ok || strings.TrimSpace(s) == "" || utf8.RuneCountInString(s) > limit {
		return "", wsErr(fmt.Sprintf("INVALID_FIELD: %s is required, up to %d characters.", field, limit))
	}
	return strings.TrimSpace(s), nil
}

func wsNum(m money.Money) json.Number { return json.Number(m.String()) }

func setNum(m map[string]any, key string, v money.Money) { m[key] = wsNum(v) }

func parseWSDate(value any, period string) (string, error) {
	s, ok := value.(string)
	if !ok {
		return "", wsErr("INVALID_DATE: Use YYYY-MM-DD.")
	}
	t, err := time.Parse("2006-01-02", s)
	if err != nil || len(s) != 10 {
		return "", wsErr("INVALID_DATE: Use YYYY-MM-DD.")
	}
	result := t.Format("2006-01-02")
	if period != "" && result[:7] != period {
		return "", wsErr("PERIOD_MISMATCH: Accounting date must fall within the open period.")
	}
	return result, nil
}

func postingDate(state map[string]any, now time.Time) string {
	today := now.UTC().Format("2006-01-02")
	if period, _ := state["period"].(string); strings.HasPrefix(today, period) {
		return today
	}
	period, _ := state["period"].(string)
	return period + "-01"
}

func findWS(state map[string]any, collection, id string) (map[string]any, error) {
	list, _ := state[collection].([]any)
	for _, item := range list {
		if m, ok := item.(map[string]any); ok {
			if rid, _ := m["id"].(string); rid == id {
				return m, nil
			}
		}
	}
	return nil, wsErr(fmt.Sprintf("NOT_FOUND: %s/%s", collection, id), 404)
}

func findWSValue(state map[string]any, collection string, id any) (map[string]any, error) {
	s, _ := id.(string)
	if _, ok := id.(string); !ok {
		return nil, wsErr(fmt.Sprintf("NOT_FOUND: %s/None", collection), 404)
	}
	return findWS(state, collection, s)
}

func findAccount(state map[string]any, code any, category string) (map[string]any, error) {
	s, _ := code.(string)
	list, _ := state["accounts"].([]any)
	for _, item := range list {
		if m, ok := item.(map[string]any); ok {
			if c, _ := m["code"].(string); c == s {
				if category == "" {
					return m, nil
				}
				if cat, _ := m["category"].(string); cat == category {
					return m, nil
				}
			}
		}
	}
	cat := category
	if cat == "" {
		cat = "ledger"
	}
	return nil, wsErr(fmt.Sprintf("INVALID_ACCOUNT: %s is not an eligible %s account.", s, cat))
}

func wsListAppend(state map[string]any, collection string, item any) {
	list, _ := state[collection].([]any)
	state[collection] = append([]any{item}, list...)
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}

func (s *MonolithService) appendEntry(state map[string]any, actor *WorkspaceActor, memoVal, referenceVal any, lines []any, entryDateVal any, source, status string, attachments []any) (map[string]any, error) {
	if len(lines) < 2 || len(lines) > 200 {
		return nil, wsErr("INVALID_LINES: A journal needs between 2 and 200 lines.")
	}
	normalized := make([]any, 0, len(lines))
	totalDr, totalCr := wsZero, wsZero
	for _, raw := range lines {
		line, ok := raw.(map[string]any)
		if !ok {
			return nil, wsErr("INVALID_PAYLOAD: Check the command fields and try again.")
		}
		acct, err := findAccount(state, line["accountCode"], "")
		if err != nil {
			return nil, err
		}
		dr, err := wsMoneyDefault(line, "debit", wsZero)
		if err != nil {
			return nil, err
		}
		cr, err := wsMoneyDefault(line, "credit", wsZero)
		if err != nil {
			return nil, err
		}
		if (dr.Cmp(wsZero) > 0) == (cr.Cmp(wsZero) > 0) {
			return nil, wsErr("INVALID_LINE: Each line must contain a debit or a credit, exclusively.")
		}
		totalDr = totalDr.Add(dr)
		totalCr = totalCr.Add(cr)
		var desc string
		if v, ok := line["description"]; ok && v != nil && fmt.Sprint(v) != "" {
			desc = fmt.Sprint(v)
		} else {
			desc = fmt.Sprint(memoVal)
		}
		desc = truncateRunes(desc, 500)
		row := map[string]any{
			"id": s.newUUID(), "accountCode": acct["code"], "accountName": acct["name"],
			"description": desc, "debit": wsNum(dr), "credit": wsNum(cr),
		}
		// A control-account line keeps its allocation so a draft is settled
		// against the same document when a reviewer posts it (review P0-1).
		if alloc, ok := line["allocation"].(map[string]any); ok && alloc != nil {
			row["allocation"] = alloc
		}
		normalized = append(normalized, row)
	}
	if !totalDr.Equal(totalCr) || totalDr.Cmp(wsZero) <= 0 {
		return nil, wsErr("UNBALANCED_ENTRY: Journal debits and credits must be equal and positive.")
	}
	dateInput := entryDateVal
	if dateInput == nil || dateInput == "" {
		dateInput = postingDate(state, s.now())
	}
	dateStr, err := parseWSDate(dateInput, stringField(state, "period"))
	if err != nil {
		return nil, err
	}
	ref, err := wsText(referenceVal, "reference", 500)
	if err != nil {
		return nil, err
	}
	memoText, err := wsText(memoVal, "memo", 500)
	if err != nil {
		return nil, err
	}
	if attachments == nil {
		attachments = []any{}
	}
	entry := map[string]any{
		"id": "JE-" + strings.ToUpper(s.uuidHex()[:12]), "date": dateStr,
		"reference": ref, "memo": memoText, "source": source, "status": status,
		"lines": normalized, "attachments": attachments,
		"createdByPrincipalKey": nil, "createdByPosition": nil,
	}
	if actor != nil {
		entry["createdByPrincipalKey"] = actor.PrincipalKey
		entry["createdByPosition"] = actor.Position.PositionID
	}
	wsListAppend(state, "journalEntries", entry)
	if status == "Posted" {
		cash := wsZero
		for _, raw := range normalized {
			line := raw.(map[string]any)
			if line["accountCode"] == "1010" {
				dr, _ := wsMoney(line["debit"], false, true)
				cr, _ := wsMoney(line["credit"], false, true)
				cash = cash.Add(dr.Sub(cr))
			}
		}
		if cash.Cmp(wsZero) != 0 {
			cls, err := findWS(state, "closeChecklist", "CLS-03")
			if err != nil {
				return nil, err
			}
			cls["completed"] = false
			wsListAppend(state, "ledgerCashItems", map[string]any{
				"id": "LC-" + s.uuidHex()[:12], "date": dateStr, "entryId": entry["id"],
				"memo": memoText, "amount": wsNum(cash), "reconciled": false,
			})
		}
	}
	return entry, nil
}

type controlAllocation struct {
	kind   string // "receivable" | "payable"
	id     string
	amount money.Money
}

// validateControlAllocations is the BL-10 guard: an ordinary journal against a
// subledger control account (1100 receivables / 2010 payables) must carry a
// validated allocation to an outstanding document for the control-side amount.
func validateControlAllocations(state map[string]any, lines []any) ([]controlAllocation, error) {
	var pending []controlAllocation
	// allocated sums the entry's allocations per document, so two lines
	// cannot each settle the same open amount (REQ-0035 review P2-2).
	allocated := map[string]money.Money{}
	for _, raw := range lines {
		line, ok := raw.(map[string]any)
		if !ok {
			return nil, wsInvalidPayload()
		}
		code, _ := line["accountCode"].(string)
		if code != "1100" && code != "2010" {
			continue
		}
		dr, err := wsMoneyDefault(line, "debit", wsZero)
		if err != nil {
			return nil, err
		}
		cr, err := wsMoneyDefault(line, "credit", wsZero)
		if err != nil {
			return nil, err
		}
		allocRaw, hasAlloc := line["allocation"]
		allocMap, _ := allocRaw.(map[string]any)
		if !hasAlloc || allocMap == nil {
			return nil, wsErr("CONTROL_ACCOUNT_ALLOCATION_REQUIRED: " + code +
				" is a subledger control account; allocate to the document or use the subledger action.")
		}
		docID := ""
		for _, key := range []string{"documentId", "document_id"} {
			if v, ok := allocMap[key].(string); ok && v != "" {
				docID = v
				break
			}
		}
		if docID == "" {
			return nil, wsErr("INVALID_ALLOCATION: The allocation must name the subledger document.")
		}
		amount, err := wsMoney(allocMap["amount"], false, false)
		if err != nil {
			return nil, err
		}
		if amount.Cmp(wsZero) <= 0 {
			return nil, wsErr("INVALID_ALLOCATION: The allocation amount must be positive.")
		}
		if code == "1100" {
			if cr.Cmp(wsZero) <= 0 {
				return nil, wsErr("CONTROL_ACCOUNT_ALLOCATION_REQUIRED: only settlement credits may post to 1100; record new invoices through the receivables action.")
			}
			if !cr.Equal(amount) {
				return nil, wsErr("INVALID_ALLOCATION: The allocation must equal the control-account amount of the line.")
			}
			r, err := findWSValue(state, "receivables", docID)
			if err != nil {
				return nil, wsErr("INVALID_ALLOCATION: Unknown receivable " + docID + ".")
			}
			amt, _ := wsMoney(r["amount"], false, false)
			paid, _ := wsMoney(r["paidAmount"], false, false)
			total := allocated["receivable:"+docID].Add(amount)
			if amt.Sub(paid).Cmp(total) < 0 {
				return nil, wsErr("INVALID_ALLOCATION: Receivable " + docID + " has no outstanding balance for this allocation.")
			}
			allocated["receivable:"+docID] = total
			pending = append(pending, controlAllocation{kind: "receivable", id: docID, amount: amount})
			continue
		}
		if dr.Cmp(wsZero) <= 0 {
			return nil, wsErr("CONTROL_ACCOUNT_ALLOCATION_REQUIRED: only settlement debits may post to 2010; record new bills through the payables action.")
		}
		if !dr.Equal(amount) {
			return nil, wsErr("INVALID_ALLOCATION: The allocation must equal the control-account amount of the line.")
		}
		b, err := findWSValue(state, "payables", docID)
		if err != nil {
			return nil, wsErr("INVALID_ALLOCATION: Unknown bill " + docID + ".")
		}
		if b["status"] != "Approved" {
			return nil, wsErr("INVALID_ALLOCATION: Bill " + docID + " is not approved for settlement.")
		}
		bAmt, _ := wsMoney(b["amount"], false, false)
		if !bAmt.Equal(amount) {
			return nil, wsErr("INVALID_ALLOCATION: The allocation must equal the bill amount (partial settlements are REQ-0011).")
		}
		if _, dup := allocated["payable:"+docID]; dup {
			return nil, wsErr("INVALID_ALLOCATION: Bill " + docID + " is allocated more than once in this entry.")
		}
		allocated["payable:"+docID] = amount
		pending = append(pending, controlAllocation{kind: "payable", id: docID, amount: amount})
	}
	return pending, nil
}

func applyControlAllocations(state map[string]any, allocations []controlAllocation) error {
	for _, a := range allocations {
		switch a.kind {
		case "receivable":
			r, err := findWSValue(state, "receivables", a.id)
			if err != nil {
				return err
			}
			paid, _ := wsMoney(r["paidAmount"], false, false)
			amt, _ := wsMoney(r["amount"], false, false)
			r["paidAmount"] = wsNum(paid.Add(a.amount))
			if amt.Sub(paid.Add(a.amount)).Cmp(wsZero) <= 0 {
				r["status"] = "Paid"
			}
		case "payable":
			b, err := findWSValue(state, "payables", a.id)
			if err != nil {
				return err
			}
			b["status"] = "Paid"
		}
	}
	return nil
}

func resolveBankExceptionTask(state map[string]any, bankItemID any) {
	if fmt.Sprint(bankItemID) == "BF-906" {
		if task, err := findWS(state, "agentTasks", "AGT-102"); err == nil {
			task["resolved"] = true
		}
	}
}

// validateAssetCapitalization is the BL-11 gate: depreciation runs only for
// assets linked to a POSTED capitalization entry whose debit to the asset
// account equals the registered cost.
func validateAssetCapitalization(state map[string]any, record map[string]any, cost money.Money) error {
	id := fmt.Sprint(record["id"])
	entryID, _ := record["capitalizationEntryId"].(string)
	accountCode, _ := record["capitalizationAccountCode"].(string)
	if entryID == "" || accountCode == "" {
		return wsErr("ASSET_NOT_CAPITALIZED: "+id+" has no validated capitalization link; post and link the acquisition before depreciating.", 409)
	}
	var entry map[string]any
	if list, ok := state["journalEntries"].([]any); ok {
		for _, raw := range list {
			m, _ := raw.(map[string]any)
			if m != nil && fmt.Sprint(m["id"]) == entryID {
				entry = m
				break
			}
		}
	}
	if entry == nil {
		return wsErr("ASSET_NOT_CAPITALIZED: capitalization entry "+entryID+" does not exist.", 409)
	}
	if entry["status"] != "Posted" {
		return wsErr("CAPITALIZATION_NOT_POSTED: capitalization entry "+entryID+" is "+fmt.Sprint(entry["status"])+", not Posted.", 409)
	}
	capitalized := wsZero
	if lines, ok := entry["lines"].([]any); ok {
		for _, raw := range lines {
			line, _ := raw.(map[string]any)
			if line != nil && fmt.Sprint(line["accountCode"]) == accountCode {
				dr, err := wsMoney(line["debit"], false, false)
				if err != nil {
					return err
				}
				capitalized = capitalized.Add(dr)
			}
		}
	}
	if !capitalized.Equal(cost) || capitalized.Cmp(wsZero) <= 0 {
		return wsErr("CAPITALIZATION_AMOUNT_MISMATCH: entry "+entryID+" capitalizes "+capitalized.String()+
			" to "+accountCode+"; the register carries "+cost.String()+".", 409)
	}
	return nil
}

func reversalLinesForEntry(entry map[string]any, reason string) ([]any, error) {
	lines, ok := entry["lines"].([]any)
	if !ok || len(lines) == 0 {
		return nil, wsErr("ORIGINAL_ENTRY_MISMATCH: The original entry has no lines to reverse.", 409)
	}
	out := make([]any, 0, len(lines))
	for _, raw := range lines {
		line, _ := raw.(map[string]any)
		if line == nil {
			return nil, wsInvalidPayload()
		}
		dr, err := wsMoneyDefault(line, "debit", wsZero)
		if err != nil {
			return nil, err
		}
		cr, err := wsMoneyDefault(line, "credit", wsZero)
		if err != nil {
			return nil, err
		}
		out = append(out, map[string]any{
			"accountCode": line["accountCode"], "debit": wsNum(cr), "credit": wsNum(dr),
			"description": "沖銷 " + fmt.Sprint(entry["id"]) + "：" + reason,
		})
	}
	return out, nil
}

// billOriginalEntry finds the posted entry that recorded a bill, so a void
// or rejection reverses that entry and nothing else (review P1-3). A bill
// recorded since the fix names its entry. An older bill falls back to its
// memo and reference, and only when exactly one entry that is not already
// reversed matches and credits 2010 with the bill amount.
func billOriginalEntry(state, bill map[string]any) (map[string]any, error) {
	mismatch := wsErr("ORIGINAL_ENTRY_MISMATCH: The reversal must link bill "+fmt.Sprint(bill["id"])+"'s original entry.", 409)
	amount, err := wsMoney(bill["amount"], false, true)
	if err != nil {
		return nil, err
	}
	creditsBill := func(entry map[string]any) bool {
		lines, _ := entry["lines"].([]any)
		for _, raw := range lines {
			l, _ := raw.(map[string]any)
			if l == nil || l["accountCode"] != "2010" {
				continue
			}
			cr, err := wsMoneyDefault(l, "credit", wsZero)
			if err == nil && cr.Equal(amount) {
				return true
			}
		}
		return false
	}
	entries, _ := state["journalEntries"].([]any)
	if id, _ := bill["originalEntryId"].(string); id != "" {
		for _, raw := range entries {
			entry, _ := raw.(map[string]any)
			if entry == nil || entry["id"] != id {
				continue
			}
			if entry["status"] != "Posted" || entry["reversedByBillId"] != nil || !creditsBill(entry) {
				return nil, mismatch
			}
			return entry, nil
		}
		return nil, mismatch
	}
	var found map[string]any
	for _, raw := range entries {
		entry, _ := raw.(map[string]any)
		if entry == nil || entry["status"] != "Posted" || entry["reversedByBillId"] != nil {
			continue
		}
		if fmt.Sprint(entry["reference"]) != fmt.Sprint(bill["reference"]) ||
			fmt.Sprint(entry["memo"]) != "Bill from "+fmt.Sprint(bill["vendor"]) || !creditsBill(entry) {
			continue
		}
		if found != nil {
			return nil, mismatch
		}
		found = entry
	}
	if found == nil {
		return nil, mismatch
	}
	return found, nil
}

func wsMoneyDefault(m map[string]any, key string, def money.Money) (money.Money, error) {
	v, ok := m[key]
	if !ok {
		return def, nil
	}
	return wsMoney(v, false, false)
}

func stringField(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func (s *MonolithService) pair(state map[string]any, debitCode, creditCode string, amount money.Money) ([]any, error) {
	return []any{
		map[string]any{"accountCode": debitCode, "debit": wsNum(amount), "credit": json.Number("0")},
		map[string]any{"accountCode": creditCode, "debit": json.Number("0"), "credit": wsNum(amount)},
	}, nil
}

func (s *MonolithService) audit(state map[string]any, actor *WorkspaceActor, category, action, target, summary string, amount money.Money) {
	prev := "GENESIS"
	if logs, ok := state["auditLogs"].([]any); ok && len(logs) > 0 {
		if first, ok := logs[0].(map[string]any); ok {
			if h, ok := first["hash"].(string); ok {
				prev = h
			}
		}
	}
	actorType := "User"
	actorID := any("Imported local operation")
	var credentialID any
	if actor != nil {
		if !actor.IsHuman {
			actorType = "Agent"
		}
		actorID = actor.PrincipalKey
		if actor.CredentialID != "" {
			credentialID = actor.CredentialID
		}
	}
	event := map[string]any{
		"id":        "AUD-" + strings.ToUpper(s.uuidHex()[:12]),
		"timestamp": s.now().UTC().Format("2006-01-02 15:04:05 UTC"),
		"actorType": actorType, "actorId": actorID, "credentialId": credentialID,
		"category": category, "action": action, "targetId": target, "summary": summary,
		"impactAmount": wsNum(amount), "previousHash": prev,
	}
	hash := sha256.Sum256([]byte(pythonJSON(event)))
	event["hash"] = hex.EncodeToString(hash[:])
	wsListAppend(state, "auditLogs", event)
}

func wsInvalidPayload() error {
	return wsErr("INVALID_PAYLOAD: Check the command fields and try again.")
}

func (s *MonolithService) applyCommand(state map[string]any, action string, p map[string]any, actor *WorkspaceActor) error {
	locked, _ := state["isPeriodLocked"].(bool)
	if locked {
		switch action {
		case "period.unlock", "preferences.update", "budget.save", "forecast.save":
		default:
			return wsErr("PERIOD_LOCKED: Unlock the period before changing its accounting records.", 409)
		}
	}
	switch action {
	case "journal.create":
		source := "Manual Entry"
		if v, ok := p["source"]; ok && v != nil {
			str, ok := v.(string)
			if !ok {
				return wsInvalidPayload()
			}
			source = str
		}
		if source != "Manual Entry" && source != "Agentic Auto-Draft" {
			return wsErr("INVALID_SOURCE: Use the appropriate subledger action for system entries.")
		}
		attachments := []any{}
		if v, ok := p["attachments"]; ok && v != nil {
			list, ok := v.([]any)
			if !ok || len(list) > 20 {
				return wsErr("INVALID_ATTACHMENTS: At most 20 attachments are supported.")
			}
			attachments = list
		}
		for _, raw := range attachments {
			item, ok := raw.(map[string]any)
			if !ok {
				return wsErr("INVALID_ATTACHMENT: Attach a base64 file of at most 15 MB.")
			}
			data, _ := item["dataUrl"].(string)
			prefix, encoded, found := strings.Cut(data, ",")
			if !found || !strings.HasPrefix(prefix, "data:") || !strings.HasSuffix(prefix, ";base64") {
				return wsErr("INVALID_ATTACHMENT: Attach a base64 file of at most 15 MB.")
			}
			content, err := base64.StdEncoding.DecodeString(encoded)
			if err != nil || len(content) > 15*1024*1024 {
				return wsErr("INVALID_ATTACHMENT: Attach a base64 file of at most 15 MB.")
			}
			name, err := wsText(item["name"], "attachment name", 200)
			if err != nil {
				return err
			}
			item["id"] = s.newUUID()
			item["name"] = name
			item["uploadedAt"] = pyISO(s.now())
			item["sizeBytes"] = json.Number(strconv.Itoa(len(content)))
			sum := sha256.Sum256(content)
			item["sha256"] = hex.EncodeToString(sum[:])
		}
		lines, _ := p["lines"].([]any)
		if _, ok := p["lines"]; !ok {
			lines = []any{}
		}
		status := "Posted"
		if actor != nil || source == "Agentic Auto-Draft" {
			status = "Draft"
		}
		allocations, err := validateControlAllocations(state, lines)
		if err != nil {
			return err
		}
		entry, err := s.appendEntry(state, actor, p["memo"], p["reference"], lines, p["date"], source, status, attachments)
		if err != nil {
			return err
		}
		if status == "Posted" {
			if err := applyControlAllocations(state, allocations); err != nil {
				return err
			}
		}
		entryMemo, _ := entry["memo"].(string)
		s.audit(state, actor, "Journal Entry", "Create Entry", entry["id"].(string),
			fmt.Sprintf("Recorded %s journal: %s", strings.ToLower(status), entryMemo), wsZero)

	case "invoice.create":
		amount, err := wsMoney(p["amount"], true, false)
		if err != nil {
			return err
		}
		acct, err := findAccount(state, p["revenueAccountCode"], "Revenue")
		if err != nil {
			return err
		}
		customer, err := wsText(p["customer"], "customer", 500)
		if err != nil {
			return err
		}
		due, err := parseWSDate(p["dueDate"], "")
		if err != nil {
			return err
		}
		issueDate := postingDate(state, s.now())
		for _, key := range []string{"issueDate", "date"} {
			if v, ok := p[key]; ok && v != nil && fmt.Sprint(v) != "" {
				parsed, err := parseWSDate(v, "")
				if err != nil {
					return err
				}
				issueDate = parsed
				break
			}
		}
		record := map[string]any{
			"id": "INV-" + strings.ToUpper(s.uuidHex()[:10]), "customer": customer,
			"issueDate": issueDate, "dueDate": due, "agingBucket": "Current",
			"revenueAccountCode": acct["code"], "amount": wsNum(amount),
			"paidAmount": json.Number("0"), "status": "Open",
		}
		wsListAppend(state, "receivables", record)
		lines, _ := s.pair(state, "1100", acct["code"].(string), amount)
		if _, err := s.appendEntry(state, actor, "Invoice to "+customer, record["id"].(string),
			lines, "", "Manual Entry", "Posted", nil); err != nil {
			return err
		}
		s.audit(state, actor, "Accounts Receivable", "Issue Invoice", record["id"].(string),
			"Issued invoice to "+customer, amount)

	case "invoice.collect":
		record, err := findWSValue(state, "receivables", p["id"])
		if err != nil {
			return err
		}
		amountVal, err := wsMoney(record["amount"], false, false)
		if err != nil {
			return err
		}
		paidVal, err := wsMoney(record["paidAmount"], false, false)
		if err != nil {
			return err
		}
		amount := amountVal.Sub(paidVal)
		if record["status"] == "Paid" || amount.Cmp(wsZero) <= 0 {
			return wsErr("ALREADY_PAID: This invoice has no outstanding balance.", 409)
		}
		lines, _ := s.pair(state, "1010", "1100", amount)
		if _, err := s.appendEntry(state, actor, "Collection from "+fmt.Sprint(record["customer"]),
			fmt.Sprint(record["id"]), lines, "", "Manual Entry", "Posted", nil); err != nil {
			return err
		}
		record["paidAmount"] = record["amount"]
		record["status"] = "Paid"
		record["agingBucket"] = "Current"
		s.audit(state, actor, "Accounts Receivable", "Collect Payment", fmt.Sprint(record["id"]),
			"Recorded invoice collection", amount)

	case "bill.create":
		amount, err := wsMoney(p["amount"], true, false)
		if err != nil {
			return err
		}
		acct, err := findAccount(state, p["expenseAccountCode"], "Expense")
		if err != nil {
			return err
		}
		vendor, err := wsText(p["vendor"], "vendor", 500)
		if err != nil {
			return err
		}
		ref, err := wsText(p["reference"], "reference", 500)
		if err != nil {
			return err
		}
		due, err := parseWSDate(p["dueDate"], "")
		if err != nil {
			return err
		}
		billDate := postingDate(state, s.now())
		for _, key := range []string{"billDate", "date"} {
			if v, ok := p[key]; ok && v != nil && fmt.Sprint(v) != "" {
				parsed, err := parseWSDate(v, "")
				if err != nil {
					return err
				}
				billDate = parsed
				break
			}
		}
		var duplicate *map[string]any
		if list, ok := state["payables"].([]any); ok {
			for _, raw := range list {
				m, _ := raw.(map[string]any)
				if m == nil || m["status"] == "Void" || m["status"] == "Rejected" {
					continue
				}
				if fmt.Sprint(m["vendor"]) == vendor && fmt.Sprint(m["reference"]) == ref {
					duplicate = &m
					break
				}
			}
		}
		var duplicateOverride map[string]any
		if duplicate != nil {
			var ov map[string]any
			for _, key := range []string{"duplicateOverride", "duplicate_override", "override"} {
				if m, ok := p[key].(map[string]any); ok {
					ov = m
					break
				}
			}
			reason := ""
			if ov != nil {
				reason, _ = ov["reason"].(string)
				reason = strings.TrimSpace(reason)
			}
			if reason == "" {
				return wsErr("DUPLICATE_BILL: " + fmt.Sprint((*duplicate)["id"]) + " already records vendor '" + vendor +
					"' with invoice reference '" + ref + "'; supply a recorded override if this is genuinely not a duplicate.")
			}
			// The deciding principal is the verified actor, never a key the
			// payload names (REQ-0035 review P2-8). An agent's override is a
			// proposal a person posts (P1-1), so a person decides it.
			byKey := ""
			if actor != nil {
				byKey = actor.PrincipalKey
			}
			if byKey == "" {
				return wsErr("DUPLICATE_BILL: An override records a reason and the deciding principal.")
			}
			duplicateOverride = map[string]any{"reason": reason, "by_principal_key": byKey}
		}
		record := map[string]any{
			"id": "BILL-" + strings.ToUpper(s.uuidHex()[:10]), "vendor": vendor,
			"reference": ref, "billDate": billDate, "dueDate": due,
			"expenseAccountCode": acct["code"], "expenseAccountName": acct["name"],
			"amount": wsNum(amount), "status": "Pending",
		}
		// The bill carries its creator, so bill.approve's maker-checker
		// check does not depend on the audit trail (REQ-0035 review P2-9).
		if actor != nil {
			record["createdByPrincipalKey"] = actor.PrincipalKey
		}
		if duplicateOverride != nil {
			record["duplicateOverride"] = duplicateOverride
		}
		wsListAppend(state, "payables", record)
		lines, _ := s.pair(state, acct["code"].(string), "2010", amount)
		billEntry, err := s.appendEntry(state, actor, "Bill from "+vendor, ref, lines, "", "Manual Entry", "Posted", nil)
		if err != nil {
			return err
		}
		record["originalEntryId"] = billEntry["id"]
		s.audit(state, actor, "Accounts Payable", "Record Bill", record["id"].(string),
			"Recorded bill from "+vendor, amount)

	case "bill.approve", "bill.pay":
		record, err := findWSValue(state, "payables", p["id"])
		if err != nil {
			return err
		}
		expected := "Pending"
		if action == "bill.pay" {
			expected = "Approved"
		}
		if record["status"] != expected {
			return wsErr(fmt.Sprintf("INVALID_BILL_STATE: Expected %s; found %v.", expected, record["status"]), 409)
		}
		if action == "bill.pay" {
			amount, err := wsMoney(record["amount"], false, false)
			if err != nil {
				return err
			}
			lines, _ := s.pair(state, "2010", "1010", amount)
			if _, err := s.appendEntry(state, actor, "Payment to "+fmt.Sprint(record["vendor"]),
				fmt.Sprint(record["reference"]), lines, "", "Manual Entry", "Posted", nil); err != nil {
				return err
			}
			record["status"] = "Paid"
		} else {
			record["status"] = "Approved"
		}
		actionLabel, summary := "Approve Bill", "Bill approved"
		if action == "bill.pay" {
			actionLabel, summary = "Pay Bill", "Bill paid"
		}
		amount, _ := wsMoney(record["amount"], false, true)
		s.audit(state, actor, "Accounts Payable", actionLabel, fmt.Sprint(record["id"]), summary, amount)

	case "bill.void", "bill.reject":
		record, err := findWSValue(state, "payables", p["id"])
		if err != nil {
			return err
		}
		status := fmt.Sprint(record["status"])
		if status == "Paid" {
			return wsErr("PAID_BILL_NOT_VOIDABLE: Reverse the payment before resolving the bill.", 409)
		}
		if status == "Void" || status == "Rejected" {
			return wsErr("BILL_ALREADY_RESOLVED: Bill "+fmt.Sprint(record["id"])+" is already "+status+".", 409)
		}
		if status != "Pending" && status != "Approved" {
			return wsErr("INVALID_BILL_STATE: Expected Pending; found "+status+".", 409)
		}
		reason, _ := p["reason"].(string)
		reason = strings.TrimSpace(reason)
		if reason == "" {
			if action == "bill.void" {
				reason = "Voided"
			} else {
				reason = "Rejected"
			}
		}
		original, err := billOriginalEntry(state, record)
		if err != nil {
			return err
		}
		reversal, err := reversalLinesForEntry(original, reason)
		if err != nil {
			return err
		}
		label := "Voided"
		if action == "bill.reject" {
			label = "Rejected"
		}
		if _, err := s.appendEntry(state, actor, label+" bill "+fmt.Sprint(record["id"])+": "+reason,
			fmt.Sprint(record["reference"]), reversal, "", "Manual Entry", "Posted", nil); err != nil {
			return err
		}
		disposition := "Void"
		if action == "bill.reject" {
			disposition = "Rejected"
		}
		record["status"] = disposition
		if actor != nil {
			record["voidedByPrincipalKey"] = actor.PrincipalKey
		}
		record["voidReason"] = reason
		record["voidedOriginalEntryId"] = original["id"]
		original["reversedByBillId"] = record["id"]
		amount, _ := wsMoney(record["amount"], false, true)
		s.audit(state, actor, "Accounts Payable", "Resolve Bill", fmt.Sprint(record["id"]), label+" bill: "+reason, amount)

	case "bank.reconcile":
		if err := s.reconcile(state, actor, p["bankId"], p["ledgerId"]); err != nil {
			return err
		}
	case "bank.batch":
		list, _ := state["bankItems"].([]any)
		for _, raw := range append([]any{}, list...) {
			record, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if record["status"] == "Unmatched" && record["suggestedLedgerId"] != nil && record["suggestedLedgerId"] != "" {
				if err := s.reconcile(state, actor, record["id"], record["suggestedLedgerId"]); err != nil {
					return err
				}
			}
		}
	case "bank.exception":
		record, err := findWSValue(state, "bankItems", p["id"])
		if err != nil {
			return err
		}
		if record["status"] == "Matched" {
			return wsErr("ALREADY_RECONCILED: This bank item has been recorded.", 409)
		}
		amount, err := wsMoney(record["amount"], false, true)
		if err != nil {
			return err
		}
		if amount.Cmp(wsZero) == 0 {
			return wsErr("INVALID_AMOUNT: Zero bank movements cannot be posted.")
		}
		// BL-09: resolve an existing unreconciled book cash movement first;
		// matching a candidate posts nothing (no duplicate settlement).
		if cashItems, ok := state["ledgerCashItems"].([]any); ok {
			for _, raw := range cashItems {
				item, _ := raw.(map[string]any)
				if item == nil || item["reconciled"] == true {
					continue
				}
				itemAmount, err := wsMoney(item["amount"], false, true)
				if err != nil || !itemAmount.Equal(amount) {
					continue
				}
				if err := s.reconcile(state, actor, record["id"], item["id"]); err != nil {
					return err
				}
				resolveBankExceptionTask(state, record["id"])
				return nil
			}
		}
		// A document settles automatically only when the movement names its
		// party and exactly one such document has the amount; a same-amount
		// document the movement does not single out is left to a person
		// (review P1-4). Money out pays an approved bill, money in collects an
		// open invoice (the receivables routing BL-09's domain rule has).
		bankItem := workflow.BankItem{ID: fmt.Sprint(record["id"]), Counterparty: fmt.Sprint(record["counterparty"]),
			BankReference: fmt.Sprint(record["bankReference"]), Description: fmt.Sprint(record["description"])}
		collection, party, reference := "payables", "vendor", "reference"
		if amount.Cmp(wsZero) > 0 {
			collection, party, reference = "receivables", "customer", "id"
		}
		var candidates []string
		var named []map[string]any
		if docs, ok := state[collection].([]any); ok {
			for _, raw := range docs {
				doc, _ := raw.(map[string]any)
				if doc == nil {
					continue
				}
				docAmt, err := wsMoney(doc["amount"], false, true)
				if err != nil {
					continue
				}
				if collection == "payables" {
					if doc["status"] != "Approved" || !docAmt.Equal(amount.Neg()) {
						continue
					}
				} else {
					paid, _ := wsMoney(doc["paidAmount"], false, true)
					if doc["status"] == "Paid" || !docAmt.Sub(paid).Equal(amount) {
						continue
					}
				}
				candidates = append(candidates, fmt.Sprint(doc["id"]))
				if workflow.CounterpartyMatches(bankItem, fmt.Sprint(doc[party]), fmt.Sprint(doc[reference])) {
					named = append(named, doc)
				}
			}
		}
		if len(named) != 1 && len(candidates) > 0 {
			return wsErr("COUNTERPARTY_UNMATCHED: Bank item "+bankItem.ID+" matches "+strings.Join(candidates, ", ")+
				" by amount only; settle the right document by hand.", 409)
		}
		if len(named) == 1 {
			doc := named[0]
			var entry map[string]any
			if collection == "payables" {
				lines, _ := s.pair(state, "2010", "1010", amount.Neg())
				entry, err = s.appendEntry(state, actor, "Payment to "+fmt.Sprint(doc["vendor"]),
					fmt.Sprint(doc["reference"]), lines, "", "Manual Entry", "Posted", nil)
				if err != nil {
					return err
				}
				doc["status"] = "Paid"
			} else {
				lines, _ := s.pair(state, "1010", "1100", amount)
				entry, err = s.appendEntry(state, actor, "Collection from "+fmt.Sprint(doc["customer"]),
					fmt.Sprint(doc["id"]), lines, "", "Manual Entry", "Posted", nil)
				if err != nil {
					return err
				}
				doc["paidAmount"] = doc["amount"]
				doc["status"] = "Paid"
				doc["agingBucket"] = "Current"
			}
			var ledgerID any
			if list, ok := state["ledgerCashItems"].([]any); ok {
				for _, lraw := range list {
					li, _ := lraw.(map[string]any)
					if li != nil && li["entryId"] == entry["id"] {
						ledgerID = li["id"]
						break
					}
				}
			}
			if ledgerID == nil {
				return wsInvalidPayload()
			}
			if err := s.reconcile(state, actor, record["id"], ledgerID); err != nil {
				return err
			}
			resolveBankExceptionTask(state, record["id"])
			return nil
		}
		var lines []any
		if amount.Cmp(wsZero) < 0 {
			lines, _ = s.pair(state, "6800", "1010", amount.Neg())
		} else {
			lines, _ = s.pair(state, "1010", "4020", amount)
		}
		entry, err := s.appendEntry(state, actor, fmt.Sprint(record["counterparty"]),
			fmt.Sprint(record["bankReference"]), lines, fmt.Sprint(record["date"]),
			"Reconciliation Adjustment", "Posted", nil)
		if err != nil {
			return err
		}
		var ledgerID any
		if cashItems, ok := state["ledgerCashItems"].([]any); ok {
			for _, raw := range cashItems {
				item, _ := raw.(map[string]any)
				if item != nil && item["entryId"] == entry["id"] {
					ledgerID = item["id"]
					break
				}
			}
		}
		if ledgerID == nil {
			return wsInvalidPayload()
		}
		if err := s.reconcile(state, actor, record["id"], ledgerID); err != nil {
			return err
		}
		if record["id"] == "BF-906" {
			if task, err := findWS(state, "agentTasks", "AGT-102"); err == nil {
				task["resolved"] = true
			}
		}

	case "tax.update":
		record, err := findWSValue(state, "taxSchedules", p["id"])
		if err != nil {
			return err
		}
		var changes map[string]any
		if v, ok := p["updates"]; ok && v != nil {
			changes, ok = v.(map[string]any)
			if !ok {
				return wsInvalidPayload()
			}
		} else {
			changes = map[string]any{}
		}
		for key := range changes {
			if key != "taxableBase" && key != "creditsAndDeductions" && key != "status" {
				return wsErr("INVALID_TAX_UPDATE: Only the calculation inputs and review status are editable.")
			}
		}
		if prov, _ := record["provisionJournalId"].(string); prov != "" {
			if _, ok := changes["taxableBase"]; ok {
				return wsErr("PROVISION_INPUTS_FROZEN: Provision "+prov+" recorded these inputs; adjust through the correction workflow.", 409)
			}
			if _, ok := changes["creditsAndDeductions"]; ok {
				return wsErr("PROVISION_INPUTS_FROZEN: Provision "+prov+" recorded these inputs; adjust through the correction workflow.", 409)
			}
		}
		for _, field := range []string{"taxableBase", "creditsAndDeductions"} {
			if value, ok := changes[field]; ok {
				m, err := wsMoney(value, false, false)
				if err != nil {
					return err
				}
				record[field] = wsNum(m)
			}
		}
		if statusVal, ok := changes["status"]; ok {
			status, _ := statusVal.(string)
			if status != "In Review" && status != "Ready to File" && status != "Nexus Warning" {
				return wsErr("FILING_NOT_CONNECTED: A local update cannot mark a return as filed.")
			}
			record["status"] = status
		}
		s.audit(state, actor, "Tax Provision", "Update Tax Schedule", fmt.Sprint(record["id"]),
			"Updated tax schedule calculation inputs; no tax filing submitted", wsZero)

	case "tax.provision":
		var record map[string]any
		if list, ok := state["taxSchedules"].([]any); ok {
			for _, raw := range list {
				m, _ := raw.(map[string]any)
				if m != nil && m["formCode"] == p["formCode"] && m["jurisdiction"] == p["jurisdiction"] {
					record = m
					break
				}
			}
		}
		if record == nil {
			return wsErr("NOT_FOUND: Unknown tax schedule.", 404)
		}
		if record["provisionJournalId"] != nil && record["provisionJournalId"] != "" {
			return wsErr("ALREADY_POSTED: This provision has already been recorded.", 409)
		}
		base, err := wsMoney(record["taxableBase"], false, true)
		if err != nil {
			return err
		}
		rate, err := wsMoney(record["statutoryRate"], false, true)
		if err != nil {
			return err
		}
		hundred := mustMoney("100")
		quot, err := base.Mul(rate).Div(hundred)
		if err != nil {
			return wsInvalidPayload()
		}
		gross, err := quot.Round(0, money.RoundHalfUp)
		if err != nil {
			return wsInvalidPayload()
		}
		credits, err := wsMoney(record["creditsAndDeductions"], false, true)
		if err != nil {
			return err
		}
		amount := gross.Sub(credits)
		if amount.Cmp(wsZero) < 0 {
			amount = wsZero
		}
		paid, err := wsMoney(p["amount"], false, false)
		if err != nil {
			return err
		}
		if !paid.Equal(amount) {
			return wsErr("PROVISION_MISMATCH: Refresh the tax calculation before posting.")
		}
		lines, _ := s.pair(state, "6800", "2150", amount)
		entry, err := s.appendEntry(state, actor, "Tax provision: "+fmt.Sprint(record["jurisdiction"]),
			fmt.Sprint(record["formCode"]), lines, "", "System Accrual", "Posted", nil)
		if err != nil {
			return err
		}
		record["provisionJournalId"] = entry["id"]
		s.audit(state, actor, "Tax Provision", "Post Tax Accrual", fmt.Sprint(record["id"]),
			"Recorded tax provision; no return filed", amount)

	case "asset.register":
		cost, err := wsMoney(p["costBasis"], true, false)
		if err != nil {
			return err
		}
		salvage := wsZero
		if v, ok := p["salvageValue"]; ok {
			salvage, err = wsMoney(v, false, false)
			if err != nil {
				return err
			}
		}
		lifeNum, ok := p["usefulLifeMonths"].(json.Number)
		life := int64(0)
		if ok {
			life, _ = lifeNum.Int64()
		}
		if !ok || life < 1 || life > 1200 || salvage.Cmp(cost) > 0 {
			return wsErr("INVALID_ASSET: Useful life must be 1–1200 months and salvage cannot exceed cost.")
		}
		category, _ := p["category"].(string)
		if category != "Compute Cluster" && category != "Networking" && category != "Leasehold" && category != "Workstations" {
			return wsErr("INVALID_ASSET_CATEGORY")
		}
		name, err := wsText(p["name"], "asset name", 500)
		if err != nil {
			return err
		}
		record := map[string]any{
			"id": "FA-" + strings.ToUpper(s.uuidHex()[:10]), "name": name, "category": category,
			"inServiceDate": postingDate(state, s.now()), "usefulLifeMonths": lifeNum,
			"costBasis": wsNum(cost), "salvageValue": wsNum(salvage),
			"accumulatedDepreciation": json.Number("0"), "lastDepreciatedPeriod": "", "status": "Active",
		}
		if v, ok := p["capitalizationEntryId"]; ok && v != nil && fmt.Sprint(v) != "" {
			record["capitalizationEntryId"] = fmt.Sprint(v)
			acctCode := ""
			if a, ok := p["capitalizationAccountCode"]; ok && a != nil {
				acctCode = fmt.Sprint(a)
			}
			record["capitalizationAccountCode"] = acctCode
		}
		wsListAppend(state, "fixedAssets", record)
		if cls, err := findWS(state, "closeChecklist", "CLS-05"); err == nil {
			cls["completed"] = false
		}
		s.audit(state, actor, "Fixed Assets", "Register Asset", record["id"].(string),
			"Registered "+name+"; acquisition posting is separate", cost)

	case "asset.depreciate":
		total := wsZero
		assets, _ := state["fixedAssets"].([]any)
		for _, raw := range assets {
			record, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			last, _ := record["lastDepreciatedPeriod"].(string)
			period, _ := state["period"].(string)
			if last >= period {
				continue
			}
			cost, _ := wsMoney(record["costBasis"], false, false)
			salvage, _ := wsMoney(record["salvageValue"], false, false)
			if err := validateAssetCapitalization(state, record, cost); err != nil {
				return err
			}
			accum, _ := wsMoney(record["accumulatedDepreciation"], false, false)
			base := cost.Sub(salvage)
			remaining := base.Sub(accum)
			if remaining.Cmp(wsZero) < 0 {
				remaining = wsZero
			}
			lifeRaw := record["usefulLifeMonths"]
			life, _ := wsMoney(lifeRaw, false, false)
			rawAmount, err := base.Div(life)
			if err != nil {
				return wsInvalidPayload()
			}
			amount, err := rawAmount.Round(2, money.RoundHalfUp)
			if err != nil {
				return wsInvalidPayload()
			}
			if amount.Cmp(remaining) > 0 {
				amount = remaining
			}
			record["accumulatedDepreciation"] = wsNum(accum.Add(amount))
			record["lastDepreciatedPeriod"] = period
			if amount.Equal(remaining) {
				record["status"] = "Fully Depreciated"
			} else {
				record["status"] = "Active"
			}
			total = total.Add(amount)
		}
		if total.Cmp(wsZero) <= 0 {
			return wsErr("NO_DEPRECIATION_DUE: No assets need depreciation for this period.", 409)
		}
		lines, _ := s.pair(state, "6900", "1590", total)
		period, _ := state["period"].(string)
		if _, err := s.appendEntry(state, actor, "Monthly fixed asset depreciation", "DEPR-"+period,
			lines, "", "System Accrual", "Posted", nil); err != nil {
			return err
		}
		if cls, err := findWS(state, "closeChecklist", "CLS-05"); err == nil {
			cls["completed"] = true
		}
		s.audit(state, actor, "Fixed Assets", "Run Depreciation", period,
			"Posted monthly depreciation", total)

	case "close.checklist":
		record, err := findWSValue(state, "closeChecklist", p["id"])
		if err != nil {
			return err
		}
		if record["id"] == "CLS-06" {
			return wsErr("USE_PERIOD_LOCK: The reporting gate is completed by locking the period.")
		}
		completed, _ := record["completed"].(bool)
		record["completed"] = !completed
		word := "reopened"
		if !completed {
			word = "completed"
		}
		s.audit(state, actor, "Period Close", "Toggle Close Task", fmt.Sprint(record["id"]),
			"Checklist task "+word, wsZero)

	case "close.amortize":
		record, err := findWSValue(state, "amortizationSchedules", p["id"])
		if err != nil {
			return err
		}
		last, _ := record["lastPostedPeriod"].(string)
		period, _ := state["period"].(string)
		remainingRaw, _ := record["remainingMonths"].(json.Number)
		remainingMonths, _ := remainingRaw.Int64()
		// One recognition per period while months remain. The "Posted Q4"
		// status the first run sets no longer blocks every later period
		// (REQ-0035 review P3-17).
		if last == period || remainingMonths <= 0 {
			return wsErr("ALREADY_POSTED: This schedule has no recognition due this period.", 409)
		}
		monthly, _ := wsMoney(record["monthlyRecognition"], false, false)
		totalContract, _ := wsMoney(record["totalContractAmount"], false, false)
		recognized, _ := wsMoney(record["recognizedToDate"], false, false)
		amount := monthly
		if diff := totalContract.Sub(recognized); diff.Cmp(amount) < 0 {
			amount = diff
		}
		debit, credit := "pnlAccount", "balanceSheetAccount"
		if record["type"] == "Deferred Revenue" {
			debit, credit = "balanceSheetAccount", "pnlAccount"
		}
		lines, _ := s.pair(state, fmt.Sprint(record[debit]), fmt.Sprint(record[credit]), amount)
		memo := fmt.Sprintf("%s amortization: %s", fmt.Sprint(record["type"]), fmt.Sprint(record["counterparty"]))
		if _, err := s.appendEntry(state, actor, memo, fmt.Sprint(record["contractRef"]),
			lines, "", "System Accrual", "Posted", nil); err != nil {
			return err
		}
		record["recognizedToDate"] = wsNum(recognized.Add(amount))
		record["remainingMonths"] = json.Number(strconv.FormatInt(remainingMonths-1, 10))
		record["status"] = "Posted Q4"
		record["lastPostedPeriod"] = period
		s.audit(state, actor, "Period Close", "Post Amortization", fmt.Sprint(record["id"]),
			"Posted scheduled recognition", amount)

	case "period.lock":
		tb, err := trialBalance(state, s.now())
		if err != nil {
			return err
		}
		balanced, _ := tb["balanced"].(bool)
		if !balanced {
			return wsErr("UNBALANCED_LEDGER: The trial balance must balance before close.", 409)
		}
		if list, ok := state["closeChecklist"].([]any); ok {
			for _, raw := range list {
				r, _ := raw.(map[string]any)
				if r != nil && r["id"] != "CLS-06" {
					if done, _ := r["completed"].(bool); !done {
						return wsErr("CLOSE_INCOMPLETE: Complete the checklist before locking the period.", 409)
					}
				}
			}
		}
		period, _ := state["period"].(string)
		if list, ok := state["fixedAssets"].([]any); ok {
			for _, raw := range list {
				r, _ := raw.(map[string]any)
				last, _ := r["lastDepreciatedPeriod"].(string)
				if last < period && r["status"] == "Active" {
					return wsErr("DEPRECIATION_DUE: Run depreciation before closing.", 409)
				}
			}
		}
		if list, ok := state["bankItems"].([]any); ok {
			for _, raw := range list {
				r, _ := raw.(map[string]any)
				if r["status"] != "Matched" {
					return wsErr("UNRECONCILED_BANK: Match or record all bank items before closing.", 409)
				}
			}
		}
		if list, ok := state["ledgerCashItems"].([]any); ok {
			for _, raw := range list {
				r, _ := raw.(map[string]any)
				if rec, _ := r["reconciled"].(bool); !rec {
					return wsErr("UNRECONCILED_LEDGER: Resolve outstanding book cash movements before closing.", 409)
				}
			}
		}
		if list, ok := state["journalEntries"].([]any); ok {
			for _, raw := range list {
				r, _ := raw.(map[string]any)
				if r["status"] != "Posted" {
					return wsErr("UNPOSTED_JOURNALS: Resolve draft and flagged journals before closing.", 409)
				}
			}
		}
		if list, ok := state["amortizationSchedules"].([]any); ok {
			for _, raw := range list {
				r, _ := raw.(map[string]any)
				rem, _ := r["remainingMonths"].(json.Number)
				n, _ := rem.Int64()
				if r["status"] == "Scheduled" && n > 0 {
					return wsErr("UNPOSTED_SCHEDULES: Record scheduled amortization before closing.", 409)
				}
			}
		}
		state["isPeriodLocked"] = true
		if cls, err := findWS(state, "closeChecklist", "CLS-06"); err == nil {
			cls["completed"] = true
		}
		s.audit(state, actor, "Period Close", "Lock Period", period, "Locked the accounting period", wsZero)

	case "period.unlock":
		if locked != true {
			return wsErr("PERIOD_ALREADY_OPEN", 409)
		}
		state["isPeriodLocked"] = false
		if cls, err := findWS(state, "closeChecklist", "CLS-06"); err == nil {
			cls["completed"] = false
		}
		period, _ := state["period"].(string)
		s.audit(state, actor, "Period Close", "Unlock Period", period, "Reopened the accounting period", wsZero)

	case "agent.resolve":
		record, err := findWSValue(state, "agentTasks", p["id"])
		if err != nil {
			return err
		}
		if resolved, _ := record["resolved"].(bool); resolved {
			return wsErr("ALREADY_RESOLVED", 409)
		}
		switch record["id"] {
		case "AGT-101":
			lines := []any{
				map[string]any{"accountCode": "1010", "debit": 240000},
				map[string]any{"accountCode": "4010", "credit": 60000},
				map[string]any{"accountCode": "2400", "credit": 180000},
			}
			if _, err := s.appendEntry(state, actor, "Citadel Quantitative Systems annual SaaS proposal", "INV-9012",
				lines, "", "Agentic Auto-Draft", "Draft", nil); err != nil {
				return err
			}
		case "AGT-102":
			if err := s.applyCommand(state, "bank.exception", map[string]any{"id": "BF-906"}, actor); err != nil {
				return err
			}
		case "AGT-103":
			if err := s.applyCommand(state, "tax.update", map[string]any{"id": "TAX-CA-FRAN", "updates": map[string]any{"status": "Ready to File"}}, actor); err != nil {
				return err
			}
		}
		record["resolved"] = true
		s.audit(state, actor, "Journal Entry", "Auto-Draft Post", fmt.Sprint(record["id"]),
			"Processed agent suggestion; proposed journals remain drafts pending human review", wsZero)

	case "journal.review":
		record, err := findWSValue(state, "journalEntries", p["id"])
		if err != nil {
			return err
		}
		if record["status"] == "Posted" {
			return wsErr("ALREADY_POSTED", 409)
		}
		if actor != nil && record["createdByPrincipalKey"] == actor.PrincipalKey {
			return wsErr("SOD_MAKER_CHECKER_VIOLATION: Another authorized person must review this journal.", 403)
		}
		if actor != nil {
			if posID, ok := record["createdByPosition"].(string); ok && posID != "" {
				preparer, ok := positions.POSITIONS[posID]
				if !ok || !positions.MayReview(actor.Position, preparer) {
					return wsErr("REVIEW_LEVEL_REQUIRED: This preparer's work requires a higher reviewer.", 403)
				}
			}
		}
		if proposal, ok := record["proposal"].(map[string]any); ok {
			return s.postProposal(state, record, proposal, actor)
		}
		lines, _ := record["lines"].([]any)
		attachments, _ := record["attachments"].([]any)
		source, _ := record["source"].(string)
		// The subledger may have moved since drafting: revalidate the
		// allocations against it and settle them with the posting (P0-1).
		allocations, err := validateControlAllocations(state, lines)
		if err != nil {
			// A draft saved before the P0-1 fix lost its allocations; say
			// how to recover instead of leaving it stuck.
			if strings.Contains(err.Error(), "allocate to the document") {
				return wsErr(err.Error() + " This draft was saved without its allocation and cannot be posted; draft the entry again.")
			}
			return err
		}
		entry, err := s.appendEntry(state, nil, record["memo"], record["reference"], lines, record["date"], source, "Posted", attachments)
		if err != nil {
			return err
		}
		if err := applyControlAllocations(state, allocations); err != nil {
			return err
		}
		// Remove the original draft row.
		list, _ := state["journalEntries"].([]any)
		filtered := make([]any, 0, len(list)-1)
		for _, raw := range list {
			if m, ok := raw.(map[string]any); ok && m["id"] == record["id"] {
				continue
			}
			filtered = append(filtered, raw)
		}
		state["journalEntries"] = filtered
		temporaryID := entry["id"]
		entry["id"] = record["id"]
		entry["createdByPrincipalKey"] = record["createdByPrincipalKey"]
		entry["createdByPosition"] = record["createdByPosition"]
		if actor != nil {
			entry["reviewedByPrincipalKey"] = actor.PrincipalKey
		} else {
			entry["reviewedByPrincipalKey"] = nil
		}
		if cashItems, ok := state["ledgerCashItems"].([]any); ok {
			for _, raw := range cashItems {
				item, _ := raw.(map[string]any)
				if item != nil && item["entryId"] == temporaryID {
					item["entryId"] = record["id"]
				}
			}
		}
		s.audit(state, actor, "Journal Entry", "Create Entry", fmt.Sprint(record["id"]),
			"Human operator reviewed and posted the proposal", wsZero)

	case "preferences.update":
		allowed := map[string]map[string]bool{
			"language":   {"en": true, "zh": true, "es": true, "ja": true},
			"theme":      {"light": true, "dark": true},
			"fontSize":   {"sm": true, "md": true, "lg": true},
			"fontFamily": {"inter": true, "jakarta": true, "jetbrains": true},
		}
		if len(p) == 0 {
			return wsErr("INVALID_PREFERENCE")
		}
		for key := range p {
			if _, ok := allowed[key]; !ok {
				return wsErr("INVALID_PREFERENCE")
			}
		}
		for key, value := range p {
			str, ok := value.(string)
			if !ok || !allowed[key][str] {
				return wsErr("INVALID_PREFERENCE: " + key)
			}
		}
		// A workspace saved without preferences gets the map here instead
		// of panicking on a nil map (REQ-0035 review P3-17).
		prefs, _ := state["preferences"].(map[string]any)
		if prefs == nil {
			prefs = map[string]any{}
			state["preferences"] = prefs
		}
		for key, value := range p {
			prefs[key] = value
		}

	case "budget.save":
		rawRows, ok := p["allocations"].([]any)
		if !ok || len(rawRows) > 200 {
			return wsErr("INVALID_BUDGET")
		}
		codes := map[string]bool{}
		for _, raw := range rawRows {
			row, ok := raw.(map[string]any)
			if !ok {
				return wsErr("INVALID_BUDGET")
			}
			code, err := wsText(row["accountCode"], "budget account code", 32)
			if err != nil {
				return err
			}
			category, _ := row["category"].(string)
			if codes[code] || (category != "Revenue" && category != "Expense") {
				return wsErr("INVALID_BUDGET_ACCOUNT")
			}
			codes[code] = true
			if acct, err := findAccount(state, code, ""); err == nil {
				if acct["category"] != category {
					return wsErr("INVALID_BUDGET_CATEGORY")
				}
			}
			name, err := wsText(row["accountName"], "budget account name", 200)
			if err != nil {
				return err
			}
			dept, _ := row["department"].(string)
			switch dept {
			case "Revenue", "Infrastructure", "Engineering", "GTM & Growth", "G&A & Legal", "Tax":
			default:
				return wsErr("INVALID_BUDGET_DEPARTMENT")
			}
			budget, err := wsMoney(row["q4Budget"], false, false)
			if err != nil {
				return err
			}
			row["accountName"] = name
			row["q4Budget"] = wsNum(budget)
			if v, ok := row["customActual"]; ok && v != nil {
				custom, err := wsMoney(v, false, false)
				if err != nil {
					return err
				}
				row["customActual"] = wsNum(custom)
			}
		}
		state["budgetAllocations"] = rawRows
		period, _ := state["period"].(string)
		s.audit(state, actor, "Period Close", "Update Budget", period, "Saved budget allocations", wsZero)

	case "forecast.save":
		drivers, ok := p["drivers"].(map[string]any)
		if !ok {
			return wsErr("INVALID_FORECAST")
		}
		expected := map[string]bool{
			"scenarioId": true, "scenarioName": true, "quarterlyRevGrowthPct": true,
			"cloudCogsRatioPct": true, "quarterlyOpexGrowthPct": true, "effectiveTaxRatePct": true,
		}
		if len(drivers) != len(expected) {
			return wsErr("INVALID_FORECAST")
		}
		for key := range drivers {
			if !expected[key] {
				return wsErr("INVALID_FORECAST")
			}
		}
		scenarioID, _ := drivers["scenarioId"].(string)
		if scenarioID != "base" && scenarioID != "bull" && scenarioID != "conservative" {
			return wsErr("INVALID_FORECAST")
		}
		name, err := wsText(drivers["scenarioName"], "scenario name", 100)
		if err != nil {
			return err
		}
		drivers["scenarioName"] = name
		minus := mustMoney("-100")
		plus := mustMoney("100")
		for _, key := range []string{"quarterlyRevGrowthPct", "cloudCogsRatioPct", "quarterlyOpexGrowthPct", "effectiveTaxRatePct"} {
			value, err := wsMoney(drivers[key], false, true)
			if err != nil {
				return err
			}
			if value.Cmp(minus) < 0 || value.Cmp(plus) > 0 {
				return wsErr("INVALID_FORECAST_RATE: Use a percentage between -100 and 100.")
			}
		}
		overrides := map[string]any{}
		if v, ok := p["overrides"]; ok && v != nil {
			overrides, ok = v.(map[string]any)
			if !ok || len(overrides) > 16 {
				return wsErr("INVALID_FORECAST_OVERRIDES")
			}
		}
		cellRe := regexp.MustCompile(`^(saas|otherRev|cloudCogs|rndAndGtmOpex)-[1-4]$`)
		for key, value := range overrides {
			if !cellRe.MatchString(key) {
				return wsErr("INVALID_FORECAST_CELL")
			}
			m, err := wsMoney(value, false, true)
			if err != nil {
				return err
			}
			overrides[key] = wsNum(m)
		}
		state["forecastDrivers"] = drivers
		state["forecastOverrides"] = overrides
		period, _ := state["period"].(string)
		s.audit(state, actor, "Period Close", "Update Forecast", period, "Saved forecast drivers and cell overrides", wsZero)

	default:
		return wsErr("UNKNOWN_ACTION", 422)
	}
	return nil
}

func billCreatorFromAudit(state map[string]any, billID string) string {
	if logs, ok := state["auditLogs"].([]any); ok {
		for _, raw := range logs {
			entry, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if entry["category"] == "Accounts Payable" && entry["action"] == "Record Bill" &&
				fmt.Sprint(entry["targetId"]) == billID {
				creator, _ := entry["actorId"].(string)
				return creator
			}
		}
	}
	return ""
}

func (s *MonolithService) reconcile(state map[string]any, actor *WorkspaceActor, bankID, ledgerID any) error {
	bank, err := findWSValue(state, "bankItems", bankID)
	if err != nil {
		return err
	}
	ledger, err := findWSValue(state, "ledgerCashItems", ledgerID)
	if err != nil {
		return err
	}
	if bank["status"] == "Matched" || ledger["reconciled"] == true {
		return wsErr("ALREADY_RECONCILED: A bank or ledger item can only be matched once.", 409)
	}
	bankAmount, err := wsMoney(bank["amount"], false, true)
	if err != nil {
		return err
	}
	ledgerAmount, err := wsMoney(ledger["amount"], false, true)
	if err != nil {
		return err
	}
	if !bankAmount.Equal(ledgerAmount) {
		return wsErr("MATCH_AMOUNT_MISMATCH: Bank and ledger amounts must match, including direction.")
	}
	bank["status"] = "Matched"
	bank["matchedLedgerId"] = ledgerID
	bank["matchConfidence"] = json.Number("100")
	ledger["reconciled"] = true
	allBank, allLedger := true, true
	if list, ok := state["bankItems"].([]any); ok {
		for _, raw := range list {
			r, _ := raw.(map[string]any)
			if r["status"] != "Matched" {
				allBank = false
			}
		}
	}
	if list, ok := state["ledgerCashItems"].([]any); ok {
		for _, raw := range list {
			r, _ := raw.(map[string]any)
			if r["reconciled"] != true {
				allLedger = false
			}
		}
	}
	if allBank && allLedger {
		if cls, err := findWS(state, "closeChecklist", "CLS-03"); err == nil {
			cls["completed"] = true
		}
	}
	s.audit(state, actor, "Bank Reconciliation", "Reconcile Match", fmt.Sprint(bankID),
		fmt.Sprintf("Matched %v to %v", bankID, ledgerID), bankAmount)
	return nil
}

func trialBalance(state map[string]any, now time.Time) (map[string]any, error) {
	balances := map[string]money.Money{}
	order := []string{}
	if list, ok := state["accounts"].([]any); ok {
		for _, raw := range list {
			account, _ := raw.(map[string]any)
			code, _ := account["code"].(string)
			opening, err := wsMoney(account["openingBalance"], false, true)
			if err != nil {
				return nil, err
			}
			if account["normalBalance"] != "debit" {
				opening = opening.Neg()
			}
			balances[code] = opening
			order = append(order, code)
		}
	}
	if list, ok := state["journalEntries"].([]any); ok {
		for _, raw := range list {
			entry, _ := raw.(map[string]any)
			if entry["status"] != "Posted" {
				continue
			}
			lines, _ := entry["lines"].([]any)
			for _, lraw := range lines {
				line, _ := lraw.(map[string]any)
				code, _ := line["accountCode"].(string)
				if _, exists := balances[code]; !exists {
					return nil, wsErr("INVALID_ACCOUNT: " + code)
				}
				dr, err := wsMoney(line["debit"], false, false)
				if err != nil {
					return nil, err
				}
				cr, err := wsMoney(line["credit"], false, false)
				if err != nil {
					return nil, err
				}
				balances[code] = balances[code].Add(dr.Sub(cr))
			}
		}
	}
	rows := make([]any, 0, len(order))
	debit, credit := wsZero, wsZero
	for _, code := range order {
		b := balances[code]
		display := b
		if display.Cmp(wsZero) == 0 && accountNegated(state, code) {
			display = mustMoney("-0.0000")
		}
		rows = append(rows, map[string]any{"accountCode": code, "signedBalance": display.String()})
		if b.Cmp(wsZero) > 0 {
			debit = debit.Add(b)
		} else {
			credit = credit.Add(b.Neg())
		}
	}
	difference := debit.Sub(credit)
	return map[string]any{
		"rows": rows, "debit": debit.String(), "credit": credit.String(),
		"difference": difference.String(), "balanced": debit.Equal(credit),
	}, nil
}

func accountNegated(state map[string]any, code string) bool {
	if list, ok := state["accounts"].([]any); ok {
		for _, raw := range list {
			a, _ := raw.(map[string]any)
			if a != nil && a["code"] == code && a["normalBalance"] != "debit" {
				return true
			}
		}
	}
	return false
}
