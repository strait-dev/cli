package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/strait-dev/cli/internal/spec"
)

// Codes the CLI itself gives an error, beside the codes the server sends.
const (
	// CodeUsage is a wrong command line: a flag, an argument, a parameter.
	CodeUsage = "usage"
	// CodeMissingKey is a command that needs an API key and has none.
	CodeMissingKey = "authentication_required"
	// CodeNetwork is a server that could not be reached.
	CodeNetwork = "network_error"
	// CodeTimeout is a server that did not answer in time.
	CodeTimeout = "timeout"
	// CodeUpgradeRequired is a CLI older than the server accepts.
	CodeUpgradeRequired = "upgrade_required"
	// CodeForeignHost is a call that would send the key to a host the context does not name.
	CodeForeignHost = "foreign_host"
	// CodeWaitTimeout is a wait for a run that ended before the run did.
	CodeWaitTimeout = "wait_timeout"
	// CodeValidation is a request body that does not fit its schema.
	CodeValidation = "validation_failed"
	// CodeInternal is an error with no better name.
	CodeInternal = "error"
	// CodeUnexpected is an answer that is no Strait error envelope.
	CodeUnexpected = "unexpected_response"
)

// Error is a failed call, or a call the CLI refused to make. Every non-2xx answer
// of the server becomes one, whatever its body.
type Error struct {
	// Status is the HTTP status, 0 when there was no answer.
	Status int `json:"status"`
	// Code is the stable code of the error: the server's, or one of the Code constants.
	Code string `json:"code"`
	// Message says what went wrong.
	Message string `json:"message"`
	// Field is the request field at fault, when one is.
	Field string `json:"field,omitempty"`
	// Hint names the next command to run.
	Hint string `json:"hint,omitempty"`
	// RequestID is the id the server gave the request, for support.
	RequestID string `json:"request_id,omitempty"`
	// Details are the extra lines the server sent, such as one per invalid field.
	Details []string `json:"details,omitempty"`
	// RetryAfter is how long the server asked the caller to wait.
	RetryAfter time.Duration `json:"-"`

	method, path string
	cause        error
}

// Error implements error.
func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString(e.Message)
	if e.Field != "" {
		b.WriteString(" (field ")
		b.WriteString(e.Field)
		b.WriteString(")")
	}
	return b.String()
}

// Unwrap returns the underlying error, such as the one of the network.
func (e *Error) Unwrap() error { return e.cause }

// UsageError is a wrong command line. The CLI exits 3 for it.
type UsageError struct {
	Message string
	Hint    string
	Field   string
}

// Error implements error.
func (e *UsageError) Error() string { return e.Message }

// Usagef makes a UsageError. A command returns one for a bad flag or argument.
func Usagef(hint, format string, args ...any) *UsageError {
	return &UsageError{Message: fmt.Sprintf(format, args...), Hint: hint}
}

// MissingKey is the error of a command that needs an API key and has none. It
// names how to get one, and exits 4.
func MissingKey() *Error {
	return &Error{
		Status:  http.StatusUnauthorized,
		Code:    CodeMissingKey,
		Message: "no API key: this command needs one",
		Hint:    hintLogin,
	}
}

// As turns any error into the *Error the CLI prints: the typed errors keep their
// fields, a body that failed validation names its field, and anything else
// becomes a general error. It returns nil for a nil error.
func As(err error) *Error {
	if err == nil {
		return nil
	}
	var apiErr *Error
	if errors.As(err, &apiErr) {
		return apiErr
	}
	var verr *spec.ValidationError
	if errors.As(err, &verr) {
		return &Error{
			Code: CodeValidation, Message: verr.Message, Field: verr.Field,
			Hint:  "read the schema with `strait api describe " + verr.Operation + "`",
			cause: err,
		}
	}
	var usage *UsageError
	if errors.As(err, &usage) {
		return &Error{Code: CodeUsage, Message: usage.Message, Field: usage.Field, Hint: usage.Hint, cause: err}
	}
	return &Error{
		Code: CodeInternal, Message: err.Error(),
		Hint:  "run the command again with --debug, and report the problem with the request id if there is one",
		cause: err,
	}
}

// Hints: the next command to run, by code and by status.
const (
	hintLogin      = "run `strait login`, or set STRAIT_API_KEY"
	hintV1Server   = "this server is v1: use CLI 0.1.x, or point the context at a v2 server with `strait context create`"
	hintUpgrade    = "upgrade the CLI: `brew upgrade strait-dev/tap/strait`, or download it from https://github.com/strait-dev/cli/releases"
	hintServerDown = "check the server URL with `strait context current`, and that the server is running"
)

// answerEnvelope is the body of every error the server sends.
type answerEnvelope struct {
	Error struct {
		Code      string   `json:"code"`
		Message   string   `json:"message"`
		Field     string   `json:"field"`
		Details   []string `json:"details"`
		RunStatus string   `json:"run_status"`
		Operation string   `json:"operation"`
		Kind      string   `json:"kind"`
	} `json:"error"`
	RequestID string `json:"request_id"`
}

