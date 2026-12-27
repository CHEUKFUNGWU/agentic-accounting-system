package mcproles

// The mount: one streamable-HTTP MCP server per position, json_response +
// stateless like the reference, behind the RequirePosition guard, with one
// audit row per tools/call. The go-sdk handler is the transport adapter;
// the tool registry and policies are the implementation.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/positions"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/mcpserver"
)

// Dependencies wires the wall to the seam and the shared tool
// implementations. Now and NewID exist so tests and audits stay
// deterministic; production wiring leaves them nil.
type Dependencies struct {
	Store store.Store
	// EvidenceRoot is the attachments directory the tools write evidence
	// under (the store adapter's evidence dir, so BL-23's backup covers it).
	EvidenceRoot string
	// Now is the wall's clock (token expiry, audit timestamps). Nil = UTC now.
	Now func() time.Time
	// NewID generates audit-row and journal identifiers. Nil = uuid4.
	NewID func() string
	// PrincipalPositions is the durable principal→position override map
	// (the reference's PRINCIPAL_POSITIONS global; may be nil).
	PrincipalPositions map[string]positions.Position
}

// now is the nil-safe clock.
func (d *Dependencies) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now().UTC()
}

// newID is the nil-safe identifier generator.
func (d *Dependencies) newID() string {
	if d.NewID != nil {
		return d.NewID()
	}
	return mcpserver.NewUUID()
}

// toolDeps renders the shared tool layer's dependencies for one call.
func (d *Dependencies) toolDeps() *mcpserver.Dependencies {
	return &mcpserver.Dependencies{
		Store:              auditingStore{Store: d.Store},
		EvidenceRoot:       d.EvidenceRoot,
		Now:                d.now,
		NewID:              d.newID,
		PrincipalPositions: d.PrincipalPositions,
	}
}

// Mount registers one guarded MCP surface per position at RolePath on mux
// (the reference's mount_role_servers; ADMIN is not mounted). The mux is
// net/http's: the composition root can hand it to chi (P5's router accepts
// stdlib handlers) — no chi dependency at this layer.
func Mount(mux *http.ServeMux, deps *Dependencies) error {
	if deps == nil || deps.Store == nil {
		return fmt.Errorf("mcproles: mount needs a store")
	}
	handlers := mcpserver.Handlers()
	for _, position := range MountedPositions() {
		server := buildRoleServer(position, handlers, deps)
		handler := NewStreamableHandler(server)
		guarded := guard(position, deps, audit(deps, handler))
		mux.Handle(RolePath(position), guarded)
		mux.Handle(RolePath(position)+"/", guarded)
	}
	return nil
}

// buildRoleServer mirrors build_role_server: the server identity,
// instructions, and the per-position tool registrations from the exposure
// matrix (ToolNames).
func buildRoleServer(position positions.Position, handlers map[string]mcpserver.ToolFunc, deps *Dependencies) *mcp.Server {
	scope := append([]string{}, position.AccountScope...)
	sortStrings(scope)
	shown := strings.Join(scope, ", ")
	if shown == "" {
		shown = "無"
	}
	review := "無"
	if position.CanReview {
		review = "有"
	}
	server := mcp.NewServer(&mcp.Implementation{
		Name:    "agentic-accounting-" + strings.ToLower(position.PositionID),
		Version: "1.0.0",
	}, &mcp.ServerOptions{
		Instructions: "會計崗位：" + position.TitleZh + "（" + position.TitleEn + "）。\n" +
			"職責：" + position.MandateZh + "\n" +
			"可編制科目：" + shown + "\n" +
			"複核權限：" + review + "\n" +
			"身分由連線憑證決定，任何工具都不接受身分參數。\n" +
			"單據優先：有原始單據時用 propose_entry_from_document（它把抽取欄位與文件雜湊一併存證），" +
			"沒有單據只有判斷時才用 create_voucher。",
	})

	toolDeps := deps.toolDeps()
	for _, name := range ToolNames(position) {
		spec, ok := mcpserver.ToolSpecOf(name)
		if !ok {
			// A name in the matrix without a frozen spec is a wiring bug:
			// fail at mount, never serve a schema-drifted surface.
			panic("mcproles: no frozen spec for tool " + name)
		}
		fn, ok := handlers[name]
		if !ok {
			panic("mcproles: no implementation for tool " + name)
		}
		server.AddTool(&mcp.Tool{
			Name:        spec.Name,
			Description: spec.Description,
			InputSchema: json.RawMessage(spec.InputSchema),
		}, callTool(spec.Name, fn, toolDeps, deps))
	}
	return server
}

