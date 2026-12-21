package lower_test

import (
	"encoding/json"
	"testing"

	"github.com/strait-dev/cli/internal/api/lower"
)

func lowered(t *testing.T, in string) map[string]any {
	t.Helper()
	out, err := lower.Lower([]byte(in))
	if err != nil {
		t.Fatalf("Lower: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("output is not JSON: %v", err)
	}
	return got
}

func schemaOf(t *testing.T, doc map[string]any, name string) map[string]any {
	t.Helper()
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	got, ok := schemas[name].(map[string]any)
	if !ok {
		t.Fatalf("schema %q missing", name)
	}
	return got
}

func TestLowerRewrites31Constructs(t *testing.T) {
	t.Parallel()
	const in = `{
  "openapi": "3.1.0",
  "components": {"schemas": {
    "A": {
      "type": "object",
      "required": ["$schema", "name"],
      "properties": {
        "$schema": {"type": "string", "format": "uri"},
        "name": {"type": "string", "examples": ["x"]},
        "tags": {"type": ["array", "null"], "items": {"type": "string"}},
        "n": {"type": ["integer", "null"]},
        "anything": {"type": ["", "null"]},
        "ref": {"anyOf": [{"$ref": "#/components/schemas/B"}, {"type": "null"}]},
        "blob": {"type": "string", "contentEncoding": "base64"}
      }
    },
    "B": {"type": "object"}
  }}
}`
	doc := lowered(t, in)
	if doc["openapi"] != "3.0.3" {
		t.Errorf("openapi = %v, want 3.0.3", doc["openapi"])
	}
	a := schemaOf(t, doc, "A")
	props := a["properties"].(map[string]any)
	if _, ok := props["$schema"]; ok {
		t.Error("$schema property was kept")
	}
	if req := a["required"].([]any); len(req) != 1 || req[0] != "name" {
		t.Errorf("required = %v, want [name]", req)
	}
	name := props["name"].(map[string]any)
	if _, ok := name["examples"]; ok {
		t.Error("examples list was kept")
	}
	tags := props["tags"].(map[string]any)
	if tags["type"] != "array" || !isNullable(tags) {
		t.Errorf("tags = %v, want array and nullable", tags)
	}
	n := props["n"].(map[string]any)
	if n["type"] != "integer" || !isNullable(n) {
		t.Errorf("n = %v, want integer and nullable", n)
	}
	anything := props["anything"].(map[string]any)
	if _, ok := anything["type"]; ok || !isNullable(anything) {
		t.Errorf("anything = %v, want no type and nullable", anything)
	}
	ref := props["ref"].(map[string]any)
	if _, ok := ref["anyOf"]; ok || !isNullable(ref) || len(ref["allOf"].([]any)) != 1 {
		t.Errorf("ref = %v, want allOf with the $ref and nullable", ref)
	}
	blob := props["blob"].(map[string]any)
	if blob["format"] != "byte" {
		t.Errorf("blob = %v, want format byte", blob)
	}
	if _, ok := blob["contentEncoding"]; ok {
		t.Error("contentEncoding was kept")
	}
}

func TestLowerKeepsPropertyNamedType(t *testing.T) {
	t.Parallel()
	const in = `{"openapi":"3.1.0","components":{"schemas":{"A":{"type":"object","properties":{"type":{"type":"string"},"examples":{"type":"array","items":{"type":"string"}}}}}}}`
	props := schemaOf(t, lowered(t, in), "A")["properties"].(map[string]any)
	if _, ok := props["type"]; !ok {
		t.Error("property named type was dropped")
	}
	if _, ok := props["examples"]; !ok {
		t.Error("property named examples was dropped")
	}
}

func TestLowerRejectsNonOpenAPI(t *testing.T) {
	t.Parallel()
	for _, in := range []string{`not json`, `{}`, `[]`} {
		if _, err := lower.Lower([]byte(in)); err == nil {
			t.Errorf("Lower(%q) succeeded, want an error", in)
		}
	}
}

// isNullable reports whether a lowered schema is marked nullable.
func isNullable(schema map[string]any) bool {
	v, _ := schema["nullable"].(bool)
	return v
}
