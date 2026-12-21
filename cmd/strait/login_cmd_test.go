package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/strait-dev/cli/internal/credentials"
)

const loginKey = "strait_live_0123456789abcdefSECRETVALUE"

// fakeKeyring is an in-memory OS keychain.
type fakeKeyring struct {
	mu   sync.Mutex
	data map[string]string
	err  error
	sets int
}

func (f *fakeKeyring) Get(_, user string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return "", f.err
	}
	v, ok := f.data[user]
	if !ok {
		return "", credentials.ErrNotFound
	}
	return v, nil
}

func (f *fakeKeyring) Set(_, user, secret string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	if f.data == nil {
		f.data = map[string]string{}
	}
	f.data[user] = secret
	f.sets++
	return nil
}

func (f *fakeKeyring) Delete(_, user string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	if _, ok := f.data[user]; !ok {
		return credentials.ErrNotFound
	}
	delete(f.data, user)
	return nil
}

// rig is one CLI run against fakes: a keychain, a config folder, a browser.
type rig struct {
	t          *testing.T
	keyring    *fakeKeyring
	configDir  string
	configFile string
	vars       map[string]string
	stdin      string
	tty        bool
	browsed    atomic.Int32
}

func newRig(t *testing.T) *rig {
	t.Helper()
	dir := t.TempDir()
	return &rig{t: t, keyring: &fakeKeyring{}, configDir: dir, configFile: filepath.Join(dir, "config.yaml"), vars: map[string]string{}}
}

func (r *rig) run(args ...string) result {
	r.t.Helper()
	env := environment{
		Getenv: func(name string) string { return r.vars[name] },
		Credentials: credentials.New(credentials.Options{
			Getenv: func(name string) string { return r.vars[name] }, Keyring: r.keyring, ConfigDir: r.configDir,
		}),
		OpenBrowser: func(context.Context, string) error { r.browsed.Add(1); return nil },
		Terminal:    func() (bool, bool) { return r.tty, r.tty },
		Sleep:       func(context.Context, time.Duration) error { return nil },
	}
	args = append(append([]string{}, args...), "--config", r.configFile)
	var stdout, stderr bytes.Buffer
	root, state := newRootCommand(args, &stdout, &stderr, env)
	state.stdin = strings.NewReader(r.stdin)
	state.ttyFn = func() bool { return r.tty }
	code := execute(context.Background(), root, state, args, &stdout, &stderr)
	return result{stdout: stdout.String(), stderr: stderr.String(), code: code}
}

// execute is runWith with a prepared root, so a test can set stdin.
func execute(ctx context.Context, root interface{ ExecuteContext(context.Context) error }, state *appState, args []string, stdout, stderr *bytes.Buffer) int {
	if err := root.ExecuteContext(ctx); err != nil {
		return reportError(state, err, args, stdout, stderr)
	}
	return ExitOK
}

// authServer fakes the device-code routes and GET /v2/me.
func authServer(t *testing.T, pendingPolls int, validKey string) (url string, polls, starts *atomic.Int32) {
	t.Helper()
	polls, starts = &atomic.Int32{}, &atomic.Int32{}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v2/device-codes", func(w http.ResponseWriter, _ *http.Request) {
		starts.Add(1)
		respondJSON(t, w, http.StatusOK, map[string]any{
			"device_code": "dev_123", "user_code": "ABCD-EFGH", "verification_url": "/cli/authorize", "expires_in": 600, "interval": 1,
		})
	})
	mux.HandleFunc("POST /v2/device-codes/token", func(w http.ResponseWriter, _ *http.Request) {
		if int(polls.Add(1)) <= pendingPolls {
			respondJSON(t, w, http.StatusBadRequest, map[string]any{"error": "authorization_pending"})
			return
		}
		respondJSON(t, w, http.StatusOK, map[string]any{
			"api_key": validKey, "project_id": "proj_01", "scopes": []string{"runs:read", "runs:write"}, "expires_at": "2027-01-02T03:04:05Z",
		})
	})
	mux.HandleFunc("GET /v2/me", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+validKey {
			respondJSON(t, w, http.StatusUnauthorized, map[string]any{"error": map[string]any{"code": "authentication_required", "message": "invalid api key"}})
			return
		}
		respondJSON(t, w, http.StatusOK, map[string]any{
			"kind": "user", "id": "key_01", "project_id": "proj_01", "environment_id": "env_prod",
			"role": map[string]any{"id": "role_1", "name": "admin"}, "permissions": []string{"runs:read", "runs:write"},
		})
	})
	srv := newTestServer(t, mux)
	return srv.URL, polls, starts
}

func decodeJSON(t *testing.T, out string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, out)
	}
	return m
}

