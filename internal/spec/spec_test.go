package spec_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/strait-dev/cli/internal/spec"
)

const miniDoc = `{
  "openapi": "3.1.0",
  "paths": {
    "/v2/widgets/{widget_id}": {
      "put": {
        "operationId": "put-widget",
        "summary": "Put a widget",
        "parameters": [{"name": "widget_id", "in": "path", "required": true, "schema": {"type": "string"}}],
        "requestBody": {"required": true, "content": {"application/json": {"schema": {"$ref": "#/components/schemas/Widget"}}}},
        "responses": {
          "200": {"description": "OK", "content": {"application/json": {"schema": {"$ref": "#/components/schemas/Widget"}}}},
          "default": {"description": "Error"}
        },
        "x-strait-permission": {"any": ["widgets:write", "widgets:admin"], "or": "an owner"}
      }
    },
    "/v2/widgets": {
      "get": {
        "operationId": "list-widgets",
        "parameters": [
          {"name": "limit", "in": "query", "schema": {"type": "integer"}},
          {"name": "kinds", "in": "query", "schema": {"type": ["array", "null"], "items": {"type": "string", "enum": ["a", "b"]}}}
        ],
        "responses": {"200": {"description": "OK"}},
        "x-strait-permission": {"none": "Anyone may ask."}
      }
    }
  },
  "components": {"schemas": {
    "Widget": {
      "type": "object",
      "additionalProperties": false,
      "required": ["name"],
      "properties": {
        "name": {"type": "string", "minLength": 2},
        "parts": {"type": "array", "items": {"$ref": "#/components/schemas/Part"}},
        "child": {"$ref": "#/components/schemas/Widget"}
      }
    },
    "Part": {
      "type": "object",
      "additionalProperties": false,
      "required": ["size"],
      "properties": {"size": {"type": "integer", "minimum": 1}}
    }
  }}
}`

func mini(t *testing.T) *spec.Spec {
	t.Helper()
	s, err := spec.Parse([]byte(miniDoc))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return s
}

func TestEmbeddedFileListsEveryOperation(t *testing.T) {
	t.Parallel()
	ops, err := spec.Operations()
	if err != nil {
		t.Fatalf("Operations: %v", err)
	}
	const want = 340 // 334, sync-endpoint since strait 81a7f7b31, get-run-journal and download-run-value since 8effdd6d2, the worker signing secret routes since 2f6239e89
	if len(ops) != want {
		t.Errorf("Operations() = %d operations, want %d", len(ops), want)
	}
	seen := map[string]bool{}
	for _, op := range ops {
		if op.ID == "" || op.Method == "" || op.Path == "" || op.Permission == "" {
			t.Errorf("operation %+v lacks an id, method, path or permission", op)
		}
		if seen[op.ID] {
			t.Errorf("operation id %q listed twice", op.ID)
		}
		seen[op.ID] = true
	}
	for _, id := range []string{"get-me", "create-device-code", "trigger-job", "send-event"} {
		if !seen[id] {
			t.Errorf("operation %q is missing from the embedded file", id)
		}
	}
}

func TestDescribeResolvesSchemas(t *testing.T) {
	t.Parallel()
	op, err := spec.Describe("create-environment")
	if err != nil {
		t.Fatalf("Describe: %v", err)
	}
	if op.Method != http.MethodPost || op.Path != "/v2/environments" || !op.HasBody || !op.BodyRequired {
		t.Errorf("operation = %+v, want a POST /v2/environments with a required body", op)
	}
	var schema struct {
		Required   []string          `json:"required"`
		Properties map[string]any    `json:"properties"`
		Extra      map[string]string `json:"$defs"`
	}
	if err := json.Unmarshal(op.RequestSchema, &schema); err != nil {
		t.Fatalf("request schema is not JSON: %v", err)
	}
	if _, ok := schema.Properties["slug"]; !ok || len(schema.Required) == 0 {
		t.Errorf("request schema = %s, want properties and required fields", op.RequestSchema)
	}
	if strings.Contains(string(op.RequestSchema), "#/components/") {
		t.Errorf("request schema still refers to components: %s", op.RequestSchema)
	}
	statuses := make([]string, 0, len(op.Responses))
	for _, r := range op.Responses {
		statuses = append(statuses, r.Status)
	}
	if !strings.Contains(strings.Join(statuses, ","), "201") {
		t.Errorf("responses = %v, want a 201", statuses)
	}
}

func TestDescribeKeepsCyclesFinite(t *testing.T) {
	t.Parallel()
	op, err := mini(t).Describe("put-widget")
	if err != nil {
		t.Fatalf("Describe: %v", err)
	}
	if !json.Valid(op.RequestSchema) {
		t.Fatalf("request schema is not JSON: %s", op.RequestSchema)
	}
	if !strings.Contains(string(op.RequestSchema), `"$ref":"#/$defs/Widget"`) {
		t.Errorf("a self-referencing schema should keep a $ref into $defs: %s", op.RequestSchema)
	}
	if op.Permission != "any of widgets:write, widgets:admin (or an owner)" {
		t.Errorf("permission = %q", op.Permission)
	}
}

func TestParametersCarryTypeAndEnum(t *testing.T) {
	t.Parallel()
	op, err := mini(t).Describe("list-widgets")
	if err != nil {
		t.Fatalf("Describe: %v", err)
	}
	if op.Permission != "none" || len(op.Parameters) != 2 {
		t.Fatalf("operation = %+v", op)
	}
	kinds := op.Parameters[1]
	if kinds.Name != "kinds" || kinds.Type != "string" || !kinds.Array || len(kinds.Enum) != 2 {
		t.Errorf("kinds = %+v, want an array of string with 2 enum values", kinds)
	}
}

