package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/strait-dev/cli/internal/credentials"
)

// result is what one run of the CLI printed and returned.
type result struct {
	stdout, stderr string
	code           int
}

// runCLI runs the CLI with args against an isolated config, with no terminal
// and no stored key, and returns what it wrote. Tests need no process-wide swap.
func runCLI(t *testing.T, args ...string) result {
	t.Helper()
	return runCLIEnv(t, nil, args...)
}

// runCLIEnv is runCLI with environment variables set for the run.
func runCLIEnv(t *testing.T, vars map[string]string, args ...string) result {
	t.Helper()
	env := environment{
		Getenv:      func(name string) string { return vars[name] },
		Credentials: credentials.New(credentials.Options{Getenv: func(name string) string { return vars[name] }, Keyring: &fakeKeyring{}, ConfigDir: t.TempDir()}),
	}
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	args = append(append([]string{}, args...), "--config", configPath)
	var stdout, stderr bytes.Buffer
	code := runWith(context.Background(), args, &stdout, &stderr, env)
	return result{stdout: stdout.String(), stderr: stderr.String(), code: code}
}

// newTestServer creates an httptest.Server and registers cleanup.
func newTestServer(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv
}

// respondJSON writes v as JSON with the given status code.
func respondJSON(t *testing.T, w http.ResponseWriter, status int, v any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		t.Errorf("respondJSON: %v", err)
	}
}

// captureStateOutput runs fn and returns whatever was written to state's
// in-memory stdout buffer. The buffer is reset before fn runs.
func captureStateOutput(t *testing.T, state *appState, fn func()) string {
	t.Helper()
	if state.stdout == nil {
		state.stdout = &bytes.Buffer{}
	}
	buf, ok := state.stdout.(*bytes.Buffer)
	if !ok {
		t.Fatalf("captureStateOutput: state.stdout is %T, want *bytes.Buffer", state.stdout)
	}
	buf.Reset()
	fn()
	return buf.String()
}

// isTrue reports whether a decoded JSON value is the boolean true.
func isTrue(v any) bool {
	b, ok := v.(bool)
	return ok && b
}

// isFalse reports whether a decoded JSON value is the boolean false.
func isFalse(v any) bool {
	b, ok := v.(bool)
	return ok && !b
}
