package mcpserver

// The tool registry: the handler table the role surfaces (P4 mcproles)
// register from, plus the argument/value helpers the tools share. One
// implementation per tool, shared by every position — visibility is the
// wall's decision (which tools are registered on a surface), never a
// handler's.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
)

// ToolFunc is one tool's shared implementation: raw arguments in (decoded
// per tool), a JSON-ready result out, a *ToolError (or another error) on
// refusal. The session arrives on the context (the wall sets it).
type ToolFunc func(ctx context.Context, d *Dependencies, args map[string]json.RawMessage) (any, error)

// Handlers is the frozen tool-name → implementation table. The names are
// the versioned contract of ADR-0001 D1.
func Handlers() map[string]ToolFunc {
	table := map[string]ToolFunc{
		"whoami":                       whoami,
		"list_accounts":                list_accounts,
		"get_account_ledger":           get_account_ledger,
		"list_vouchers":                list_vouchers,
		"get_voucher":                  get_voucher,
		"get_reporting_pack":           get_reporting_pack,
		"create_voucher":               create_voucher,
		"propose_entry_from_document":  propose_entry_from_document,
		"attach_evidence":              attach_evidence,
		"submit_voucher":               submit_voucher,
		"void_voucher":                 void_voucher,
		"reverse_voucher":              reverse_voucher,
		"get_pending_reviews":          get_pending_reviews,
		"raise_exception":              raise_exception,
		"list_exceptions":              list_exceptions,
		"resolve_exception":            resolve_exception,
		"get_agent_activity":           get_agent_activity,
		"get_unreviewed_agent_entries": get_unreviewed_agent_entries,
	}
	// Every tool works in the served entity only (REQ-0035 review P1-13).
	for name, fn := range table {
		table[name] = scopeToDefaultEntity(fn)
	}
	return table
}

// ---------------------------------------------------------------------------
// exceptions — how a bot hands something to a human
// ---------------------------------------------------------------------------

// raise_exception ports _raise_exception.
func raise_exception(ctx context.Context, d *Dependencies, args map[string]json.RawMessage) (any, error) {
	sess, err := CurrentSession(ctx)
	if err != nil {
		return nil, err
	}
	entityCode := argString(args, "entity_code", DefaultEntity)
	subject := argString(args, "subject", "")
	detail := argString(args, "detail", "")
	journalID := argString(args, "journal_id", "")
	// The reference trims first, then defaults (mcp_roles.py:923): a
	// whitespace-only subject is 未命名例外, not "".
	subject = trimSpace(subject)
	if subject == "" {
		subject = "未命名例外"
	}
	record := store.Exception{
		ExceptionID:          d.newID(),
		EntityCode:           entityCode,
		Subject:              subject,
		Detail:               detail,
		RaisedByPrincipalKey: sess.PrincipalKey,
		RaisedByPosition:     sess.Position.PositionID,
		Status:               "OPEN",
	}
	if journalID != "" {
		record.JournalID = &journalID
	}
	response := NewObj(
		"exception_id", record.ExceptionID,
		"status", "OPEN",
		"message", "已交給人處理。不確定時不要猜——升級比編一個看起來合理的分錄安全。",
	)
	cmd := store.RaiseExceptionCommand{Record: record, At: isoOf(d.now())}
	// An idempotency_key makes a retried raise answer with the first
	// exception instead of opening a second (REQ-0035 review P2-19).
	receipt := toolReceiptFor(sess, "raise_exception", entityCode, args)
	if receipt != nil {
		save, err := receipt.save(response)
		if err != nil {
			return nil, err
		}
		cmd.Receipt = save
	}
	if _, err := d.Store.RaiseException(ctx, cmd); err != nil {
		var replay *store.ReplayedCommand
		if receipt != nil && errors.As(err, &replay) {
			return receipt.replay(replay.Outcome)
		}
		return nil, err
	}
	return response, nil
}