func assertNoSecret(t *testing.T, r result, secrets ...string) {
	t.Helper()
	for _, s := range secrets {
		if strings.Contains(r.stdout, s) || strings.Contains(r.stderr, s) {
			t.Fatalf("output holds the key\nstdout: %s\nstderr: %s", r.stdout, r.stderr)
		}
	}
}

// TestLoginPrintsPermissions covers CLI-001 and CLI-005 through the command.
func TestLoginPrintsPermissions(t *testing.T) {
	t.Parallel()
	url, polls, starts := authServer(t, 2, loginKey)
	r := newRig(t)
	r.tty = true
	res := r.run("login", "--server", url, "--context", "work")
	if res.code != 0 {
		t.Fatalf("exit %d\nstdout: %s\nstderr: %s", res.code, res.stdout, res.stderr)
	}
	if starts.Load() != 1 || polls.Load() != 3 {
		t.Fatalf("starts=%d polls=%d, want 1 and 3", starts.Load(), polls.Load())
	}
	if r.browsed.Load() != 1 {
		t.Fatalf("browser opened %d times", r.browsed.Load())
	}
	if r.keyring.sets != 1 || r.keyring.data["work"] != loginKey {
		t.Fatalf("key not stored once under the context: %+v", r.keyring)
	}
	assertNoSecret(t, res, loginKey)
	if !strings.Contains(res.stderr, "ABCD-EFGH") || !strings.Contains(res.stderr, url+"/cli/authorize") {
		t.Fatalf("stderr lacks the code or the URL: %s", res.stderr)
	}
	for _, want := range []string{"proj_01", "runs:read", "runs:write", "keychain"} {
		if !strings.Contains(res.stderr, want) {
			t.Errorf("stderr lacks %q: %s", want, res.stderr)
		}
	}
	cfg, err := os.ReadFile(r.configFile)
	if err != nil || !strings.Contains(string(cfg), "work") || !strings.Contains(string(cfg), url) {
		t.Fatalf("context not recorded: %v\n%s", err, cfg)
	}
}

func TestLoginJSONOutput(t *testing.T) {
	t.Parallel()
	url, _, _ := authServer(t, 0, loginKey)
	r := newRig(t)
	r.tty = true
	res := r.run("login", "--server", url, "--format", "json")
	if res.code != 0 {
		t.Fatalf("exit %d: %s %s", res.code, res.stdout, res.stderr)
	}
	out := decode(t, res.stdout)
	if out["project_id"] != "proj_01" || out["stored_in"] != "keychain" || out["expires_at"] != "2027-01-02T03:04:05Z" {
		t.Fatalf("unexpected output: %v", out)
	}
	if perms, _ := out["permissions"].([]any); len(perms) != 2 {
		t.Fatalf("permissions: %v", out["permissions"])
	}
	assertNoSecret(t, res, loginKey)
}

func TestLoginFileFallbackWarns(t *testing.T) {
	t.Parallel()
	url, _, _ := authServer(t, 0, loginKey)
	r := newRig(t)
	r.tty = true
	r.keyring.err = credentials.ErrUnavailable
	res := r.run("login", "--server", url, "--format", "json")
	if res.code != 0 {
		t.Fatalf("exit %d: %s %s", res.code, res.stdout, res.stderr)
	}
	out := decode(t, res.stdout)
	if out["stored_in"] != "file" || out["path"] == "" {
		t.Fatalf("unexpected output: %v", out)
	}
	if !strings.Contains(res.stderr, "0600") {
		t.Fatalf("no file warning on stderr: %s", res.stderr)
	}
	assertNoSecret(t, res, loginKey)
}

func TestLoginWithTokenValidatesFirst(t *testing.T) {
	t.Parallel()
	url, starts, _ := authServer(t, 0, loginKey)
	_ = starts
	r := newRig(t)
	r.stdin = loginKey + "\n"
	res := r.run("login", "--with-token", "--server", url)
	if res.code != 0 {
		t.Fatalf("exit %d: %s %s", res.code, res.stdout, res.stderr)
	}
	if r.keyring.data["default"] != loginKey {
		t.Fatalf("key not stored: %+v", r.keyring.data)
	}
	if r.browsed.Load() != 0 {
		t.Fatal("opened a browser")
	}
	out := decode(t, res.stdout)
	if out["project_id"] != "proj_01" || out["stored_in"] != "keychain" {
		t.Fatalf("unexpected output: %v", out)
	}
	assertNoSecret(t, res, loginKey)
}

func TestLoginWithTokenRefusesBadKey(t *testing.T) {
	t.Parallel()
	url, _, _ := authServer(t, 0, loginKey)
	r := newRig(t)
	bad := "strait_live_BADBADBADBADBADBADBAD"
	r.stdin = bad
	res := r.run("login", "--with-token", "--server", url)
	if res.code != ExitAuthError {
		t.Fatalf("exit %d, want %d\n%s %s", res.code, ExitAuthError, res.stdout, res.stderr)
	}
	if len(r.keyring.data) != 0 {
		t.Fatalf("a refused key was stored: %v", r.keyring.data)
	}
	if !strings.Contains(res.stdout, "strait login") {
		t.Fatalf("no login hint: %s", res.stdout)
	}
	assertNoSecret(t, res, bad)
}