func TestDescribeUnknownOperationSuggests(t *testing.T) {
	t.Parallel()
	_, err := spec.Describe("trigger-jo")
	if !errors.Is(err, spec.ErrUnknownOperation) {
		t.Fatalf("err = %v, want ErrUnknownOperation", err)
	}
	_, err = spec.Describe("job")
	if err == nil || !strings.Contains(err.Error(), "did you mean") || !strings.Contains(err.Error(), "strait api list") {
		t.Errorf("err = %v, want a suggestion and the list command", err)
	}
}

func TestValidateNamesTheFailingField(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		id        string
		body      string
		wantField string
		wantOK    bool
	}{
		{"valid", "create-environment", `{"name":"a","slug":"b"}`, "", true},
		{"missing required", "create-environment", `{"name":"a"}`, "slug", false},
		{"unknown field", "create-environment", `{"name":"a","slug":"b","bogus":1}`, "bogus", false},
		{"wrong type", "create-environment", `{"name":1,"slug":"b"}`, "name", false},
		{"not an object", "create-environment", `[1]`, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := spec.Validate(tc.id, []byte(tc.body))
			if tc.wantOK {
				if err != nil {
					t.Fatalf("Validate = %v, want nil", err)
				}
				return
			}
			var verr *spec.ValidationError
			if !errors.As(err, &verr) {
				t.Fatalf("Validate = %v, want a *ValidationError", err)
			}
			if verr.Field != tc.wantField || verr.Operation != tc.id || verr.Message == "" {
				t.Errorf("error = %+v, want field %q", verr, tc.wantField)
			}
		})
	}
}

func TestValidateNestedFieldPath(t *testing.T) {
	t.Parallel()
	s := mini(t)
	cases := []struct {
		body, field string
	}{
		{`{"name":"ok","parts":[{"size":1},{"size":0}]}`, "parts.1.size"},
		{`{"name":"ok","parts":[{"size":1},{}]}`, "parts.1.size"},
		{`{"name":"ok","child":{"name":"x"}}`, "child.name"},
		{`{"name":"ok","child":{"name":"ok","extra":true}}`, "child.extra"},
	}
	for _, tc := range cases {
		err := s.Validate("put-widget", []byte(tc.body))
		var verr *spec.ValidationError
		if !errors.As(err, &verr) || verr.Field != tc.field {
			t.Errorf("Validate(%s) = %v, want field %q", tc.body, err, tc.field)
		}
	}
	if err := s.Validate("put-widget", []byte(`{"name":"ok","parts":[{"size":3}],"child":{"name":"kid"}}`)); err != nil {
		t.Errorf("a valid nested body failed: %v", err)
	}
}

func TestValidateRefusesBadInput(t *testing.T) {
	t.Parallel()
	if err := spec.Validate("get-me", []byte(`{}`)); err == nil || !strings.Contains(err.Error(), "no request body") {
		t.Errorf("an operation without a body: err = %v", err)
	}
	if err := spec.Validate("nope", []byte(`{}`)); !errors.Is(err, spec.ErrUnknownOperation) {
		t.Errorf("unknown operation: err = %v", err)
	}
	var verr *spec.ValidationError
	if err := spec.Validate("create-environment", []byte(`{"name":`)); !errors.As(err, &verr) || !strings.Contains(verr.Message, "not valid JSON") {
		t.Errorf("broken JSON: err = %v", err)
	}
}

func TestEveryBodySchemaCompiles(t *testing.T) {
	t.Parallel()
	s, err := spec.Embedded()
	if err != nil {
		t.Fatalf("Embedded: %v", err)
	}
	checked := 0
	for _, op := range s.Operations() {
		if !op.HasBody || op.BodyMedia != "application/json" {
			continue
		}
		checked++
		err := s.Validate(op.ID, []byte(`{}`))
		var verr *spec.ValidationError
		if err != nil && !errors.As(err, &verr) {
			t.Errorf("%s: schema does not compile or run: %v", op.ID, err)
		}
		described, err := s.Describe(op.ID)
		if err != nil || !json.Valid(described.RequestSchema) {
			t.Errorf("%s: Describe = %v, schema %.80s", op.ID, err, described.RequestSchema)
		}
	}
	if checked < 100 {
		t.Errorf("checked %d operations with a body, want over 100", checked)
	}
}

func TestFetchLoadsANewerFile(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != spec.ReferencePath {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(miniDoc))
	}))
	defer srv.Close()
	s, err := spec.Fetch(context.Background(), srv.Client(), srv.URL+"/")
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if got := len(s.Operations()); got != 2 {
		t.Errorf("operations = %d, want 2", got)
	}
}

func TestFetchErrors(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "nope", http.StatusNotFound)
	}))
	defer srv.Close()
	if _, err := spec.Fetch(context.Background(), srv.Client(), srv.URL); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("a 404: err = %v", err)
	}
	if _, err := spec.Fetch(context.Background(), nil, "not a url"); err == nil {
		t.Error("a bad URL: want an error")
	}
	if _, err := spec.Parse([]byte(`{"openapi":"2.0"}`)); err == nil {
		t.Error("a Swagger 2 file: want an error")
	}
}
