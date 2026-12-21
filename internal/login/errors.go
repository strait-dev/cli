package login

import (
	"errors"
	"fmt"
)

// Exit codes and error codes of a login that fails.
const (
	// ExitCodeAuth is the exit code of a command that needs a key it does not have.
	ExitCodeAuth = 4
	// ExitCodeFailure is the exit code of any other login failure.
	ExitCodeFailure = 1

	CodeNotInteractive = "login_not_interactive"
	CodeExpired        = "login_expired"
	CodeClaimed        = "login_code_used"
	CodeFailed         = "login_failed"
)

// Sentinels a DeviceAPI returns from Poll.
var (
	// ErrPending means the person has not approved the code yet.
	ErrPending = errors.New("authorization pending")
	// ErrSlowDown means the server asks for a longer polling interval.
	ErrSlowDown = errors.New("slow down")
	// ErrExpired means the code expired or is unknown to the server.
	ErrExpired = errors.New("device code expired")
	// ErrClaimed means the code was already exchanged for a key.
	ErrClaimed = errors.New("device code already used")
)

// Error is a login failure with a stable code, an exit code and a hint that
// names the next command to run.
type Error struct {
	code     string
	message  string
	hint     string
	exitCode int
	cause    error
}

// Error returns the message.
func (e *Error) Error() string {
	if e.cause != nil {
		return fmt.Sprintf("%s: %v", e.message, e.cause)
	}
	return e.message
}

// Code returns the stable error code.
func (e *Error) Code() string { return e.code }

// Hint names the next command to run.
func (e *Error) Hint() string { return e.hint }

// ExitCode returns the process exit code for the error.
func (e *Error) ExitCode() int { return e.exitCode }

// Unwrap returns the cause.
func (e *Error) Unwrap() error { return e.cause }

const hintLoginAgain = "run `strait login` again"

func notInteractiveError() *Error {
	return &Error{
		code:     CodeNotInteractive,
		message:  "login needs a terminal and a person to approve it; set STRAIT_API_KEY instead",
		hint:     "set STRAIT_API_KEY, or run `strait login` in a terminal",
		exitCode: ExitCodeAuth,
	}
}