// callTool adapts one shared implementation to the go-sdk handler
// contract: results become the indent-2 JSON text the reference's FastMCP
// serializes with; refusals become isError results whose text is the
// reference SDK's wrapper form ("Error executing tool <name>: <message>").
//
// callTool writes the call's audit row (REQ-0035 review P1-7, P1-8). It
// audits the tool it actually runs with the arguments the SDK decoded, never
// a second parse of the HTTP body, so a batch or a body with case-variant
// keys cannot hide a call or name another tool. A write the tool makes
// carries the row into the store transaction (auditingStore), so the write
// and its audit commit together and a failed audit insert fails the call.
func callTool(name string, fn mcpserver.ToolFunc, toolDeps *mcpserver.Dependencies, deps *Dependencies) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if reached, ok := ctx.Value(reachedKey{}).(*bool); ok {
			*reached = true
		}
		call := &callAudit{deps: deps, tool: name, started: deps.now()}
		if req.Params != nil {
			call.rawArgs = req.Params.Arguments
		}
		ctx = context.WithValue(ctx, callAuditKey{}, call)
		res := runCall(ctx, name, fn, toolDeps, req)
		call.finish(ctx, res)
		return res, nil
	}
}

func runCall(ctx context.Context, name string, fn mcpserver.ToolFunc, toolDeps *mcpserver.Dependencies, req *mcp.CallToolRequest) *mcp.CallToolResult {
	var raw json.RawMessage
	if req.Params != nil {
		raw = req.Params.Arguments
	}
	args, err := mcpserver.DecodeArgs(raw)
	if err != nil {
		return errorResult(name, err)
	}
	// Arguments are checked against the served schema before the tool runs
	// (REQ-0035 review P2-21).
	if err := mcpserver.ValidateArgs(name, args); err != nil {
		return errorResult(name, err)
	}
	result, err := runToolSafe(ctx, name, fn, toolDeps, args)
	if err != nil {
		return errorResult(name, err)
	}
	text, err := mcpserver.EncodeResult(result)
	if err != nil {
		return errorResult(name, err)
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

type callAuditKey struct{}

// reachedKey marks that a request's tools/call reached callTool, so the
// HTTP-level fallback does not write a second row.
type reachedKey struct{}

// callAudit is one tool call's audit row in the making.
type callAudit struct {
	deps    *Dependencies
	tool    string
	rawArgs json.RawMessage
	started time.Time
	// written is set once a store write committed the row.
	written bool
}

// record builds the call's row with its outcome.
func (c *callAudit) record(ctx context.Context, outcome, errorCode, errorMessage, journalID string) (store.AuditRecord, error) {
	session, err := mcpserver.CurrentSession(ctx)
	if err != nil {
		return store.AuditRecord{}, err
	}
	return buildAudit(c.deps, session, c.tool, c.rawArgs, outcome, errorCode, errorMessage, journalID, c.started), nil
}

// forWrite is the row a store write commits with: the call succeeded as far
// as this write goes.
func (c *callAudit) forWrite(ctx context.Context, journalID, entity string) (*store.AuditRecord, error) {
	rec, err := c.record(ctx, "OK", "", "", journalID)
	if err != nil {
		return nil, err
	}
	// The row names the entity the write touched, not the argument the
	// caller sent (REQ-0035 review P3-9).
	if entity != "" {
		rec.EntityCode = &entity
	}
	return &rec, nil
}

// finish writes the row when no store write carried it (a read, or a
// refusal), and a refusal row when the tool failed after its write.
func (c *callAudit) finish(ctx context.Context, res *mcp.CallToolResult) {
	if c.written && !res.IsError {
		return
	}
	outcome, code, message, journalID := outcomeOf(res)
	rec, err := c.record(ctx, outcome, code, message, journalID)
	if err == nil {
		err = c.deps.Store.AppendAudit(context.WithoutCancel(ctx), rec)
	}
	if err != nil {
		log.Printf("mcproles: audit row lost for %s: %v", c.tool, err)
	}
}

// outcomeOf reads the audit outcome off a tool result.
func outcomeOf(res *mcp.CallToolResult) (outcome, code, message, journalID string) {
	var texts []string
	for _, c := range res.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			texts = append(texts, t.Text)
		}
	}
	text := strings.Join(texts, " ")
	if res.IsError {
		code = "TOOL_REFUSED"
		if found := refusalCodeRe.FindStringSubmatch(text); found != nil {
			code = found[1]
		}
		return "REFUSED", code, clipRunes(text, 600), ""
	}
	var structured struct {
		JournalID string `json:"journal_id"`
	}
	if err := json.Unmarshal([]byte(text), &structured); err == nil {
		journalID = structured.JournalID
	}
	return "OK", "", "", journalID
}

