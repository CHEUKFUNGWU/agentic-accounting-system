package apitest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// canonicalJSON renders a JSON-shaped value as deterministic bytes: object
// keys sorted, no HTML escaping, and every number as an exact decimal — 100,
// 100.0 and 1e2 are one value, so a Go handler may emit either form of a
// number the reference emitted as a Python float. No number is ever read as
// float64: tokens are parsed as decimals (canonicalNumber).
//
// internal/fixture's canonical form is the same except that it keeps number
// tokens verbatim; that function is not exported, and the REST contract has
// 498 integral floats whose token form is a Python int/float typing artefact.
func canonicalJSON(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	tree, err := decodeUseNumber(raw)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := appendCanonical(&buf, tree); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func decodeUseNumber(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var tree any
	if err := dec.Decode(&tree); err != nil {
		return nil, err
	}
	return tree, nil
}

func appendCanonical(buf *bytes.Buffer, v any) error {
	switch x := v.(type) {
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
			if err := appendCanonical(buf, x[k]); err != nil {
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
			if err := appendCanonical(buf, item); err != nil {
				return err
			}
		}
		buf.WriteByte(']')
	case json.Number:
		s, err := canonicalNumber(string(x))
		if err != nil {
			return err
		}
		buf.WriteString(s)
	case string:
		appendJSONString(buf, x)
	case bool:
		buf.WriteString(strconv.FormatBool(x))
	case nil:
		buf.WriteString("null")
	default:
		return fmt.Errorf("apitest: not a JSON value: %T", v)
	}
	return nil
}

// appendJSONString writes a JSON string without HTML escaping and without
// turning U+2028/U+2029 into escapes (encoding/json always escapes those two).
func appendJSONString(buf *bytes.Buffer, s string) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		panic(err)
	}
	buf.Write(bytes.TrimSuffix(b.Bytes(), []byte("\n")))
}

// canonicalNumber is the exact decimal form of a JSON number token: leading
// zeros dropped, exponent applied, trailing fractional zeros dropped, "-0" is
// "0". It reads the token as text; nothing is converted to a float.
func canonicalNumber(tok string) (string, error) {
	s := tok
	neg := false
	if strings.HasPrefix(s, "-") {
		neg, s = true, s[1:]
	}
	exp := 0
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		e, err := strconv.Atoi(s[i+1:])
		if err != nil {
			return "", fmt.Errorf("apitest: bad number %q", tok)
		}
		exp, s = e, s[:i]
	}
	intPart, fracPart := s, ""
	if i := strings.Index(s, "."); i >= 0 {
		intPart, fracPart = s[:i], s[i+1:]
	}
	digits := intPart + fracPart
	if digits == "" {
		return "", fmt.Errorf("apitest: bad number %q", tok)
	}
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return "", fmt.Errorf("apitest: bad number %q", tok)
		}
	}
	// value = digits * 10^(point - len(digits))
	point := len(intPart) + exp
	var out string
	switch {
	case point <= 0:
		out = "0." + strings.Repeat("0", -point) + digits
	case point >= len(digits):
		out = digits + strings.Repeat("0", point-len(digits))
	default:
		out = digits[:point] + "." + digits[point:]
	}
	if i := strings.Index(out, "."); i >= 0 {
		out = strings.TrimRight(out, "0")
		out = strings.TrimSuffix(out, ".")
	}
	intLen := strings.Index(out, ".")
	if intLen < 0 {
		intLen = len(out)
	}
	trimmed := strings.TrimLeft(out[:intLen], "0")
	if trimmed == "" {
		trimmed = "0"
	}
	out = trimmed + out[intLen:]
	if neg && out != "0" {
		out = "-" + out
	}
	return out, nil
}

// divergence is one entry of fixtures/divergences.yaml (same shape as
// internal/fixture's, which is unexported).
type divergence struct {
	Finding  string `yaml:"finding"`
	Module   string `yaml:"module"`
	Scenario string `yaml:"scenario"`
	Test     string `yaml:"test"`
	Reason   string `yaml:"reason"`
}

// lookupDivergence finds the entry registered for exactly this module and
// scenario.
func lookupDivergence(root, module, scenario string) (divergence, bool, error) {
	divs, err := loadDivergences(root)
	if err != nil {
		return divergence{}, false, err
	}
	for _, d := range divs {
		if d.Module == module && d.Scenario == scenario {
			return d, true, nil
		}
	}
	return divergence{}, false, nil
}

// findingDivergence finds the entry registered for a finding under any
// module — the registry is bounded to one entry per finding, so a finding
// already registered elsewhere cannot take a second entry for its REST
// scenario.
func findingDivergence(root, finding string) (divergence, bool, error) {
	if finding == "" {
		return divergence{}, false, nil
	}
	divs, err := loadDivergences(root)
	if err != nil {
		return divergence{}, false, err
	}
	for _, d := range divs {
		if d.Finding == finding {
			return d, true, nil
		}
	}
	return divergence{}, false, nil
}

func loadDivergences(root string) ([]divergence, error) {
	raw, err := os.ReadFile(filepath.Join(root, "fixtures", "divergences.yaml"))
	if err != nil {
		return nil, err
	}
	var doc struct {
		Entries []divergence `yaml:"entries"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	return doc.Entries, nil
}
