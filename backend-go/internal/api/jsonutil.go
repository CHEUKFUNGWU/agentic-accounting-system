package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
)

// maxJSONBodyBytes caps every REST JSON body (P6-CX-03, owner decision of
// 2026-12-24). Multipart uploads read their own path; the MCP surface keeps
// its separate 64 MiB cap.
const maxJSONBodyBytes = 1 << 20

// readJSONBody reads a JSON request body up to maxJSONBodyBytes and answers
// 413 past it.
func readJSONBody(w http.ResponseWriter, r *http.Request) ([]byte, *apiError) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return nil, errDetail(http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE: request body exceeds 1 MiB.")
		}
		return nil, errDetail(http.StatusBadRequest, err.Error())
	}
	return body, nil
}

func validationEntry(loc []any, msg, typ string, input any, ctx map[string]any) map[string]any {
	m := map[string]any{"loc": loc, "msg": msg, "type": typ, "input": input}
	if ctx != nil {
		m["ctx"] = ctx
	}
	return m
}

// decodeJSONObject mirrors FastAPI/Pydantic's body object parsing closely
// enough for the frozen contract: empty body, invalid JSON and non-object
// values map to the same 422 detail shapes.
func decodeJSONObject(w http.ResponseWriter, r *http.Request) (map[string]any, map[string]json.RawMessage, *apiError) {
	body, ae := readJSONBody(w, r)
	if ae != nil {
		return nil, nil, ae
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, nil, errValidation([]any{validationEntry([]any{"body"}, "Field required", "missing", nil, nil)})
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, nil, errValidation([]any{validationEntry([]any{"body", 1}, "JSON decode error", "json_invalid", map[string]any{}, map[string]any{"error": "Expecting property name enclosed in double quotes"})})
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, nil, errValidation([]any{validationEntry([]any{"body"}, "Input should be a valid dictionary or object to extract fields from", "model_attributes_type", v, nil)})
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, nil, errValidation([]any{validationEntry([]any{"body"}, "Input should be a valid dictionary or object to extract fields from", "model_attributes_type", nil, nil)})
	}
	return obj, raw, nil
}

func decodeOptionalJSONObject(w http.ResponseWriter, r *http.Request) (map[string]any, map[string]json.RawMessage, *apiError) {
	body, ae := readJSONBody(w, r)
	if ae != nil {
		return nil, nil, ae
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return map[string]any{}, map[string]json.RawMessage{}, nil
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, nil, errValidation([]any{validationEntry([]any{"body", 1}, "JSON decode error", "json_invalid", map[string]any{}, map[string]any{"error": "Expecting property name enclosed in double quotes"})})
	}
	if raw == nil {
		return nil, nil, errValidation([]any{validationEntry([]any{"body"}, "Input should be a valid dictionary or object to extract fields from", "model_attributes_type", nil, nil)})
	}
	out := map[string]any{}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	_ = dec.Decode(&out)
	return out, raw, nil
}

func asStringValue(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok
}

var errNoBody = errors.New("no body")

// requiredQuery reads a required FastAPI query parameter: absence is a
// Pydantic "query" missing validation error; a present empty string is
// accepted (the reference declares the parameter as plain str).
func requiredQuery(w http.ResponseWriter, r *http.Request, key string) (string, bool) {
	values, present := r.URL.Query()[key]
	if !present || len(values) == 0 {
		writeAPIError(w, errValidation([]any{validationEntry([]any{"query", key}, "Field required", "missing", nil, nil)}))
		return "", false
	}
	return values[0], true
}