// auditingStore hands the current tool call's audit row to the store writes
// a tool makes, so the first committed write carries it (P1-8).
type auditingStore struct {
	store.Store
}

func pendingAudit(ctx context.Context) *callAudit {
	c, _ := ctx.Value(callAuditKey{}).(*callAudit)
	if c == nil || c.written {
		return nil
	}
	return c
}

func (a auditingStore) SaveJournal(ctx context.Context, cmd store.SaveJournalCommand) (store.SaveJournalResult, error) {
	call := pendingAudit(ctx)
	if call == nil || cmd.Audit != nil {
		return a.Store.SaveJournal(ctx, cmd)
	}
	var journalID, entity string
	_ = json.Unmarshal(cmd.Entry["journal_id"], &journalID)
	_ = json.Unmarshal(cmd.Entry["entity_code"], &entity)
	rec, err := call.forWrite(ctx, journalID, entity)
	if err != nil {
		return store.SaveJournalResult{}, err
	}
	cmd.Audit = rec
	res, err := a.Store.SaveJournal(ctx, cmd)
	if err == nil {
		call.written = true
	}
	return res, err
}

func (a auditingStore) ClaimDocumentForProposal(ctx context.Context, cmd store.ClaimDocumentForProposalCommand) (store.ConversionResult, error) {
	call := pendingAudit(ctx)
	if call == nil || cmd.Audit != nil {
		return a.Store.ClaimDocumentForProposal(ctx, cmd)
	}
	var journalID string
	_ = json.Unmarshal(cmd.Draft["journal_id"], &journalID)
	rec, err := call.forWrite(ctx, journalID, cmd.EntityCode)
	if err != nil {
		return store.ConversionResult{}, err
	}
	cmd.Audit = rec
	res, err := a.Store.ClaimDocumentForProposal(ctx, cmd)
	if err == nil {
		call.written = true
	}
	return res, err
}

func (a auditingStore) RaiseException(ctx context.Context, cmd store.RaiseExceptionCommand) (store.Exception, error) {
	call := pendingAudit(ctx)
	if call == nil || cmd.Audit != nil {
		return a.Store.RaiseException(ctx, cmd)
	}
	journalID := ""
	if cmd.Record.JournalID != nil {
		journalID = *cmd.Record.JournalID
	}
	rec, err := call.forWrite(ctx, journalID, cmd.Record.EntityCode)
	if err != nil {
		return store.Exception{}, err
	}
	cmd.Audit = rec
	res, err := a.Store.RaiseException(ctx, cmd)
	// A replay from an idempotency receipt commits the audit row too.
	var replay *store.ReplayedCommand
	if err == nil || errors.As(err, &replay) {
		call.written = true
	}
	return res, err
}

func (a auditingStore) ResolveException(ctx context.Context, cmd store.ResolveExceptionCommand) (store.Exception, bool, error) {
	call := pendingAudit(ctx)
	if call == nil || cmd.Audit != nil {
		return a.Store.ResolveException(ctx, cmd)
	}
	rec, err := call.forWrite(ctx, "", "")
	if err != nil {
		return store.Exception{}, false, err
	}
	cmd.Audit = rec
	res, found, err := a.Store.ResolveException(ctx, cmd)
	if err == nil && found {
		call.written = true
	}
	return res, found, err
}

