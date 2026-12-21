// Package lower rewrites an OpenAPI 3.1 document into the 3.0 constructs that
// code generators understand. The generated client is built from its output,
// never the other way: the document the CLI embeds and validates against stays
// 3.1.
package lower

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// goNames renames component schemas whose Go type name collides with the type
// the generator makes for an inline enum: the Run.failure_reason enum is
// RunFailureReason, the name of the schema of the failure-reasons analytics.
var goNames = map[string]string{
	"RunFailureReason": "RunFailureReasonCount",
}

const (
	targetVersion = "3.0.3"
	nullType      = "null"
	typeKey       = "type"
)

// Lower returns doc with its 3.1 constructs lowered to 3.0:
//
//   - the version becomes 3.0.3;
//   - "type": ["X", "null"] becomes "type": "X" with "nullable": true, and a type
//     list that names no real type ("" or only null) drops the type, which is
//     "any value";
//   - anyOf/oneOf with a {"type": "null"} member drops the member and sets
//     "nullable": true;
//   - "contentEncoding": "base64" on a string becomes "format": "byte";
//   - "examples" lists on schemas and the "$schema" keyword are dropped;
//   - properties named "$schema" (an annotation of the server's responses that
//     no client sets) are dropped, with their "required" entries;
//   - component schemas named in goNames get an x-go-name, where the name the
//     generator would pick for them is also the name of an inline enum.
func Lower(doc []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(doc))
	dec.UseNumber()
	var root map[string]any
	if err := dec.Decode(&root); err != nil {
		return nil, fmt.Errorf("decode OpenAPI document: %w", err)
	}
	if _, ok := root["openapi"].(string); !ok {
		return nil, errors.New("decode OpenAPI document: no openapi version")
	}
	root["openapi"] = targetVersion
	walk(root, false)
	nameSchemas(root)

	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(root); err != nil {
		return nil, fmt.Errorf("encode lowered document: %w", err)
	}
	return out.Bytes(), nil
}

// walk lowers node in place. inProperties is true when node is the "properties"
// map of a schema, whose keys are property names, not keywords.
func walk(node any, inProperties bool) {
	switch v := node.(type) {
	case map[string]any:
		if inProperties {
			delete(v, "$schema")
			for _, child := range v {
				walk(child, false)
			}
			return
		}
		lowerSchemaKeywords(v)
		for key, child := range v {
			walk(child, key == "properties")
		}
	case []any:
		for _, child := range v {
			walk(child, false)
		}
	}
}

func lowerSchemaKeywords(m map[string]any) {
	delete(m, "$schema")
	if _, isList := m["examples"].([]any); isList {
		delete(m, "examples")
	}
	if list, ok := m[typeKey].([]any); ok {
		lowerTypeList(m, list)
	}
	for _, key := range []string{"anyOf", "oneOf"} {
		if list, ok := m[key].([]any); ok {
			lowerNullMember(m, key, list)
		}
	}
	if enc, ok := m["contentEncoding"].(string); ok {
		delete(m, "contentEncoding")
		if enc == "base64" && m[typeKey] == "string" {
			m["format"] = "byte"
		}
	}
	if props, ok := m["properties"].(map[string]any); ok {
		if _, had := props["$schema"]; had {
			dropRequired(m, "$schema")
		}
	}
}

func lowerTypeList(m map[string]any, list []any) {
	var kept []any
	nullable := false
	for _, item := range list {
		s, _ := item.(string)
		switch s {
		case nullType:
			nullable = true
		case "":
		default:
			kept = append(kept, item)
		}
	}
	if nullable {
		m["nullable"] = true
	}
	if len(kept) == 1 {
		m[typeKey] = kept[0]
		return
	}
	delete(m, typeKey)
}

func lowerNullMember(m map[string]any, key string, list []any) {
	kept := make([]any, 0, len(list))
	nullable := false
	for _, item := range list {
		if member, ok := item.(map[string]any); ok && member[typeKey] == nullType && len(member) == 1 {
			nullable = true
			continue
		}
		kept = append(kept, item)
	}
	if !nullable {
		return
	}
	m["nullable"] = true
	switch len(kept) {
	case 0:
		delete(m, key)
	case 1:
		// A $ref beside other keywords is ignored in 3.0, so the single member moves into allOf.
		delete(m, key)
		m["allOf"] = kept
	default:
		m[key] = kept
	}
}

func dropRequired(m map[string]any, name string) {
	list, ok := m["required"].([]any)
	if !ok {
		return
	}
	list = slices.DeleteFunc(list, func(item any) bool { return item == name })
	if len(list) == 0 {
		delete(m, "required")
		return
	}
	m["required"] = list
}

func nameSchemas(root map[string]any) {
	components, _ := root["components"].(map[string]any)
	schemas, _ := components["schemas"].(map[string]any)
	for name, goName := range goNames {
		if schema, ok := schemas[name].(map[string]any); ok {
			schema["x-go-name"] = goName
		}
	}
}
