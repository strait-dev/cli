package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"github.com/strait-dev/cli/internal/api"
	"github.com/strait-dev/cli/internal/app"
	"github.com/strait-dev/cli/internal/localstack"
	"github.com/strait-dev/cli/internal/output"
	straitsync "github.com/strait-dev/cli/internal/sync"
)

// Names of the variables that connect an app to a Strait server. `dev` sets all
// of them from its own local stack and `test` removes all of them, so neither the
// key of the user nor any other server ever reaches the app of the project.
const (
	envAPIKey        = "STRAIT_API_KEY" //nolint:gosec // G101: the name of a variable, not a credential
	envAPIURL        = "STRAIT_API_URL"
	envWorkerAddr    = "STRAIT_WORKER_ADDR"
	envSigningSecret = "STRAIT_SIGNING_SECRET"
	envTest          = "STRAIT_TEST"
	envDevImage      = "STRAIT_DEV_IMAGE"
)

// connectionEnv lists the variables of the server connection.
var connectionEnv = []string{envAPIKey, envAPIURL, envWorkerAddr, envSigningSecret}

// scriptRunner runs one script of the project. app.App.Run is the real one.
type scriptRunner func(ctx context.Context, a app.App, script string, env []string, stdout, stderr io.Writer) error

// devEnv is what the developer loop commands take from the machine: the options
// of the local stack (docker, state folder), the project folder and the way
// scripts run. The zero value is the real machine; tests fill it.
type devEnv struct {
	// Stack is the template of localstack.Options; the flags are laid over it.
	Stack localstack.Options
	// Dir is the project folder. Empty means the current folder.
	Dir string
	// RunScript runs a package.json script. Nil runs it with the package manager.
	RunScript scriptRunner
	// AppSettle is how long `dev --detach` waits to see the app end at once. Zero means 300ms.
	AppSettle time.Duration
	// AppGrace is how long `dev stop` waits after SIGTERM before it kills the app. Zero means app.DefaultStopGrace.
	AppGrace time.Duration
	// RegisterApp syncs the app to the local server. Nil waits for the app and calls the server's sync route.
	RegisterApp func(ctx context.Context, stack *localstack.Stack, u devAppURL, wait time.Duration) (straitsync.Report, error)
	// WaitWorker waits for the worker of a worker app to connect and returns its id. Nil asks the local server.
	WaitWorker func(ctx context.Context, stack *localstack.Stack, wait time.Duration) (string, error)
	// ResyncEvery is how often the foreground `dev` syncs the app again. Zero means devResyncEvery.
	ResyncEvery time.Duration
	// FreePort finds a port for the app. Nil means a free port of this machine.
	FreePort func() (int, error)
}

func (d devEnv) projectDir() (string, error) {
	if d.Dir != "" {
		return d.Dir, nil
	}
	dir, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("find the current folder: %w", err)
	}
	return dir, nil
}

func (d devEnv) run(ctx context.Context, a app.App, script string, env []string, stdout, stderr io.Writer) error {
	if d.RunScript != nil {
		return d.RunScript(ctx, a, script, env, stdout, stderr)
	}
	return a.Run(ctx, script, env, stdout, stderr)
}

// devError gives an error of the local stack its code, message and hint as the
// error of the CLI. Other errors pass through. A stack that is not running is a
// not found (5) and one that already runs is a conflict (6).
func devError(err error) error {
	var le *localstack.Error
	if !errors.As(err, &le) {
		return err
	}
	code := api.ExitGeneralError
	switch le.Code {
	case localstack.CodeNoStack:
		code = api.ExitNotFound
	case localstack.CodeAlreadyRunning:
		code = api.ExitConflict
	}
	return &api.ExitError{Code: code, Err: &api.Error{Code: le.Code, Message: le.Error(), Hint: le.Hint}}
}

// asMap turns a value into a generic JSON object, so every output format renders
// it the same way whatever its Go shape.
func asMap(v any) (map[string]any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encode output: %w", err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("decode output: %w", err)
	}
	return out, nil
}

// maxPendingLine is how much of a line without a line break is held before it is
// written out anyway.
const maxPendingLine = 64 << 10

// redactWriter writes whole lines to w with keys and secrets replaced, by their
// known shapes and by the exact values in secrets. It is safe for the two
// streams of one process to share it.
type redactWriter struct {
	mu      sync.Mutex
	w       io.Writer
	secrets []string
	pending []byte
}

func newRedactWriter(w io.Writer, secrets ...string) *redactWriter {
	return &redactWriter{w: w, secrets: secrets}
}

// Write implements io.Writer. It reports all of p as written even when the
// underlying writer fails, so a broken pipe does not kill the app.
func (r *redactWriter) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pending = append(r.pending, p...)
	for {
		i := bytes.IndexByte(r.pending, '\n')
		if i < 0 {
			break
		}
		r.emit(r.pending[:i+1])
		r.pending = r.pending[i+1:]
	}
	if len(r.pending) > maxPendingLine {
		r.emit(r.pending)
		r.pending = nil
	}
	return len(p), nil
}

// Flush writes the last line, which may have no line break.
func (r *redactWriter) Flush() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.pending) > 0 {
		r.emit(r.pending)
		r.pending = nil
	}
}

func (r *redactWriter) emit(line []byte) {
	_, _ = r.w.Write(output.RedactBytes(line, r.secrets...))
}