// list_exceptions ports _list_exceptions.
func list_exceptions(ctx context.Context, d *Dependencies, args map[string]json.RawMessage) (any, error) {
	_, err := CurrentSession(ctx)
	if err != nil {
		return nil, err
	}
	entityCode := argString(args, "entity_code", DefaultEntity)
	status := argString(args, "status", "OPEN")
	rows, err := d.Store.ListExceptions(ctx, store.ExceptionsQuery{EntityCode: entityCode, Status: status})
	if err != nil {
		return nil, err
	}
	return NewObj("count", len(rows), "exceptions", exceptionsView(rows)), nil
}

// resolve_exception ports _resolve_exception, with one change (REQ-0035
// review P2-22, SRC-0033): only a person closes an exception. An agent's
// call records its note as a proposed resolution and the exception stays
// OPEN until a person confirms it through the REST queue. The reference let
// the finance manager agent close any exception, its own included.
func resolve_exception(ctx context.Context, d *Dependencies, args map[string]json.RawMessage) (any, error) {
	sess, err := CurrentSession(ctx)
	if err != nil {
		return nil, err
	}
	exceptionID := argString(args, "exception_id", "")
	note := argString(args, "note", "")
	if trimSpace(note) == "" {
		return nil, toolerrf(CodeNoteRequired, "結案必須說明處理方式。")
	}
	if inScope, err := d.exceptionInScope(ctx, exceptionID); err != nil {
		return nil, err
	} else if !inScope {
		return nil, toolerrf(CodeExceptionNotFound, "'%s'", exceptionID)
	}
	_, ok, err := d.Store.ProposeExceptionResolution(ctx, store.ProposeExceptionResolutionCommand{
		Proposal: store.ExceptionProposal{
			ExceptionID:            exceptionID,
			ProposedByPrincipalKey: sess.PrincipalKey,
			ProposedByPosition:     sess.Position.PositionID,
			Note:                   note,
		},
		At: isoOf(d.now()),
	})
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, toolerrf(CodeExceptionNotFound, "'%s'", exceptionID)
	}
	return NewObj(
		"exception_id", exceptionID,
		"status", "OPEN",
		"proposed_by", sess.PrincipalKey,
		"message", "已提出處理建議；例外仍為未結，需由人確認結案。",
	), nil
}

// exceptionsView renders the wire form (the store's wire tags already
// mirror get_exceptions' dict).
func exceptionsView(rows []store.Exception) []store.Exception {
	if rows == nil {
		return []store.Exception{}
	}
	return rows
}

func trimSpace(s string) string {
	return strings.TrimSpace(s)
}

// ---------------------------------------------------------------------------
// shared value helpers
// ---------------------------------------------------------------------------

// rawOf marshals a value to wire JSON (Obj marshals in insertion order;
// RawMessage passes through).
func rawOf(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic("mcpserver: result value does not marshal: " + err.Error())
	}
	return b
}

// jsonStr reads one raw argument as a string (absent/null → ""; the
// reference's falsy read).
func jsonStr(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return ""
	}
	return s
}

// jsonScalar renders a payload amount the way the reference's
// str(value) would: strings pass, numbers keep their literal text (never a
// float round-trip), nil is "".
func jsonScalar(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return ""
	}
	return strOf(v)
}

// ToolSpecOf returns one tool's frozen metadata (name, description, input
// schema) captured from the reference's FastMCP list_tools; the role
// surfaces register with exactly these forms.
func ToolSpecOf(name string) (toolSpec, bool) {
	spec, ok := toolSpecs[name]
	return spec, ok
}

// EncodeResult renders one tool result the way the reference's FastMCP
// serializes: pydantic_core.to_json(..., indent=2) — two-space indent,
// keys in insertion order (Obj preserves it), no HTML escaping, numbers
// kept literal.
func EncodeResult(result any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(result); err != nil {
		return "", err
	}
	return strings.TrimRight(buf.String(), "\n"), nil
}
