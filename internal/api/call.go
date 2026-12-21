package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"iter"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"

	"github.com/strait-dev/cli/internal/spec"
)

const (
	maxResponseBody = 256 << 20
	cursorParam     = "cursor"
	jsonMedia       = "application/json"
	eventStream     = "text/event-stream"
)

// CallInput is what `strait api call` sends for an operation.
type CallInput struct {
	// Params are the path, query and header parameters by name. A parameter
	// given twice is sent as a comma-separated list when the operation takes an array.
	Params map[string][]string
	// Body is the request body, for an operation that takes one. It is checked
	// against the schema of the operation before anything is sent.
	Body []byte
}

// CallResult is the answer of a call.
type CallResult struct {
	Status int
	Header http.Header
	// Body is the JSON answer, empty for a 204.
	Body json.RawMessage
}

// Call runs the operation id of sp: it checks the parameters and the body,
// sends the request to the server of the client, and returns its answer. The
// operation id, never a URL, decides where the key goes.
func (c *Client) Call(ctx context.Context, sp *spec.Spec, id string, in CallInput) (*CallResult, error) {
	op, err := sp.Describe(id)
	if err != nil {
		return nil, err
	}
	return c.call(ctx, sp, op, in)
}

func (c *Client) call(ctx context.Context, sp *spec.Spec, op spec.Operation, in CallInput) (*CallResult, error) {
	req, err := c.buildRequest(ctx, sp, op, in)
	if err != nil {
		return nil, err
	}
	resp, err := c.t.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if strings.HasPrefix(resp.Header.Get("Content-Type"), eventStream) {
		return nil, Usagef("watch runs with `strait runs watch`", "operation %s is a stream, which `strait api call` does not read", op.ID)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBody))
	if err != nil {
		return nil, &Error{Status: resp.StatusCode, Code: CodeNetwork, Message: "read the answer: " + err.Error(), cause: err}
	}
	return &CallResult{Status: resp.StatusCode, Header: resp.Header, Body: json.RawMessage(bytes.TrimSpace(body))}, nil
}

func (c *Client) buildRequest(ctx context.Context, sp *spec.Spec, op spec.Operation, in CallInput) (*http.Request, error) {
	if err := checkParamNames(op, in); err != nil {
		return nil, err
	}
	path, query, headers, err := bindParams(op, in)
	if err != nil {
		return nil, err
	}
	body, contentType, err := requestBody(sp, op, in)
	if err != nil {
		return nil, err
	}

	target := c.BaseURL() + path
	if encoded := query.Encode(); encoded != "" {
		target += "?" + encoded
	}
	req, err := http.NewRequestWithContext(ctx, op.Method, target, body)
	if err != nil {
		return nil, fmt.Errorf("build request for %s: %w", op.ID, err)
	}
	maps.Copy(req.Header, headers)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	return req, nil
}

// checkParamNames refuses a parameter the operation does not have.
func checkParamNames(op spec.Operation, in CallInput) error {
	known := make(map[string]struct{}, len(op.Parameters))
	for _, p := range op.Parameters {
		known[p.Name] = struct{}{}
	}
	for name := range in.Params {
		if _, ok := known[name]; !ok {
			return &UsageError{
				Message: fmt.Sprintf("operation %s has no parameter %q (it has: %s)", op.ID, name, parameterNames(op)),
				Hint:    "see them with `strait api describe " + op.ID + "`", Field: name,
			}
		}
	}
	return nil
}

// bindParams puts every parameter of the call where the operation wants it: in the path,
// the query or the headers.
func bindParams(op spec.Operation, in CallInput) (path string, query url.Values, headers http.Header, err error) {
	path = op.Path
	query = url.Values{}
	headers = http.Header{}
	for _, p := range op.Parameters {
		values := in.Params[p.Name]
		if len(values) == 0 {
			if p.Required {
				return "", nil, nil, &UsageError{
					Message: fmt.Sprintf("operation %s needs the %s parameter %q", op.ID, p.In, p.Name),
					Hint:    "pass it with `-p " + p.Name + "=<value>`", Field: p.Name,
				}
			}
			continue
		}
		value := values[0]
		if p.Array {
			value = strings.Join(values, ",")
		} else if len(values) > 1 {
			return "", nil, nil, &UsageError{Message: fmt.Sprintf("parameter %q takes one value, got %d", p.Name, len(values)), Field: p.Name}
		}
		switch p.In {
		case "path":
			path = strings.ReplaceAll(path, "{"+p.Name+"}", url.PathEscape(value))
		case "query":
			query.Set(p.Name, value)
		case "header":
			headers.Set(p.Name, value)
		}
	}
	return path, query, headers, nil
}

