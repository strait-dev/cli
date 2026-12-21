// Package spec reads the OpenAPI 3.1 file of the Strait server: the copy
// embedded in the binary, or a newer one fetched from the server. It lists the
// operations, describes one with its schemas resolved, and checks a request
// body against the schema of an operation. It needs no network unless Fetch is
// called.
package spec

import (
	"bytes"
	"context"
	_ "embed" // The OpenAPI file is part of the binary.
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

//go:embed openapi.json
var embedded []byte

const (
	// ReferencePath is where the server serves its own OpenAPI file.
	ReferencePath = "/reference/openapi.json"

	maxFetchBytes = 32 << 20
	jsonMedia     = "application/json"
	schemaRefBase = "#/components/schemas/"
	defsRefBase   = "#/$defs/"
)

var methods = []string{"get", "post", "put", "patch", "delete"}

// ErrUnknownOperation is returned, wrapped, when an operation id is not in the file.
var ErrUnknownOperation = errors.New("unknown operation")

// Parameter is one path, query or header parameter of an operation.
type Parameter struct {
	Name        string   `json:"name"`
	In          string   `json:"in"`
	Required    bool     `json:"required"`
	Type        string   `json:"type,omitempty"`
	Array       bool     `json:"array,omitempty"`
	Enum        []string `json:"enum,omitempty"`
	Description string   `json:"description,omitempty"`
}

// Response is one documented answer of an operation.
type Response struct {
	Status      string          `json:"status"`
	Description string          `json:"description,omitempty"`
	Schema      json.RawMessage `json:"schema,omitempty"`
}

// Operation is one operation of the API. Operations() fills everything but
// RequestSchema and Responses; Describe fills those too.
type Operation struct {
	ID          string      `json:"id"`
	Method      string      `json:"method"`
	Path        string      `json:"path"`
	Summary     string      `json:"summary,omitempty"`
	Description string      `json:"description,omitempty"`
	Tags        []string    `json:"tags,omitempty"`
	Permission  string      `json:"permission"`
	Parameters  []Parameter `json:"parameters,omitempty"`
	// HasBody reports that the operation takes a request body.
	HasBody bool `json:"has_body"`
	// BodyRequired reports that the operation refuses a call without a body.
	BodyRequired bool `json:"body_required,omitempty"`
	// BodyMedia is the media type of the request body, "application/json" for nearly all.
	BodyMedia string `json:"body_media,omitempty"`
	// RequestSchema is the JSON Schema of the JSON request body, with its
	// references resolved. Only Describe fills it.
	RequestSchema json.RawMessage `json:"request_schema,omitempty"`
	// Responses are the documented answers. Only Describe fills it.
	Responses []Response `json:"responses,omitempty"`
}

// Spec is one OpenAPI file, ready to list, describe and validate.
type Spec struct {
	doc        map[string]any
	raw        []byte
	operations []Operation
	byID       map[string]int

	mu       sync.Mutex
	compiler *jsonschema.Compiler
	compiled map[string]*validator
}

// Parse reads an OpenAPI 3.x document.
func Parse(data []byte) (*Spec, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("parse OpenAPI document: %w", err)
	}
	version, _ := doc["openapi"].(string)
	if !strings.HasPrefix(version, "3.") {
		return nil, fmt.Errorf("parse OpenAPI document: unsupported openapi version %q", version)
	}
	fixTypes(doc)
	s := &Spec{doc: doc, raw: data, byID: map[string]int{}, compiled: map[string]*validator{}}
	if err := s.index(); err != nil {
		return nil, err
	}
	return s, nil
}

var (
	embeddedOnce sync.Once
	embeddedSpec *Spec
	errEmbedded  error
)

// Embedded returns the OpenAPI file built into the binary.
func Embedded() (*Spec, error) {
	embeddedOnce.Do(func() {
		embeddedSpec, errEmbedded = Parse(embedded)
	})
	return embeddedSpec, errEmbedded
}

// Operations lists the operations of the embedded file.
func Operations() ([]Operation, error) {
	s, err := Embedded()
	if err != nil {
		return nil, err
	}
	return s.Operations(), nil
}

// Describe returns one operation of the embedded file, with its schemas resolved.
func Describe(id string) (Operation, error) {
	s, err := Embedded()
	if err != nil {
		return Operation{}, err
	}
	return s.Describe(id)
}

// Validate checks body against the request schema of an operation of the embedded file.
func Validate(id string, body []byte) error {
	s, err := Embedded()
	if err != nil {
		return err
	}
	return s.Validate(id, body)
}

