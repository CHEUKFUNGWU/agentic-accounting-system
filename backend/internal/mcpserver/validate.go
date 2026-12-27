package mcpserver

// Argument validation against the served input schemas (REQ-0035 review
// P2-21). The tools read arguments leniently (argString turns a wrong type
// into the default), so "entity_code": 123 silently became AU-OPC-01 and a
// missing required argument ran as "". FastMCP validated every call against
// the same schema before the tool ran; ValidateArgs restores that: a
// required argument must be present and not null, and a present argument
// must have the schema's type. Unknown arguments are ignored, as FastMCP
// ignored them.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// CodeInvalidArguments refuses a call whose arguments break the schema.
const CodeInvalidArguments = "INVALID_ARGUMENTS"

type schemaNode struct {
	Type                 string          `json:"type"`
	AnyOf                []schemaNode    `json:"anyOf"`
	Items                *schemaNode     `json:"items"`
	AdditionalProperties json.RawMessage `json:"additionalProperties"`
}

type inputSchema struct {
	Properties map[string]schemaNode `json:"properties"`
	Required   []string              `json:"required"`
}

// ValidateArgs checks one call's arguments against the tool's schema. A
// tool with no recorded schema is not checked.
func ValidateArgs(tool string, args map[string]json.RawMessage) error {
	spec, ok := toolSpecs[tool]
	if !ok || spec.InputSchema == "" {
		return nil
	}
	var schema inputSchema
	if err := json.Unmarshal([]byte(spec.InputSchema), &schema); err != nil {
		return fmt.Errorf("mcpserver: %s input schema: %w", tool, err)
	}
	var problems []string
	for _, name := range schema.Required {
		raw, present := args[name]
		if !present || isNull(raw) {
			problems = append(problems, name+": required")
		}
	}
	for name, node := range schema.Properties {
		raw, present := args[name]
		if !present {
			continue
		}
		if msg := node.check(raw); msg != "" {
			problems = append(problems, name+": "+msg)
		}
	}
	if len(problems) == 0 {
		return nil
	}
	sort.Strings(problems)
	return toolerrf(CodeInvalidArguments, "%s", strings.Join(problems, "; "))
}

func isNull(raw json.RawMessage) bool {
	t := bytes.TrimSpace(raw)
	return len(t) == 0 || string(t) == "null"
}

// check returns "" when raw fits the node, or what is wrong.
func (n schemaNode) check(raw json.RawMessage) string {
	if len(n.AnyOf) > 0 {
		for _, alt := range n.AnyOf {
			if alt.check(raw) == "" {
				return ""
			}
		}
		names := make([]string, 0, len(n.AnyOf))
		for _, alt := range n.AnyOf {
			names = append(names, alt.Type)
		}
		return "must be " + strings.Join(names, " or ")
	}
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return "is not JSON"
	}
	switch n.Type {
	case "":
		return ""
	case "null":
		if v == nil {
			return ""
		}
	case "string":
		if _, ok := v.(string); ok {
			return ""
		}
	case "integer":
		if num, ok := v.(json.Number); ok {
			if _, err := num.Int64(); err == nil {
				return ""
			}
		}
	case "number":
		if _, ok := v.(json.Number); ok {
			return ""
		}
	case "boolean":
		if _, ok := v.(bool); ok {
			return ""
		}
	case "array":
		if _, ok := v.([]any); !ok {
			break
		}
		if n.Items != nil {
			var elems []json.RawMessage
			_ = json.Unmarshal(raw, &elems)
			for i, e := range elems {
				if msg := n.Items.check(e); msg != "" {
					return fmt.Sprintf("item %d %s", i, msg)
				}
			}
		}
		return ""
	case "object":
		if _, ok := v.(map[string]any); !ok {
			break
		}
		var sub schemaNode
		if len(n.AdditionalProperties) > 0 && json.Unmarshal(n.AdditionalProperties, &sub) == nil && sub.Type != "" {
			var fields map[string]json.RawMessage
			_ = json.Unmarshal(raw, &fields)
			for k, f := range fields {
				if msg := sub.check(f); msg != "" {
					return fmt.Sprintf("field %q %s", k, msg)
				}
			}
		}
		return ""
	default:
		return ""
	}
	return "must be " + n.Type
}