// requestBody checks the body of the call against the operation and returns it with its media type.
func requestBody(sp *spec.Spec, op spec.Operation, in CallInput) (body io.Reader, contentType string, err error) {
	switch {
	case len(in.Body) > 0 && !op.HasBody:
		return nil, "", Usagef("see the parameters with `strait api describe "+op.ID+"`", "operation %s takes no request body", op.ID)
	case len(in.Body) > 0:
		if op.BodyMedia == jsonMedia {
			if err := sp.Validate(op.ID, in.Body); err != nil {
				return nil, "", err
			}
		}
		return bytes.NewReader(in.Body), op.BodyMedia, nil
	case op.BodyRequired:
		return nil, "", Usagef("pass fields with `-f name=value` or a file with `--input`; the schema is in `strait api describe "+op.ID+"`",
			"operation %s needs a request body", op.ID)
	}
	return nil, "", nil
}

func parameterNames(op spec.Operation) string {
	names := make([]string, 0, len(op.Parameters))
	for _, p := range op.Parameters {
		names = append(names, p.Name)
	}
	sort.Strings(names)
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

// CallPages runs a list operation and yields every item of every page as raw
// JSON, following next_cursor while has_more is true. The operation must take a
// cursor parameter and answer {data, has_more, next_cursor}.
func (c *Client) CallPages(ctx context.Context, sp *spec.Spec, id string, in CallInput) iter.Seq2[json.RawMessage, error] {
	return func(yield func(json.RawMessage, error) bool) {
		c.eachPage(ctx, sp, id, in, yield)
	}
}

// eachPage is the loop of CallPages: it ends after the last page, the first error, or when yield says stop.
func (c *Client) eachPage(ctx context.Context, sp *spec.Spec, id string, in CallInput, yield func(json.RawMessage, error) bool) {
	op, err := paginated(sp, id)
	if err != nil {
		yield(nil, err)
		return
	}
	params := make(map[string][]string, len(in.Params)+1)
	maps.Copy(params, in.Params)
	cursor := ""
	for range maxPages {
		if cursor != "" {
			params[cursorParam] = []string{cursor}
		}
		page, err := c.callPage(ctx, sp, op, CallInput{Params: params, Body: in.Body})
		if err != nil {
			yield(nil, err)
			return
		}
		if !yieldAll(page.Data, yield) {
			return
		}
		next, more := nextCursor(page.HasMore, page.NextCursor, cursor)
		if !more {
			return
		}
		cursor = next
	}
}

// paginated describes operation id, and refuses one that takes no cursor.
func paginated(sp *spec.Spec, id string) (spec.Operation, error) {
	op, err := sp.Describe(id)
	if err != nil {
		return spec.Operation{}, err
	}
	if !slices.ContainsFunc(op.Parameters, func(p spec.Parameter) bool { return p.Name == cursorParam && p.In == "query" }) {
		return spec.Operation{}, Usagef("drop --paginate", "operation %s is not paginated: it has no cursor parameter", id)
	}
	return op, nil
}

// listPage is the answer of a paginated operation.
type listPage struct {
	Data       []json.RawMessage `json:"data"`
	HasMore    bool              `json:"has_more"`
	NextCursor string            `json:"next_cursor"`
}

// callPage runs one request of a paginated operation and reads its answer as a page.
func (c *Client) callPage(ctx context.Context, sp *spec.Spec, op spec.Operation, in CallInput) (listPage, error) {
	res, err := c.call(ctx, sp, op, in)
	if err != nil {
		return listPage{}, err
	}
	var page listPage
	if err := json.Unmarshal(res.Body, &page); err != nil || page.Data == nil && !bytes.Contains(res.Body, []byte(`"data"`)) {
		return listPage{}, Usagef("drop --paginate", "operation %s did not answer a page ({data, has_more, next_cursor})", op.ID)
	}
	return page, nil
}