func (a auditingStore) ProposeExceptionResolution(ctx context.Context, cmd store.ProposeExceptionResolutionCommand) (store.ExceptionProposal, bool, error) {
	call := pendingAudit(ctx)
	if call == nil || cmd.Audit != nil {
		return a.Store.ProposeExceptionResolution(ctx, cmd)
	}
	rec, err := call.forWrite(ctx, "", "")
	if err != nil {
		return store.ExceptionProposal{}, false, err
	}
	cmd.Audit = rec
	res, found, err := a.Store.ProposeExceptionResolution(ctx, cmd)
	if err == nil && found {
		call.written = true
	}
	return res, found, err
}

// runToolSafe converts a panicking tool handler into a structured refusal:
// go-sdk v1.7.0 has no recover of its own, and net/http's connection-level
// recovery would otherwise surface after the audit defer with no trace of
// what the tool did before panicking.
func runToolSafe(ctx context.Context, name string, fn mcpserver.ToolFunc, toolDeps *mcpserver.Dependencies, args map[string]json.RawMessage) (result any, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("TOOL_PANIC: 工具 '%s' 內部錯誤，已拒絕並記錄。", name)
			result = nil
		}
	}()
	return fn(ctx, toolDeps, args)
}

// errorResult wraps a refusal the way the reference SDK's tool.run does
// (base.py): ToolError messages land on the result with isError, prefixed
// "Error executing tool <name>: " — protocol-level errors would hide the
// structured code from the model and from the audit.
func errorResult(name string, err error) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		IsError: true,
		Content: []mcp.Content{&mcp.TextContent{
			Text: fmt.Sprintf("Error executing tool %s: %s", name, err.Error()),
		}},
	}
}

// guard is RequirePosition: refuse a credential that does not resolve or
// does not belong to this surface, then hand the request downstream with
// the session on its context. Denials answer the reference's JSON form and
// write NO audit row (the reference returns _deny before its capture).
func guard(position positions.Position, deps *Dependencies, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := ParseBearer(r.Header.Get("Authorization"))
		session, err := ResolveToken(r.Context(), deps.Store, token, deps.now())
		if err != nil {
			writeDeny(w, denyUnauthorized())
			return
		}
		if session.Position.PositionID != position.PositionID {
			writeDeny(w, denyPositionMismatch(session, position.PositionID))
			return
		}
		next.ServeHTTP(w, r.WithContext(mcpserver.WithSession(r.Context(), session)))
	})
}

// writeDeny writes {"error", "detail"} with the status — _deny's body.
func writeDeny(w http.ResponseWriter, d *Deny) {
	body, _ := json.Marshal(map[string]string{"error": d.Code, "detail": d.Detail})
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Length", fmt.Sprint(len(body)))
	w.WriteHeader(d.Status)
	_, _ = w.Write(body)
}

// NewStreamableHandler exposes one server as a stateless json_response
// streamable-HTTP handler (the reference's streamable_http_path="/",
// json_response=True, stateless_http=True).
func NewStreamableHandler(server *mcp.Server) http.Handler {
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
}

// ---------------------------------------------------------------------------
// Per-call audit — the transport is the only place that sees every tool
// call (mcp_roles.RequirePosition._audit)
// ---------------------------------------------------------------------------

// sensitiveKeys is _SENSITIVE_KEYS: document bytes never enter the audit
// row — content is replaced by its sha256.
var sensitiveKeys = map[string]bool{"content_base64": true}

// refusalCodeRe is _REFUSAL_CODE: the first UPPER_SNAKE run (≥6 chars) in a
// refusal text is the structured code the audit row records.
var refusalCodeRe = regexp.MustCompile(`\b([A-Z][A-Z0-9_]{5,})\b`)

// bodyRecorder captures the request and response bodies for one request.
type bodyRecorder struct {
	reqBody  []byte
	status   int
	respBody []byte
}

