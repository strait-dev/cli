package api_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/strait-dev/cli/internal/api"
)

func TestExitErrorIsTheOneTypeForACommandsChosenCode(t *testing.T) {
	t.Parallel()
	cause := &api.Error{Code: "dev_app_exited", Message: "the app exited with code 7", Hint: "fix it"}
	tests := []struct {
		name    string
		err     *api.ExitError
		code    int
		message string
		silent  bool
	}{
		{"a failing run", &api.ExitError{Code: api.ExitRunFailed, Message: "run r1 ended failed", Hint: "h", Printed: true}, 9, "run r1 ended failed", false},
		{"a script's own code", &api.ExitError{Code: 42}, 42, "exit code 42", true},
		{"an error with its own code", &api.ExitError{Code: 7, Err: cause}, 7, cause.Error(), false},
		{"a message beats the cause", &api.ExitError{Code: 5, Message: "says this", Err: cause}, 5, "says this", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			wrapped := fmt.Errorf("command: %w", tt.err)
			if got := api.ExitCode(wrapped); got != tt.code {
				t.Errorf("ExitCode = %d, want %d", got, tt.code)
			}
			if got := tt.err.Error(); got != tt.message {
				t.Errorf("Error() = %q, want %q", got, tt.message)
			}
			if got := tt.err.Silent(); got != tt.silent {
				t.Errorf("Silent() = %v, want %v", got, tt.silent)
			}
			if tt.err.Err != nil && !errors.Is(wrapped, tt.err.Err) {
				t.Error("the wrapped error is not reachable with errors.Is")
			}
		})
	}
}

// The code the command chose wins over the code of the error it wraps.
func TestExitErrorCodeBeatsTheWrappedError(t *testing.T) {
	t.Parallel()
	err := &api.ExitError{Code: 3, Err: &api.Error{Status: 404, Code: "x", Message: "m"}}
	if got := api.ExitCode(err); got != 3 {
		t.Errorf("ExitCode = %d, want 3", got)
	}
	if got := api.As(err); got.Code != "x" {
		t.Errorf("As = %+v, want the wrapped error", got)
	}
}