// Fetch downloads the OpenAPI file the server at baseURL serves. httpClient may be nil.
func Fetch(ctx context.Context, httpClient *http.Client, baseURL string) (*Spec, error) {
	base, err := url.Parse(strings.TrimRight(baseURL, "/"))
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" {
		return nil, fmt.Errorf("fetch OpenAPI file: %q is not an http(s) URL", baseURL)
	}
	if httpClient == nil {
		httpClient = &http.Client{}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base.String()+ReferencePath, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("fetch OpenAPI file: %w", err)
	}
	req.Header.Set("Accept", jsonMedia)
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch OpenAPI file: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch OpenAPI file: the server answered %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxFetchBytes))
	if err != nil {
		return nil, fmt.Errorf("fetch OpenAPI file: read answer: %w", err)
	}
	s, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("fetch OpenAPI file: %w", err)
	}
	return s, nil
}

// Operations lists every operation, sorted by path and then method.
func (s *Spec) Operations() []Operation {
	return slices.Clone(s.operations)
}

// Describe returns the operation with its request schema and answers resolved.
func (s *Spec) Describe(id string) (Operation, error) {
	i, ok := s.byID[id]
	if !ok {
		return Operation{}, s.unknown(id)
	}
	op := s.operations[i]
	node := s.operationNode(op)
	if op.HasBody && op.BodyMedia == jsonMedia {
		if schema, ok := lookup(node, "requestBody", "content", jsonMedia, "schema"); ok {
			op.RequestSchema = s.resolve(schema)
		}
	}
	responses, _ := node["responses"].(map[string]any)
	for _, status := range sortedKeys(responses) {
		answer, _ := responses[status].(map[string]any)
		r := Response{Status: status}
		r.Description, _ = answer["description"].(string)
		if schema, ok := lookup(answer, "content", jsonMedia, "schema"); ok {
			r.Schema = s.resolve(schema)
		}
		op.Responses = append(op.Responses, r)
	}
	return op, nil
}

// Has reports whether the file has the operation id. A task command that
// depends on an operation tests it, so a refresh of the file that drops the
// operation fails a test instead of a user.
func (s *Spec) Has(id string) bool {
	_, ok := s.byID[id]
	return ok
}

// Raw returns the document as it was read.
func (s *Spec) Raw() []byte { return s.raw }

func (s *Spec) unknown(id string) error {
	hint := ""
	if near := s.nearest(id); near != "" {
		hint = fmt.Sprintf(" (did you mean %q?)", near)
	}
	return fmt.Errorf("%w %q%s: list them with `strait api list`", ErrUnknownOperation, id, hint)
}

func (s *Spec) nearest(id string) string {
	best := ""
	for i := range s.operations {
		opID := s.operations[i].ID
		if strings.Contains(opID, id) || (len(id) > 3 && strings.Contains(id, opID)) {
			if best == "" || len(opID) < len(best) {
				best = opID
			}
		}
	}
	return best
}

func (s *Spec) index() error {
	paths, _ := s.doc["paths"].(map[string]any)
	if len(paths) == 0 {
		return errors.New("parse OpenAPI document: no paths")
	}
	for _, path := range sortedKeys(paths) {
		item, _ := paths[path].(map[string]any)
		shared := parameters(item["parameters"])
		for _, method := range methods {
			node, ok := item[method].(map[string]any)
			if !ok {
				continue
			}
			op, err := buildOperation(path, method, node, shared)
			if err != nil {
				return err
			}
			if _, dup := s.byID[op.ID]; dup {
				return fmt.Errorf("parse OpenAPI document: operation id %q is used twice", op.ID)
			}
			s.byID[op.ID] = len(s.operations)
			s.operations = append(s.operations, op)
		}
	}
	return nil
}

func buildOperation(path, method string, node map[string]any, shared []Parameter) (Operation, error) {
	id, _ := node["operationId"].(string)
	if id == "" {
		return Operation{}, fmt.Errorf("parse OpenAPI document: %s %s has no operationId", strings.ToUpper(method), path)
	}
	op := Operation{ID: id, Method: strings.ToUpper(method), Path: path, Permission: permission(node["x-strait-permission"])}
	op.Summary, _ = node["summary"].(string)
	op.Description, _ = node["description"].(string)
	if tags, ok := node["tags"].([]any); ok {
		for _, tag := range tags {
			if name, ok := tag.(string); ok {
				op.Tags = append(op.Tags, name)
			}
		}
	}
	op.Parameters = append(slices.Clone(shared), parameters(node["parameters"])...)
	if content, ok := lookup(node, "requestBody", "content"); ok {
		op.HasBody = true
		op.BodyRequired, _ = lookupBool(node, "requestBody", "required")
		media, _ := content.(map[string]any)
		switch {
		case media[jsonMedia] != nil:
			op.BodyMedia = jsonMedia
		case len(media) > 0:
			op.BodyMedia = sortedKeys(media)[0]
		}
	}
	return op, nil
}

func parameters(v any) []Parameter {
	list, _ := v.([]any)
	out := make([]Parameter, 0, len(list))
	for _, item := range list {
		m, _ := item.(map[string]any)
		if p := parameterOf(m); p.Name != "" {
			out = append(out, p)
		}
	}
	return out
}