// audit wraps one guarded surface. callTool writes each tool call's row;
// this layer writes one only for a tools/call that never reached a tool
// (an unknown tool, a malformed request, a transport refusal), recording it
// as REFUSED or, for an HTTP error, TRANSPORT_ERROR, never OK (P1-8). A
// JSON-RPC batch is refused before the SDK sees it (P1-7).
func audit(deps *Dependencies, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil {
			const maxMCPBodyBytes = 64 << 20 // evidence payloads are bounded; refuse unbounded bodies
			r.Body = http.MaxBytesReader(w, r.Body, maxMCPBodyBytes)
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				var tooLarge *http.MaxBytesError
				if errors.As(err, &tooLarge) {
					http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
					return
				}
				http.Error(w, "failed to read request body", http.StatusBadRequest)
				return
			}
			_ = r.Body.Close()
			if trimmed := bytes.TrimLeft(raw, " \t\r\n"); len(trimmed) > 0 && trimmed[0] == '[' {
				http.Error(w, "JSON-RPC batches are not accepted; send one request per call", http.StatusBadRequest)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(raw))
			rec := &bodyRecorder{reqBody: raw}
			started := deps.now()
			capture := &auditResponseWriter{ResponseWriter: w}
			reached := false
			ctx := context.WithValue(r.Context(), reachedKey{}, &reached)
			defer func() {
				if reached {
					return
				}
				rec.status = capture.status
				rec.respBody = capture.body.Bytes()
				if err := writeAudit(context.WithoutCancel(ctx), deps, rec, started); err != nil {
					log.Printf("mcproles: audit row lost: %v", err)
				}
			}()
			next.ServeHTTP(capture, r.WithContext(ctx))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// auditResponseWriter captures the status and body bytes.
type auditResponseWriter struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
	wrote  bool
}

func (w *auditResponseWriter) WriteHeader(status int) {
	if !w.wrote {
		w.status = status
		w.wrote = true
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *auditResponseWriter) Write(b []byte) (int, error) {
	if !w.wrote {
		w.status = http.StatusOK
		w.wrote = true
	}
	w.body.Write(b)
	return w.ResponseWriter.Write(b)
}

// writeAudit records a tools/call that never reached a tool (the HTTP-level
// fallback of audit): the outcome is REFUSED for a JSON-RPC error and
// TRANSPORT_ERROR for an HTTP error status.
func writeAudit(ctx context.Context, deps *Dependencies, rec *bodyRecorder, started time.Time) error {
	var request struct {
		Method string `json:"method"`
		Params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		} `json:"params"`
	}
	if len(rec.reqBody) == 0 {
		return nil
	}
	if err := json.Unmarshal(rec.reqBody, &request); err != nil {
		return nil
	}
	if request.Method != "tools/call" {
		return nil // tools/list is discovery traffic, not activity
	}
	session, err := mcpserver.CurrentSession(ctx)
	if err != nil {
		return err
	}
	outcome, errorCode, errorMessage := "REFUSED", "TOOL_REFUSED", ""
	if rec.status >= 400 {
		outcome, errorCode = "TRANSPORT_ERROR", "TRANSPORT_ERROR"
		errorMessage = clipRunes(fmt.Sprintf("HTTP %d: %s", rec.status, strings.TrimSpace(string(rec.respBody))), 600)
	} else {
		var payload struct {
			Error *json.RawMessage `json:"error"`
		}
		if err := json.Unmarshal(rec.respBody, &payload); err == nil && payload.Error != nil {
			errorMessage = clipRunes(string(*payload.Error), 600)
			if found := refusalCodeRe.FindStringSubmatch(errorMessage); found != nil {
				errorCode = found[1]
			}
		}
	}
	tool := request.Params.Name
	if tool == "" {
		tool = "unknown"
	}
	row := buildAudit(deps, session, tool, request.Params.Arguments, outcome, errorCode, errorMessage, "", started)
	return deps.Store.AppendAudit(ctx, row)
}

