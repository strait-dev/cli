package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// maxRawAnswer bounds the answer DoJSON reads.
const maxRawAnswer = 16 << 20

// DoJSON sends one JSON request to path of the server of the client and decodes
// the 2xx answer into out. It is for a route that is not in the embedded
// OpenAPI file yet: the call still goes through the request path of the client,
// so it keeps the key, the project header, the host check, the retries of 429
// and 503, an Idempotency-Key from WithIdempotencyKey, and the *Error of every
// non-2xx answer. in may be nil (no body) and out may be nil (answer ignored).
// path must start with /v2/.
func (c *Client) DoJSON(ctx context.Context, method, path string, in, out any) error {
	if !strings.HasPrefix(path, "/v2/") {
		return Usagef("", "raw call path %q must start with /v2/", path)
	}
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("encode the request for %s: %w", path, err)
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL()+path, body)
	if err != nil {
		return fmt.Errorf("build request for %s: %w", path, err)
	}
	if in != nil {
		req.Header.Set("Content-Type", jsonMedia)
	}
	resp, err := c.t.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxRawAnswer))
	if err != nil {
		return &Error{Status: resp.StatusCode, Code: CodeNetwork, Message: "read the answer: " + err.Error(), cause: err}
	}
	if err := json.Unmarshal(data, out); err != nil {
		return &Error{
			Status: resp.StatusCode, Code: CodeUnexpected, Message: "the server's answer for " + path + " is not the expected JSON: " + err.Error(),
			Hint: "the CLI and the server may not match: run `strait version --check-server`", cause: err,
		}
	}
	return nil
}