// parameterOf reads one parameter object.
func parameterOf(m map[string]any) Parameter {
	p := Parameter{}
	p.Name, _ = m["name"].(string)
	p.In, _ = m["in"].(string)
	p.Required, _ = m["required"].(bool)
	p.Description, _ = m["description"].(string)
	schema, ok := m["schema"].(map[string]any)
	if !ok {
		return p
	}
	p.Type, p.Array = schemaType(schema)
	enumSource := schema
	if items, ok := schema["items"].(map[string]any); ok && p.Array {
		enumSource = items
	}
	if enum, ok := enumSource["enum"].([]any); ok {
		for _, e := range enum {
			p.Enum = append(p.Enum, fmt.Sprint(e))
		}
	}
	if p.Description == "" {
		p.Description, _ = schema["description"].(string)
	}
	return p
}

// schemaType returns the JSON type of a parameter schema, and whether it is an array.
func schemaType(schema map[string]any) (kind string, array bool) {
	switch t := schema["type"].(type) {
	case string:
		kind = t
	case []any:
		for _, item := range t {
			if s, _ := item.(string); s != "" && s != "null" {
				kind = s
				break
			}
		}
	}
	if kind == "array" {
		if items, ok := schema["items"].(map[string]any); ok {
			if inner, _ := schemaType(items); inner != "" {
				return inner, true
			}
		}
		return "string", true
	}
	return kind, false
}

func permission(v any) string {
	m, ok := v.(map[string]any)
	if !ok {
		return ""
	}
	if _, none := m["none"]; none {
		return "none"
	}
	var out string
	switch {
	case m["all"] != nil:
		out = strings.Join(stringList(m["all"]), ", ")
	case m["any"] != nil:
		out = "any of " + strings.Join(stringList(m["any"]), ", ")
	}
	if or, ok := m["or"].(string); ok && or != "" {
		out += " (or " + or + ")"
	}
	return out
}

func stringList(v any) []string {
	list, _ := v.([]any)
	out := make([]string, 0, len(list))
	for _, item := range list {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func (s *Spec) operationNode(op Operation) map[string]any {
	paths, _ := s.doc["paths"].(map[string]any)
	item, _ := paths[op.Path].(map[string]any)
	node, _ := item[strings.ToLower(op.Method)].(map[string]any)
	return node
}

func lookup(node any, keys ...string) (any, bool) {
	cur := node
	for _, key := range keys {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = m[key]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// resolve inlines the component schemas a schema refers to. A schema that
// refers to itself, directly or not, keeps a $ref into the $defs the result
// carries, so the output stays finite and is a valid JSON Schema.
func (s *Spec) resolve(schema any) json.RawMessage {
	r := &resolver{schemas: componentSchemas(s.doc), defs: map[string]any{}}
	out := r.walk(schema, nil)
	if root, ok := out.(map[string]any); ok && len(r.defs) > 0 {
		root["$defs"] = r.defs
	}
	data, err := json.Marshal(out)
	if err != nil {
		return nil
	}
	return data
}

func componentSchemas(doc map[string]any) map[string]any {
	schemas, _ := lookup(doc, "components", "schemas")
	m, _ := schemas.(map[string]any)
	return m
}

type resolver struct {
	schemas map[string]any
	defs    map[string]any
}

func (r *resolver) walk(node any, stack []string) any {
	switch v := node.(type) {
	case map[string]any:
		if ref, ok := v["$ref"].(string); ok && strings.HasPrefix(ref, schemaRefBase) {
			return r.follow(strings.TrimPrefix(ref, schemaRefBase), v, stack)
		}
		out := make(map[string]any, len(v))
		for key, child := range v {
			out[key] = r.walk(child, stack)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, child := range v {
			out[i] = r.walk(child, stack)
		}
		return out
	default:
		return node
	}
}

func (r *resolver) follow(name string, site map[string]any, stack []string) any {
	target, ok := r.schemas[name]
	if !ok {
		return site
	}
	if slices.Contains(stack, name) {
		if _, done := r.defs[name]; !done {
			r.defs[name] = nil // Reserve the slot: the walk below fills it.
			r.defs[name] = r.walk(target, []string{name})
		}
		return map[string]any{"$ref": defsRefBase + name}
	}
	out, _ := r.walk(target, append(slices.Clone(stack), name)).(map[string]any)
	if out == nil {
		return site
	}
	if desc, ok := site["description"].(string); ok {
		out["description"] = desc
	}
	return out
}

func lookupBool(node any, keys ...string) (value, ok bool) {
	v, found := lookup(node, keys...)
	if !found {
		return false, false
	}
	value, ok = v.(bool)
	return value, ok
}

// fixTypes repairs the type lists of the server's file that JSON Schema refuses:
// "type": ["", "null"] means "any value or null", which is no type at all.
func fixTypes(node any) {
	switch v := node.(type) {
	case map[string]any:
		if list, ok := v["type"].([]any); ok && slices.Contains(list, any("")) {
			delete(v, "type")
		}
		for _, child := range v {
			fixTypes(child)
		}
	case []any:
		for _, child := range v {
			fixTypes(child)
		}
	}
}