// buildAudit assembles one mcp_audit_logs row: the redacted arguments with
// the authenticated credential, the outcome and refusal code, the entity
// and journal the call concerned.
func buildAudit(deps *Dependencies, session mcpserver.Session, tool string, rawArgs json.RawMessage, outcome, errorCode, errorMessage, journalID string, started time.Time) store.AuditRecord {
	var args map[string]any
	if len(rawArgs) > 0 {
		dec := json.NewDecoder(bytes.NewReader(rawArgs))
		dec.UseNumber()
		if err := dec.Decode(&args); err != nil {
			args = map[string]any{}
		}
	}
	if args == nil {
		args = map[string]any{}
	}
	documents := []string{}
	redactedMap, _ := redact(args, &documents, 0).(map[string]any)
	if redactedMap == nil {
		redactedMap = map[string]any{}
	}
	redactedMap["_authenticated_credential_id"] = session.CredentialID
	if journalID == "" {
		journalID = stringArg(args, "journal_id")
	}
	paramsJSON, err := json.Marshal(redactedMap)
	if err != nil {
		paramsJSON = []byte("{}")
	}
	docJSON, _ := json.Marshal(documents)
	entityCode := stringArg(args, "entity_code")
	if entityCode == "" {
		entityCode = mcpserver.DefaultEntity
	}
	var errCodePtr, errMsgPtr, entityPtr, journalPtr *string
	if errorCode != "" {
		errCodePtr = &errorCode
	}
	if errorMessage != "" {
		errMsgPtr = &errorMessage
	}
	if entityCode != "" {
		entityPtr = &entityCode
	}
	if journalID != "" {
		journalPtr = &journalID
	}
	duration := deps.now().Sub(started).Milliseconds()
	return store.AuditRecord{
		LogID:           deps.newID(),
		Position:        session.Position.PositionID,
		PrincipalKey:    session.PrincipalKey,
		Tool:            tool,
		Outcome:         outcome,
		ErrorCode:       errCodePtr,
		ErrorMessage:    errMsgPtr,
		EntityCode:      entityPtr,
		JournalID:       journalPtr,
		ParamsJSON:      clipRunes(string(paramsJSON), 4000),
		DocumentSHA256s: string(docJSON),
		DurationMs:      &duration,
		CreatedAt:       isoOfAudit(deps.now()),
	}
}

// redact ports _redact: file content becomes its sha256, long strings are
// truncated — the row stays useful without storing the documents.
func redact(value any, documents *[]string, depth int) any {
	if depth > 4 {
		return "…"
	}
	switch v := value.(type) {
	case map[string]any:
		out := map[string]any{}
		for key, item := range v {
			if sensitiveKeys[key] {
				if s, ok := item.(string); ok {
					digest := contentSHA(s)
					if digest != "" {
						*documents = append(*documents, digest)
					}
					// Undecodable bytes render null (the reference's
					// _sha256_of returns None), never "".
					var digestAny any
					if digest != "" {
						digestAny = digest
					}
					out[key] = map[string]any{
						"redacted":      true,
						"sha256":        digestAny,
						"base64_length": len(s),
					}
					continue
				}
			}
			out[key] = redact(item, documents, depth+1)
		}
		return out
	case []any:
		if len(v) > 20 {
			v = v[:20]
		}
		out := make([]any, 0, len(v))
		for _, item := range v {
			out = append(out, redact(item, documents, depth+1))
		}
		return out
	case string:
		runes := []rune(v)
		if len(runes) > 300 {
			return string(runes[:300]) + "…"
		}
		return v
	default:
		return value
	}
}

// contentSHA is _redact's base64 decode + sha256 ("" on garbage — the
// digest key stays but carries the empty value, as the reference's null).
func contentSHA(b64 string) string {
	decoded, err := base64Std.DecodeString(b64)
	if err != nil {
		return ""
	}
	return store.TokenDigest(string(decoded))
}

func stringArg(args map[string]any, key string) string {
	if v, ok := args[key].(string); ok {
		return v
	}
	return ""
}

func clipRunes(s string, n int) string {
	runes := []rune(s)
	if len(runes) > n {
		return string(runes[:n])
	}
	return s
}

func sortStrings(in []string) { sort.Strings(in) }

// base64Std decodes the audit redaction's content fields.
var base64Std = base64.StdEncoding

// isoOfAudit renders the audit row's timestamp (the wire ISO form).
func isoOfAudit(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05+00:00") }
