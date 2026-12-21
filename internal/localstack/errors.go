package localstack

import (
	"errors"
	"fmt"
)

// Error codes. Each is stable: an agent matches on it.
const (
	CodeDockerMissing    = "docker_missing"
	CodeDockerNotRunning = "docker_not_running"
	CodePortInUse        = "port_in_use"
	CodeImageNotFound    = "image_not_found"
	CodeAlreadyRunning   = "dev_already_running"
	CodeNoStack          = "dev_not_running"
	CodeNotReady         = "dev_not_ready"
	CodeSeedFailed       = "dev_seed_failed"
	CodeStartFailed      = "dev_start_failed"
	CodeStopFailed       = "dev_stop_failed"
	CodeNoSecrets        = "dev_secrets_missing" //nolint:gosec // G101: an error code, not a credential
)

// Error is a failure of the local stack with a stable code and a hint that
// names the next step.
type Error struct {
	Code    string
	Message string
	Hint    string
	Err     error
}

// Error implements error.
func (e *Error) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s: %v", e.Message, e.Err)
	}
	return e.Message
}

// Unwrap returns the cause.
func (e *Error) Unwrap() error {
	return e.Err
}

// CodeOf returns the code of the first *Error in the chain, or "".
func CodeOf(err error) string {
	if le, ok := errors.AsType[*Error](err); ok {
		return le.Code
	}
	return ""
}

// HintOf returns the hint of the first *Error in the chain, or "".
func HintOf(err error) string {
	if le, ok := errors.AsType[*Error](err); ok {
		return le.Hint
	}
	return ""
}
