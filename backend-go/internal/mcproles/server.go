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

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/domain/positions"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/store"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/mcpserver"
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
		Store:              d.Store,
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
		}, callTool(spec.Name, fn, toolDeps))
	}
	return server
}

// callTool adapts one shared implementation to the go-sdk handler
// contract: results become the indent-2 JSON text the reference's FastMCP
// serializes with; refusals become isError results whose text is the
// reference SDK's wrapper form ("Error executing tool <name>: <message>")
// — the frozen wire shape the audit row reads.
func callTool(name string, fn mcpserver.ToolFunc, toolDeps *mcpserver.Dependencies) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args, err := mcpserver.DecodeArgs(req.Params.Arguments)
		if err != nil {
			return errorResult(name, err), nil
		}
		result, err := runToolSafe(ctx, name, fn, toolDeps, args)
		if err != nil {
			return errorResult(name, err), nil
		}
		text, err := mcpserver.EncodeResult(result)
		if err != nil {
			return errorResult(name, err), nil
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: text}},
		}, nil
	}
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

// audit wraps one guarded surface: the request body is buffered back for
// the handler, the response body captured, and one mcp_audit_logs row
// written per tools/call. An audit failure must not break the request —
// it is logged and swallowed (the reference's _audit contract).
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
			r.Body = io.NopCloser(bytes.NewReader(raw))
			rec := &bodyRecorder{reqBody: raw}
			started := deps.now()
			capture := &auditResponseWriter{ResponseWriter: w}
			// The audit row is written from a defer so even a panicking
			// tool handler leaves its trace (§3 audit-trail invariant);
			// callTool's recover converts the panic itself into a refusal.
			defer func() {
				rec.status = capture.status
				rec.respBody = capture.body.Bytes()
				// The audit write runs on a cancellation-proof context (the
				// request context dies with the handler) and never breaks
				// the request: an audit failure must not fail work — but a
				// lost row is a control failure, so it is logged loudly.
				if err := writeAudit(context.WithoutCancel(r.Context()), deps, rec, started); err != nil {
					log.Printf("mcproles: audit row lost: %v", err)
				}
			}()
			next.ServeHTTP(capture, r)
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

// writeAudit ports RequirePosition._audit: one row per tools/call, with
// the redacted params, the outcome and the refusal code.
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
	var args map[string]any
	if len(request.Params.Arguments) > 0 {
		dec := json.NewDecoder(bytes.NewReader(request.Params.Arguments))
		dec.UseNumber()
		if err := dec.Decode(&args); err != nil {
			args = map[string]any{}
		}
	}
	if args == nil {
		args = map[string]any{}
	}

	// The identity comes from the wall's session on the context, never
	// from the arguments.
	session, err := mcpserver.CurrentSession(ctx)
	if err != nil {
		return err
	}

	documents := []string{}
	redactedMap, _ := redact(args, &documents, 0).(map[string]any)
	if redactedMap == nil {
		redactedMap = map[string]any{}
	}
	redactedMap["_authenticated_credential_id"] = session.CredentialID
	redacted := any(redactedMap)

	outcome, errorCode, errorMessage := "OK", "", ""
	journalID := stringArg(args, "journal_id")

	var payload struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
		Error *struct {
			Code    int             `json:"code"`
			Message string          `json:"message"`
			Data    json.RawMessage `json:"data"`
		} `json:"error"`
	}
	if len(rec.respBody) > 0 {
		if err := json.Unmarshal(rec.respBody, &payload); err == nil {
			var text string
			var texts []string
			for _, c := range payload.Result.Content {
				if c.Type == "text" {
					texts = append(texts, c.Text)
				}
			}
			text = strings.Join(texts, " ")
			if payload.Result.IsError || payload.Error != nil {
				outcome = "REFUSED"
				if text == "" && payload.Error != nil {
					raw, _ := json.Marshal(payload.Error)
					text = string(raw)
				}
				errorMessage = clipRunes(text, 600)
				if found := refusalCodeRe.FindStringSubmatch(text); found != nil {
					errorCode = found[1]
				} else {
					errorCode = "TOOL_REFUSED"
				}
			} else if text != "" {
				// A success may carry the created journal's ID.
				var structured struct {
					JournalID string `json:"journal_id"`
				}
				if err := json.Unmarshal([]byte(text), &structured); err == nil && structured.JournalID != "" {
					journalID = structured.JournalID
				}
			}
		}
	}

	paramsJSON, err := json.Marshal(redacted)
	if err != nil {
		paramsJSON = []byte("{}")
	}
	docJSON, _ := json.Marshal(documents)
	created := isoOfAudit(deps.now())
	duration := deps.now().Sub(started).Milliseconds()

	entityCode := stringArg(args, "entity_code")
	if entityCode == "" {
		entityCode = mcpserver.DefaultEntity
	}
	tool := request.Params.Name
	if tool == "" {
		tool = "unknown"
	}
	var errCodePtr, errMsgPtr *string
	if errorCode != "" {
		errCodePtr = &errorCode
	}
	if errorMessage != "" {
		errMsgPtr = &errorMessage
	}
	var entityPtr, journalPtr *string
	if entityCode != "" {
		entityPtr = &entityCode
	}
	if journalID != "" {
		journalPtr = &journalID
	}
	durationPtr := duration
	return deps.Store.AppendAudit(ctx, store.AuditRecord{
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
		DurationMs:      &durationPtr,
		CreatedAt:       created,
	})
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
