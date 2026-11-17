package mcpserver

import (
	"bytes"
	"encoding/json"
)

// The tool results are JSON objects whose key order mirrors the reference's
// dict insertion order — the responses are the frozen wire contract, so
// they are emitted with Python-dict ordering instead of Go's sorted maps.
// Obj is a tiny insertion-ordered map: values marshal as-is (money.Money
// and voucher.Snapshot's RawMessage values cross unchanged), lists are
// []any. The golden harness compares canonical JSON (sorted keys), so the
// ordering is a wire-fidelity nicety, not a correctness dependency.
type Obj struct {
	keys []string
	vals map[string]any
}

// NewObj builds one ordered object from alternating key/value pairs.
// Duplicate keys keep the first position and the last value, matching a
// Python dict literal built by repeated assignment.
func NewObj(pairs ...any) *Obj {
	o := &Obj{vals: map[string]any{}}
	for i := 0; i+1 < len(pairs); i += 2 {
		o.Set(pairs[i].(string), pairs[i+1])
	}
	return o
}

// Set appends or overwrites one key.
func (o *Obj) Set(key string, value any) *Obj {
	if _, dup := o.vals[key]; !dup {
		o.keys = append(o.keys, key)
	}
	o.vals[key] = value
	return o
}

// Get reads one key.
func (o *Obj) Get(key string) (any, bool) {
	v, ok := o.vals[key]
	return v, ok
}

// MarshalJSON emits the keys in insertion order, HTML-unescaped.
func (o *Obj) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, k := range o.keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		keyJSON, err := json.Marshal(k)
		if err != nil {
			return nil, err
		}
		buf.Write(keyJSON)
		buf.WriteByte(':')
		valJSON, err := json.Marshal(o.vals[k])
		if err != nil {
			return nil, err
		}
		buf.Write(valJSON)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}