func TestLoginWithTokenNeedsStdin(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	res := r.run("login", "--with-token")
	if res.code != ExitConfigError {
		t.Fatalf("exit %d, want %d", res.code, ExitConfigError)
	}
}

// TestNoKeyInCIExits4NoBrowser covers CLI-007 and CLI-D7.
func TestNoKeyInCIExits4NoBrowser(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		tty  bool
		vars map[string]string
	}{
		{name: "no terminal", tty: false},
		{name: "terminal with CI=true", tty: true, vars: map[string]string{"CI": "true"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			url, _, starts := authServer(t, 0, loginKey)
			r := newRig(t)
			r.tty = tt.tty
			r.vars = tt.vars
			res := r.run("login", "--server", url)
			if res.code != ExitAuthError {
				t.Fatalf("exit %d, want %d\n%s %s", res.code, ExitAuthError, res.stdout, res.stderr)
			}
			if r.browsed.Load() != 0 || starts.Load() != 0 {
				t.Fatalf("browser=%d starts=%d, want none", r.browsed.Load(), starts.Load())
			}
			if all := res.stdout + res.stderr; !strings.Contains(all, "STRAIT_API_KEY") {
				t.Fatalf("error does not name STRAIT_API_KEY: %s", all)
			}
			if !tt.tty && !strings.Contains(res.stdout, "login_not_interactive") {
				t.Fatalf("JSON error lacks the code: %s", res.stdout)
			}
			if len(r.keyring.data) != 0 {
				t.Fatal("stored a key")
			}
		})
	}
}

func TestNoKeyCommandExits4(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	res := r.run("whoami")
	if res.code != ExitAuthError || !strings.Contains(res.stdout, "STRAIT_API_KEY") {
		t.Fatalf("exit %d: %s", res.code, res.stdout)
	}
}

func TestLogoutRemoves(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.keyring.data = map[string]string{"default": loginKey, "work": "other-key-0123456789"}
	res := r.run("logout")
	if res.code != 0 {
		t.Fatalf("exit %d: %s %s", res.code, res.stdout, res.stderr)
	}
	if _, ok := r.keyring.data["default"]; ok {
		t.Fatal("key still in the keychain")
	}
	if r.keyring.data["work"] == "" {
		t.Fatal("another context lost its key")
	}
	if again := r.run("logout"); again.code != 0 {
		t.Fatalf("logout with no key exited %d", again.code)
	}
	if res := r.run("logout", "--context", "work"); res.code != 0 || len(r.keyring.data) != 0 {
		t.Fatalf("logout --context work: exit %d, %v", res.code, r.keyring.data)
	}
}

func TestLogoutRemovesFileKey(t *testing.T) {
	t.Parallel()
	url, _, _ := authServer(t, 0, loginKey)
	r := newRig(t)
	r.stdin = loginKey
	r.keyring.err = credentials.ErrUnavailable
	if res := r.run("login", "--with-token", "--server", url); res.code != 0 {
		t.Fatalf("login: %d %s %s", res.code, res.stdout, res.stderr)
	}
	if res := r.run("logout"); res.code != 0 {
		t.Fatalf("logout: %d %s", res.code, res.stderr)
	}
	r.stdin = ""
	if res := r.run("whoami", "--server", url); res.code != ExitAuthError {
		t.Fatalf("whoami after logout exit %d, want %d", res.code, ExitAuthError)
	}
}

func TestWhoamiKeySources(t *testing.T) {
	t.Parallel()
	url, _, _ := authServer(t, 0, loginKey)
	tests := []struct {
		name   string
		setup  func(r *rig)
		source string
	}{
		{name: "env", setup: func(r *rig) { r.vars["STRAIT_API_KEY"] = loginKey }, source: "env"},
		{name: "keychain", setup: func(r *rig) { r.keyring.data = map[string]string{"default": loginKey} }, source: "keychain"},
		{name: "file", setup: func(r *rig) {
			r.keyring.err = credentials.ErrUnavailable
			dir := filepath.Join(r.configDir, "strait")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			data, _ := json.Marshal(map[string]string{"default": loginKey})
			if err := os.WriteFile(filepath.Join(dir, "credentials"), data, 0o600); err != nil {
				t.Fatal(err)
			}
		}, source: "file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			tt.setup(r)
			res := r.run("whoami", "--server", url)
			if res.code != 0 {
				t.Fatalf("exit %d: %s %s", res.code, res.stdout, res.stderr)
			}
			out := decode(t, res.stdout)
			if out["key_source"] != tt.source || out["kind"] != "user" || out["project_id"] != "proj_01" ||
				out["environment_id"] != "env_prod" || out["role"] != "admin" {
				t.Fatalf("unexpected output: %v", out)
			}
			if perms, _ := out["permissions"].([]any); len(perms) != 2 {
				t.Fatalf("permissions: %v", out["permissions"])
			}
			assertNoSecret(t, res, loginKey)
		})
	}
}

