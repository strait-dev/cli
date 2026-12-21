package credentials

import (
	"errors"
	"fmt"
)

// Error codes, stable for the JSON error shape.
const (
	CodeNoKey            = "no_key"
	CodeFileMode         = "credentials_file_mode"
	CodeKeyringFailure   = "keychain_error"
	CodeCredentialsWrite = "credentials_write"
)

// Error is a credentials failure with a stable code and a hint that names the
// next command to run.
type Error struct {
	code    string
	message string
	hint    string
	cause   error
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

// Unwrap returns the cause.
func (e *Error) Unwrap() error { return e.cause }

// Is matches any *Error with the same code, so ErrNoKey works with errors.Is.
func (e *Error) Is(target error) bool {
	var t *Error
	return errors.As(target, &t) && t.code == e.code
}

// ErrNoKey is returned by Load when no source holds a key.
var ErrNoKey = &Error{
	code:    CodeNoKey,
	message: "no API key found",
	hint:    "run `strait login`, or set STRAIT_API_KEY",
}

// ErrFileMode is returned when the credentials file is readable by others.
var ErrFileMode = &Error{
	code:    CodeFileMode,
	message: "credentials file is too open",
	hint:    "run `chmod 600 <path>`",
}

// ErrUnavailable is returned by a Keyring that cannot be reached at all (no
// secret service, a container, WSL). Store falls back to the file on it.
var ErrUnavailable = errors.New("keychain unavailable")

// ErrNotFound is returned by a Keyring that has no entry.
var ErrNotFound = errors.New("keychain entry not found")
