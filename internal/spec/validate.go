package spec

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
)

const resourceURL = "https://spec.strait.invalid/openapi.json"

// ValidationError is a request body that does not fit the schema of an
// operation. Field is the path of the first failing field, such as
// "retry_policy.max_attempts" or "steps.2.name", and empty when the body as a
// whole is wrong.
type ValidationError struct {
	Operation string
	Field     string
	Message   string
}

// Error implements error.
func (e *ValidationError) Error() string {
	if e.Field == "" {
		return fmt.Sprintf("invalid body for %s: %s", e.Operation, e.Message)
	}
	return fmt.Sprintf("invalid body for %s: field %q: %s", e.Operation, e.Field, e.Message)
}

type validator struct {
	schema *jsonschema.Schema
}

// Validate checks a JSON body against the request schema of an operation
// (JSON Schema 2020-12). It returns a *ValidationError that names the failing
// field, or another error when the operation takes no JSON body or the body is
// not JSON.
func (s *Spec) Validate(id string, body []byte) error {
	i, ok := s.byID[id]
	if !ok {
		return s.unknown(id)
	}
	op := s.operations[i]
	if !op.HasBody {
		return fmt.Errorf("operation %s takes no request body", id)
	}
	if op.BodyMedia != jsonMedia {
		return fmt.Errorf("operation %s takes a %s body, which is not checked", id, op.BodyMedia)
	}
	v, err := s.validatorFor(op)
	if err != nil {
		return err
	}
	instance, err := jsonschema.UnmarshalJSON(bytes.NewReader(body))
	if err != nil {
		return &ValidationError{Operation: id, Message: "the body is not valid JSON: " + err.Error()}
	}
	if err := v.schema.Validate(instance); err != nil {
		if verr, ok := errors.AsType[*jsonschema.ValidationError](err); ok {
			field, msg := leaf(verr)
			return &ValidationError{Operation: id, Field: field, Message: msg}
		}
		return fmt.Errorf("validate body of %s: %w", id, err)
	}
	return nil
}

func (s *Spec) validatorFor(op Operation) (*validator, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := s.compiled[op.ID]; ok {
		return v, nil
	}
	if s.compiler == nil {
		c := jsonschema.NewCompiler()
		fixed, err := json.Marshal(s.doc)
		if err != nil {
			return nil, fmt.Errorf("read OpenAPI document: %w", err)
		}
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(fixed))
		if err != nil {
			return nil, fmt.Errorf("read OpenAPI document: %w", err)
		}
		if err := c.AddResource(resourceURL, doc); err != nil {
			return nil, fmt.Errorf("add OpenAPI document: %w", err)
		}
		s.compiler = c
	}
	c := s.compiler
	pointer := "/paths/" + escapePointer(op.Path) + "/" + strings.ToLower(op.Method) +
		"/requestBody/content/application~1json/schema"
	schema, err := c.Compile(resourceURL + "#" + escapeFragment(pointer))
	if err != nil {
		return nil, fmt.Errorf("compile request schema of %s: %w", op.ID, err)
	}
	v := &validator{schema: schema}
	s.compiled[op.ID] = v
	return v, nil
}

func escapePointer(segment string) string {
	return strings.NewReplacer("~", "~0", "/", "~1").Replace(segment)
}

// escapeFragment percent-encodes what a URL fragment cannot hold in a path key.
func escapeFragment(pointer string) string {
	return strings.NewReplacer("{", "%7B", "}", "%7D", " ", "%20").Replace(pointer)
}

// leaf finds the deepest first cause of err: the most specific thing that is
// wrong. It returns the field path and the message.
func leaf(err *jsonschema.ValidationError) (field, msg string) {
	cur := err
	for len(cur.Causes) > 0 {
		cur = cur.Causes[0]
	}
	path := append([]string(nil), cur.InstanceLocation...)
	printer := message.NewPrinter(language.English)
	msg = cur.ErrorKind.LocalizedString(printer)
	switch k := cur.ErrorKind.(type) {
	case *kind.Required:
		if len(k.Missing) > 0 {
			path = append(path, k.Missing[0])
			msg = "required field is missing"
		}
	case *kind.AdditionalProperties:
		if len(k.Properties) > 0 {
			path = append(path, k.Properties[0])
			msg = "unknown field"
		}
	}
	return strings.Join(path, "."), msg
}