func TestWhoamiEnvKeyWinsOverStored(t *testing.T) {
	t.Parallel()
	url, _, _ := authServer(t, 0, loginKey)
	r := newRig(t)
	r.keyring.data = map[string]string{"default": "stale-key-0123456789"}
	r.vars["STRAIT_API_KEY"] = loginKey
	res := r.run("whoami", "--server", url)
	if res.code != 0 || decode(t, res.stdout)["key_source"] != "env" {
		t.Fatalf("exit %d: %s", res.code, res.stdout)
	}
}

func TestWhoami401GivesLoginHint(t *testing.T) {
	t.Parallel()
	url, _, _ := authServer(t, 0, loginKey)
	r := newRig(t)
	stale := "strait_live_STALESTALESTALESTALE"
	r.keyring.data = map[string]string{"default": stale}
	res := r.run("whoami", "--server", url)
	if res.code != ExitAuthError || !strings.Contains(res.stdout, "strait login") {
		t.Fatalf("exit %d: %s", res.code, res.stdout)
	}
	assertNoSecret(t, res, stale)
}

// TestKeyNeverPrinted runs every command that touches a key, in each format,
// and checks that neither stream holds it.
func TestKeyNeverPrinted(t *testing.T) {
	t.Parallel()
	url, _, _ := authServer(t, 1, loginKey)
	for _, format := range []string{"json", "yaml", "table", "csv"} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.tty = true
			for _, args := range [][]string{
				{"login", "--server", url, "--format", format},
				{"whoami", "--server", url, "--format", format, "--debug"},
				{"logout", "--format", format},
				{"whoami", "--server", url, "--format", format},
			} {
				res := r.run(args...)
				assertNoSecret(t, res, loginKey)
			}
			r.vars["STRAIT_API_KEY"] = loginKey
			assertNoSecret(t, r.run("whoami", "--server", url, "--format", format), loginKey)
			r.stdin = loginKey
			assertNoSecret(t, r.run("login", "--with-token", "--server", url, "--format", format), loginKey)
		})
	}
}

func TestLoginCommandsListed(t *testing.T) {
	t.Parallel()
	res := runCLI(t, "commands", "--json")
	var tree struct {
		Commands []struct {
			Path     string `json:"path"`
			NeedsKey bool   `json:"needs_key"`
		} `json:"commands"`
	}
	if err := json.Unmarshal([]byte(res.stdout), &tree); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"strait login": false, "strait logout": false, "strait whoami": true}
	for _, c := range tree.Commands {
		if needs, ok := want[c.Path]; ok {
			if c.NeedsKey != needs {
				t.Errorf("%s needs_key = %v, want %v", c.Path, c.NeedsKey, needs)
			}
			delete(want, c.Path)
		}
	}
	if len(want) != 0 {
		t.Fatalf("commands --json lacks %v", want)
	}
}

// The end-to-end test of `strait login` runs the built binary without a terminal. The override makes the
// device flow interactive for it, even under CI=true, and it is named and used nowhere else.
func TestLoginTestOverrideMakesTheFlowInteractive(t *testing.T) {
	t.Parallel()
	url, polls, starts := authServer(t, 0, loginKey)
	r := newRig(t)
	r.vars = map[string]string{"CI": "true", envTestInteractiveLogin: "1"}
	res := r.run("login", "--server", url)
	if res.code != 0 {
		t.Fatalf("exit %d: %s %s", res.code, res.stdout, res.stderr)
	}
	if starts.Load() != 1 || polls.Load() != 1 || r.browsed.Load() != 1 {
		t.Errorf("starts=%d polls=%d browsed=%d, want 1 each", starts.Load(), polls.Load(), r.browsed.Load())
	}
	assertNoSecret(t, res, loginKey)

	plain := newRig(t)
	plain.vars = map[string]string{"CI": "true"}
	if res := plain.run("login", "--server", url); res.code != ExitAuthError {
		t.Errorf("without the override: exit %d, want 4", res.code)
	}
}

func TestLoginTestOverrideIsNotDocumented(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"login", "--help"}, {"guide"}, {"commands", "--json"}} {
		if res := runCLI(t, args...); strings.Contains(res.stdout+res.stderr, envTestInteractiveLogin) {
			t.Errorf("%v documents the test override", args)
		}
	}
}
