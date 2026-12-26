package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/app"
)

func (s *Server) monolith() *app.MonolithService {
	return &app.MonolithService{Store: s.deps.Store, Now: s.deps.now, NewID: s.deps.newID}
}

func (s *Server) handleMonolithWorkspace(w http.ResponseWriter, r *http.Request) {
	state, _, err := s.monolith().LoadWithRevision(r.Context())
	if err != nil {
		internalServerError(w)
		return
	}
	writeJSON(w, http.StatusOK, workspaceFor(principalFromContext(r.Context()), state))
}

// workspaceFor is the workspace a principal may see. A position without
// read_all_accounts (the payables accountant) sees the payables subledger and
// the revision it needs to send a command, never the ledger.
func workspaceFor(p *Principal, state map[string]any) map[string]any {
	if p == nil || p.Position.ReadAllAccounts {
		return state
	}
	out := map[string]any{}
	for _, key := range []string{"revision", "period", "isPeriodLocked", "payables"} {
		if v, ok := state[key]; ok {
			out[key] = v
		}
	}
	return out
}

func (s *Server) handleMonolithTrialBalance(w http.ResponseWriter, r *http.Request) {
	out, err := s.monolith().TrialBalance(r.Context())
	if err != nil {
		internalServerError(w)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

var uuidRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func validateUUIDField(value any) *apiError {
	str, ok := value.(string)
	if !ok {
		return errValidation([]any{validationEntry([]any{"body", "commandId"}, "Input should be a valid UUID", "uuid_parsing", value, nil)})
	}
	if uuidRe.MatchString(str) {
		return nil
	}
	// Pydantic's uuid_parsing detail names the first invalid character.
	bad := "invalid UUID format"
	found := false
	for i := 0; i < len(str); i++ {
		c := str[i]
		if c == '-' && (i == 8 || i == 13 || i == 18 || i == 23) {
			continue
		}
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			bad = fmt.Sprintf("invalid character: found `%c` at %d", c, i)
			found = true
			break
		}
	}
	if !found && len(str) != 36 {
		bad = "invalid UUID format"
	}
	msg := "Input should be a valid UUID"
	if bad != "invalid UUID format" {
		msg += ", " + bad
	}
	return errValidation([]any{validationEntry([]any{"body", "commandId"}, msg, "uuid_parsing", str, map[string]any{"error": bad})})
}

func (s *Server) handleMonolithCommand(w http.ResponseWriter, r *http.Request) {
	body, raw, ae := decodeJSONObject(w, r)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	var details []any
	// field order of CommandRequest
	actionVal, hasAction := body["action"]
	if !hasAction {
		details = append(details, validationEntry([]any{"body", "action"}, "Field required", "missing", body, nil))
	} else if str, ok := actionVal.(string); !ok {
		details = append(details, validationEntry([]any{"body", "action"}, "Input should be a valid string", "string_type", actionVal, nil))
	} else if len([]rune(str)) < 1 {
		details = append(details, validationEntry([]any{"body", "action"}, "String should have at least 1 character", "string_too_short", str, map[string]any{"min_length": 1}))
	} else if len([]rune(str)) > 64 {
		details = append(details, validationEntry([]any{"body", "action"}, "String should have at most 64 characters", "string_too_long", str, map[string]any{"max_length": 64}))
	}
	payload := map[string]any{}
	if v, ok := body["payload"]; ok {
		m, ok := v.(map[string]any)
		if !ok {
			details = append(details, validationEntry([]any{"body", "payload"}, "Input should be a valid dictionary", "dict_type", v, nil))
		} else {
			payload = m
		}
	}
	revVal, hasRev := body["revision"]
	var revision int64
	if !hasRev {
		details = append(details, validationEntry([]any{"body", "revision"}, "Field required", "missing", body, nil))
	} else {
		n, ok := revVal.(json.Number)
		if !ok {
			details = append(details, validationEntry([]any{"body", "revision"}, "Input should be a valid integer", "int_type", revVal, nil))
		} else if i, err := n.Int64(); err != nil {
			details = append(details, validationEntry([]any{"body", "revision"}, "Input should be a valid integer", "int_parsing", revVal, nil))
		} else if i < 0 {
			details = append(details, validationEntry([]any{"body", "revision"}, "Input should be greater than or equal to 0", "greater_than_equal", n, map[string]any{"ge": 0}))
		} else {
			revision = i
		}
	}
	cmdVal, hasCmd := body["commandId"]
	if !hasCmd {
		details = append(details, validationEntry([]any{"body", "commandId"}, "Field required", "missing", body, nil))
	} else if ae := validateUUIDField(cmdVal); ae != nil {
		if list, ok := ae.detail.([]any); ok {
			details = append(details, list...)
		}
	}
	for key := range raw {
		if key != "action" && key != "payload" && key != "revision" && key != "commandId" {
			details = append(details, validationEntry([]any{"body", key}, "Extra inputs are not permitted", "extra_forbidden", body[key], nil))
		}
	}
	if len(details) > 0 {
		writeAPIError(w, errValidation(details))
		return
	}
	action, _ := actionVal.(string)
	commandID, _ := cmdVal.(string)
	p := principalFromContext(r.Context())
	actor := app.WorkspaceActor{
		PrincipalKey: p.Row.PrincipalKey, Position: p.Position,
		IsHuman: p.Row.IsHuman, CredentialID: p.Credential,
	}
	state, err := s.monolith().Execute(r.Context(), actor, action, payload, revision, commandID)
	if err != nil {
		if we, ok := err.(*app.WorkspaceError); ok {
			writeDetail(w, we.Status, we.Message)
			return
		}
		internalServerError(w)
		return
	}
	writeJSON(w, http.StatusOK, workspaceFor(p, state))
}