// fromAnswer builds the Error of a non-2xx answer.
func fromAnswer(req *http.Request, status int, header http.Header, body []byte) *Error {
	e := &Error{Status: status, method: req.Method, path: req.URL.Path}
	e.RequestID = header.Get("X-Request-Id")
	e.RetryAfter = parseRetryAfter(header.Get("Retry-After"), time.Now())

	var env answerEnvelope
	if err := json.Unmarshal(body, &env); err != nil || env.Error.Code == "" && env.Error.Message == "" {
		e.Code = CodeUnexpected
		e.Message = unexpectedMessage(status, body)
		e.Hint = hintFor(e, nil)
		return e
	}
	e.Code = env.Error.Code
	e.Message = env.Error.Message
	e.Details = env.Error.Details
	if env.RequestID != "" {
		e.RequestID = env.RequestID
	}
	e.Field = env.Error.Field
	if e.Field == "" {
		e.Field = fieldFromDetails(env.Error.Details)
	}
	e.Hint = hintFor(e, &env)
	return e
}

func unexpectedMessage(status int, body []byte) string {
	text := strings.TrimSpace(string(body))
	const maxText = 200
	if len(text) > maxText {
		text = text[:maxText]
	}
	if text == "" {
		return fmt.Sprintf("the server answered %d %s", status, http.StatusText(status))
	}
	return fmt.Sprintf("the server answered %d: %s", status, text)
}

// detailLocation finds the place of a field in a validation detail such as
// "expected string (body.name)" or "missing property (body.retry_policy.max_attempts: null)".
var detailLocation = regexp.MustCompile(`\((?:body|query|path|header)\.?([A-Za-z0-9_.\[\]-]*)[):]`)

func fieldFromDetails(details []string) string {
	for _, d := range details {
		if m := detailLocation.FindStringSubmatch(d); m != nil && m[1] != "" {
			return strings.NewReplacer("[", ".", "]", "").Replace(m[1])
		}
	}
	return ""
}

// hintFor is the table from an error to the next command. env is nil when the
// answer was no Strait envelope.
func hintFor(e *Error, env *answerEnvelope) string {
	if e.Status == http.StatusNotFound && (e.path == "/v2/me" || (env == nil && strings.HasPrefix(e.path, "/v2/"))) {
		return hintV1Server
	}
	switch e.Code {
	case "authentication_required":
		return hintLogin
	case "forbidden":
		return "your key lacks the permission: `strait api describe <operation>` names it, and `strait whoami` shows what the key may do"
	case "validation_failed", "bad_request":
		if e.Field != "" {
			return fmt.Sprintf("fix the field %q: `strait api describe <operation>` shows the schema of the body", e.Field)
		}
		return "check the request: `strait api describe <operation>` shows the parameters and the schema of the body"
	case "invalid_run_status":
		if env != nil && env.Error.RunStatus != "" {
			return fmt.Sprintf("the run is %s, which refuses this: read it with `strait runs get <run-id>`", env.Error.RunStatus)
		}
		return "the status of the run refuses this: read it with `strait runs get <run-id>`"
	case "rate_limited", "enqueue_throttled":
		return retryHint(e)
	case "limit_exceeded":
		if env != nil && env.Error.Kind != "" {
			return fmt.Sprintf("the plan limit %s is reached: ask an organization admin to raise it, or remove what you no longer use", env.Error.Kind)
		}
		return "a plan limit is reached: ask an organization admin to raise it"
	case "upgrade_required", "server_older":
		return hintUpgrade
	case "payload_too_large", "too_large":
		return "send less data: put large values in a file and pass it with `--input <file>`"
	case "not_found", "gone":
		return "check the id: list the resource with `strait api list --filter <name>`, then `strait api call <list-operation>`"
	case "conflict":
		return "the resource is in a state that refuses this: read it first, then retry"
	case "service_unavailable", "service_degraded", "gateway_timeout", "internal_error":
		return serverHint(e)
	}
	switch {
	case e.Status == http.StatusUnauthorized:
		return hintLogin
	case e.Status == http.StatusTooManyRequests:
		return retryHint(e)
	case e.Status >= http.StatusInternalServerError:
		return serverHint(e)
	case e.Status == http.StatusNotFound:
		return "check the id: list the resource with `strait api list --filter <name>`"
	}
	return ""
}

func retryHint(e *Error) string {
	if e.RetryAfter > 0 {
		return fmt.Sprintf("wait %d seconds, then run the command again", int(e.RetryAfter.Round(time.Second).Seconds()))
	}
	return "wait a little, then run the command again"
}

func serverHint(e *Error) string {
	hint := "the server failed: run the command again"
	if e.RetryAfter > 0 {
		hint = retryHint(e)
	}
	if e.RequestID != "" {
		hint += "; if it keeps failing, report request id " + e.RequestID
	}
	return hint
}

func parseRetryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if secs, err := strconv.Atoi(value); err == nil {
		if secs < 0 {
			return 0
		}
		return time.Duration(secs) * time.Second
	}
	if at, err := http.ParseTime(value); err == nil {
		if d := at.Sub(now); d > 0 {
			return d
		}
	}
	return 0
}
