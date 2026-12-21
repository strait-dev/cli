package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/strait-dev/cli/internal/spec"
)

// Exit codes of the CLI. Agents and scripts test these instead of parsing text.
const (
	// ExitOK is success.
	ExitOK = 0
	// ExitGeneralError is an unexpected or unclassified error.
	ExitGeneralError = 1
	// ExitPanic is a panic of the CLI.
	ExitPanic = 2
	// ExitConfigError is a configuration or usage error: a missing flag, a bad
	// argument, a bad config file, a CLI older than the server requires.
	ExitConfigError = 3
	// ExitAuthError is a missing, invalid or expired key, or a missing permission (401, 403).
	ExitAuthError = 4
	// ExitNotFound is a resource that does not exist (404, 410).
	ExitNotFound = 5
	// ExitConflict is an operation that conflicts with the state of the resource (409).
	ExitConflict = 6
	// ExitValidation is a request the server or the CLI refuses as invalid (400, 413, 422).
	ExitValidation = 7
	// ExitServerError is a server that failed or that cannot be reached (5xx, 429 after the retries, network).
	ExitServerError = 8
	// ExitRunFailed is a run that ended in a failing final status: failed, dead_letter, timed_out, canceled or
	// expired. `runs watch --until-done` and `trigger --wait` print the final run and exit with it.
	ExitRunFailed = 9
	// ExitWaitTimeout is a wait (`--timeout`) that ended before the run did: the run is still going.
	ExitWaitTimeout = 10
)

// ExitError ends the command with an exit code the command chose. It is the one error type for that:
// a failing run (exit 9), a wait that ran out (10), a script whose own exit code is the CLI's, and a
// local stack that failed. What it prints depends on its fields:
//
//   - Printed set: the command already wrote its answer to stdout, so only Message and Hint go to stderr
//     as one line, never a JSON error. It is for a failing run, whose final state is the answer.
//   - Err set (and Printed not): Err is printed as the error of the command, with its own code, message
//     and hint, and Code is the exit code.
//   - Neither Message nor Err: nothing is printed, for a script whose own output already said what failed.
type ExitError struct {
	// Code is the exit code.
	Code int
	// Message says why, in one line. Empty with Err set means Err's message.
	Message string
	// Hint names the next command to run.
	Hint string
	// Err is the error to print as the error of the command, and the cause for errors.Is and As.
	Err error
	// Printed is true when the command already printed its answer on stdout.
	Printed bool
}

// Error implements error.
func (e *ExitError) Error() string {
	switch {
	case e.Message != "":
		return e.Message
	case e.Err != nil:
		return e.Err.Error()
	}
	return fmt.Sprintf("exit code %d", e.Code)
}

// Unwrap returns the printed error.
func (e *ExitError) Unwrap() error { return e.Err }

// Silent reports whether the command printed everything it had to say: there is no message and no
// error left to print.
func (e *ExitError) Silent() bool { return e.Message == "" && e.Err == nil }

// ExitCode is the exit code of the CLI for err. It is 0 for nil.
func ExitCode(err error) int {
	if err == nil {
		return ExitOK
	}
	if exit, ok := errors.AsType[*ExitError](err); ok {
		return exit.Code
	}
	if _, ok := errors.AsType[*spec.ValidationError](err); ok {
		return ExitValidation
	}
	if _, ok := errors.AsType[*UsageError](err); ok {
		return ExitConfigError
	}
	if apiErr, ok := errors.AsType[*Error](err); ok {
		return apiErr.exitCode()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return ExitServerError
	}
	return ExitGeneralError
}

func (e *Error) exitCode() int {
	switch e.Code {
	case CodeUsage, CodeUpgradeRequired, CodeForeignHost:
		return ExitConfigError
	case CodeMissingKey:
		return ExitAuthError
	case CodeNetwork, CodeTimeout:
		return ExitServerError
	case CodeWaitTimeout:
		return ExitWaitTimeout
	}
	switch {
	case e.Status == http.StatusUnauthorized, e.Status == http.StatusForbidden:
		return ExitAuthError
	case e.Status == http.StatusNotFound, e.Status == http.StatusGone:
		return ExitNotFound
	case e.Status == http.StatusConflict:
		return ExitConflict
	case e.Status == http.StatusBadRequest, e.Status == http.StatusRequestEntityTooLarge,
		e.Status == http.StatusUnprocessableEntity:
		return ExitValidation
	case e.Status == http.StatusTooManyRequests, e.Status >= http.StatusInternalServerError:
		return ExitServerError
	}
	return ExitGeneralError
}

// ExitCodeInfo describes one exit code for `strait commands --json` and the guide.
type ExitCodeInfo struct {
	Code    int    `json:"code"`
	Name    string `json:"name"`
	Meaning string `json:"meaning"`
}

// ExitCodes lists every exit code of the CLI.
func ExitCodes() []ExitCodeInfo {
	return []ExitCodeInfo{
		{ExitOK, "ok", "the command succeeded"},
		{ExitGeneralError, "error", "an unexpected or unclassified error"},
		{ExitPanic, "panic", "the CLI crashed: report it"},
		{ExitConfigError, "usage", "a wrong flag, argument or configuration, or a CLI older than the server accepts"},
		{ExitAuthError, "auth", "no key, an invalid key, or a key without the permission (HTTP 401, 403)"},
		{ExitNotFound, "not_found", "the resource does not exist (HTTP 404, 410)"},
		{ExitConflict, "conflict", "the state of the resource refuses the operation (HTTP 409)"},
		{ExitValidation, "validation", "the request is invalid (HTTP 400, 413, 422), or the body does not fit the schema"},
		{ExitServerError, "server", "the server failed or cannot be reached (HTTP 5xx, 429 after the retries, network)"},
		{ExitRunFailed, "run_failed", "a run you waited for ended failed, dead_letter, timed_out, canceled or expired; its final state is on stdout"},
		{ExitWaitTimeout, "wait_timeout", "the --timeout of a wait ended before the run did; the run is still going"},
	}
}
