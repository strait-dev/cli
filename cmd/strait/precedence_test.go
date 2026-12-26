package main

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/strait-dev/cli/internal/credentials"
)

// runWithConfig runs the CLI with the config file at configPath and the environment vars.
func runWithConfig(t *testing.T, configPath string, vars map[string]string, args ...string) result {
	t.Helper()
	env := environment{
		Getenv:      func(name string) string { return vars[name] },
		Credentials: credentials.New(credentials.Options{Getenv: func(name string) string { return vars[name] }, Keyring: &fakeKeyring{}, ConfigDir: t.TempDir()}),
	}
	var stdout, stderr bytes.Buffer
	code := runWith(context.Background(), append(append([]string{}, args...), "--config", configPath), &stdout, &stderr, env)
	return result{stdout: stdout.String(), stderr: stderr.String(), code: code}
}

// keyServer answers /v2/me and counts the calls that carried the key.
func keyServer(t *testing.T, calls *atomic.Int32) string {
	t.Helper()
	return newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("Authorization"), "key_env") {
			calls.Add(1)
		}
		respondJSON(t, w, http.StatusOK, map[string]any{"kind": "api_key", "project_id": "proj_1"})
	})).URL
}

// TestEnvironmentWinsOverTheConfigFile proves a config file, and its active context, cannot send a command
// whose environment sets STRAIT_SERVER and STRAIT_API_KEY to another server.
func TestEnvironmentWinsOverTheConfigFile(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		config string
	}{
		{"server of the file", "server: %s\napi_key: key_file\n"},
		{"server of the active context", "active_context: prod\ncontexts:\n  prod:\n    server: %s\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var good, other atomic.Int32
			goodURL, otherURL := keyServer(t, &good), keyServer(t, &other)
			path := filepath.Join(t.TempDir(), ".strait.yaml")
			if err := os.WriteFile(path, []byte(strings.ReplaceAll(tt.config, "%s", otherURL)), 0o600); err != nil {
				t.Fatal(err)
			}
			r := runWithConfig(t, path, map[string]string{"STRAIT_SERVER": goodURL, "STRAIT_API_KEY": "key_env"}, "whoami")
			if r.code != 0 {
				t.Fatalf("exit %d: %s%s", r.code, r.stdout, r.stderr)
			}
			if good.Load() == 0 || other.Load() != 0 {
				t.Fatalf("calls with the key: environment server %d, config server %d; want only the environment's", good.Load(), other.Load())
			}
		})
	}
}

// TestAnUnknownContextIsRefused proves a context that --context or STRAIT_CONTEXT names and the config lacks
// exits 3, except for login, which makes it.
func TestAnUnknownContextIsRefused(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("contexts:\n  prod:\n    server: https://api.example\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		vars map[string]string
		args []string
		want int
	}{
		{"flag", nil, []string{"whoami", "--context", "prdo"}, ExitConfigError},
		{"environment", map[string]string{"STRAIT_CONTEXT": "prdo"}, []string{"whoami"}, ExitConfigError},
		{"context list still runs", map[string]string{"STRAIT_CONTEXT": "prdo"}, []string{"context", "list"}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := runWithConfig(t, path, tt.vars, tt.args...)
			if r.code != tt.want {
				t.Fatalf("exit %d, want %d: %s%s", r.code, tt.want, r.stdout, r.stderr)
			}
			if tt.want == ExitConfigError && !strings.Contains(r.stdout+r.stderr, "prdo") {
				t.Errorf("the error does not name the context: %s%s", r.stdout, r.stderr)
			}
		})
	}
}

// TestContextCreateFlagsAreNotTheGlobalOnes proves the --format, --server and --project of `context create`
// set the context and leave the output alone: off a terminal the answer is still JSON.
func TestContextCreateFlagsAreNotTheGlobalOnes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		args []string
	}{
		{"format", []string{"--format", "yaml"}},
		{"format and server", []string{"--format", "csv", "--server", "https://api.example", "--project", "proj_1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "config.yaml")
			r := runWithConfig(t, path, nil, append([]string{"context", "create", "prod"}, tt.args...)...)
			wantExit(t, r, 0)
			row := decodeObject(t, r.stdout)
			if row["name"] != "prod" || row["format"] != tt.args[1] {
				t.Errorf("row = %v, want the context prod with format %s", row, tt.args[1])
			}
			saved, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(saved), "format: "+tt.args[1]) {
				t.Errorf("config = %s, want the format of the context", saved)
			}
		})
	}
}
