package apitest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// object is a JSON object that remembers its key order. Request bodies are
// sent with the recorded order, exactly as the generator's HTTP client sent
// them (compact separators, UTF-8 kept, no HTML escaping).
type object struct {
	keys []string
	vals map[string]any
}

func newObject() *object { return &object{vals: map[string]any{}} }

func (o *object) set(key string, v any) {
	if _, exists := o.vals[key]; !exists {
		o.keys = append(o.keys, key)
	}
	o.vals[key] = v
}

func (o *object) get(key string) (any, bool) {
	v, ok := o.vals[key]
	return v, ok
}

// MarshalJSON writes the object compactly in recorded key order.
func (o *object) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	if err := appendCompact(&buf, o); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// decodeOrdered parses JSON into a tree of *object, []any, string, bool, nil
// and json.Number. Numbers stay tokens; nothing becomes a float.
func decodeOrdered(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	v, err := decodeOrderedValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		if err == nil {
			err = fmt.Errorf("unexpected trailing data")
		}
		return nil, err
	}
	return v, nil
}

func decodeOrderedValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			o := newObject()
			for dec.More() {
				keyTok, err := dec.Token()
				if err != nil {
					return nil, err
				}
				key, ok := keyTok.(string)
				if !ok {
					return nil, fmt.Errorf("object key is not a string")
				}
				val, err := decodeOrderedValue(dec)
				if err != nil {
					return nil, err
				}
				o.set(key, val)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return o, nil
		case '[':
			arr := []any{}
			for dec.More() {
				val, err := decodeOrderedValue(dec)
				if err != nil {
					return nil, err
				}
				arr = append(arr, val)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return arr, nil
		}
		return nil, fmt.Errorf("unexpected delimiter %v", t)
	default:
		return t, nil
	}
}

// appendCompact writes a JSON-shaped value compactly: *object in its key
// order, map[string]any with sorted keys, an empty or nil slice as [].
func appendCompact(buf *bytes.Buffer, v any) error {
	switch x := v.(type) {
	case *object:
		buf.WriteByte('{')
		for i, k := range x.keys {
			if i > 0 {
				buf.WriteByte(',')
			}
			appendJSONString(buf, k)
			buf.WriteByte(':')
			if err := appendCompact(buf, x.vals[k]); err != nil {
				return err
			}
		}
		buf.WriteByte('}')
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		buf.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				buf.WriteByte(',')
			}
			appendJSONString(buf, k)
			buf.WriteByte(':')
			if err := appendCompact(buf, x[k]); err != nil {
				return err
			}
		}
		buf.WriteByte('}')
	case []any:
		buf.WriteByte('[')
		for i, item := range x {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := appendCompact(buf, item); err != nil {
				return err
			}
		}
		buf.WriteByte(']')
	case json.Number:
		if !json.Valid([]byte(x)) {
			return fmt.Errorf("apitest: invalid number token %q", string(x))
		}
		buf.WriteString(string(x))
	case string:
		appendJSONString(buf, x)
	case bool:
		buf.WriteString(strconv.FormatBool(x))
	case nil:
		buf.WriteString("null")
	case int:
		buf.WriteString(strconv.Itoa(x))
	default:
		return fmt.Errorf("apitest: not a JSON value: %T", v)
	}
	return nil
}

// compactJSON writes v as compact JSON bytes (see appendCompact).
func compactJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	if err := appendCompact(&buf, v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

var placeholderRe = regexp.MustCompile(`\{([A-Za-z0-9_]+)\}`)

// wholePlaceholder reports whether s is exactly one {var} placeholder.
func wholePlaceholder(s string) (string, bool) {
	m := placeholderRe.FindStringSubmatch(s)
	if m == nil || m[0] != s {
		return "", false
	}
	return m[1], true
}

// hasPlaceholder reports whether s contains a {var} placeholder.
func hasPlaceholder(s string) bool {
	return placeholderRe.MatchString(s)
}

// getPath walks a dotted JSON path ("voucher.journal_id", "payables.0.id")
// through decoded response values.
func getPath(v any, path string) (any, bool) {
	cur := v
	for _, part := range strings.Split(path, ".") {
		switch node := cur.(type) {
		case map[string]any:
			child, ok := node[part]
			if !ok {
				return nil, false
			}
			cur = child
		case []any:
			idx, err := strconv.Atoi(part)
			if err != nil || idx < 0 || idx >= len(node) {
				return nil, false
			}
			cur = node[idx]
		default:
			return nil, false
		}
	}
	return cur, true
}
