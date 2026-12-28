package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

const testKey = "strait_" + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func decode(t *testing.T, data string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(data), &out); err != nil {
		t.Fatalf("not a JSON object: %v\n%s", err, data)
	}
	return out
}

func errorOf(t *testing.T, r result) map[string]any {
	t.Helper()
	got := decode(t, r.stdout)
	e, ok := got["error"].(map[string]any)
	if !ok {
		t.Fatalf("stdout has no error object: %s", r.stdout)
	}
	return e
}

// TestLaunchCommandList covers CLI-048 for what the base ships: the root lists
// these commands today, and none of the v1 ones.
func TestLaunchCommandList(t *testing.T) {
	t.Parallel()
	root, _ := newRootCommand(nil, nil, nil, osEnvironment())
	got := make([]string, 0, len(root.Commands()))
	for _, c := range root.Commands() {
		got = append(got, c.Name())
	}
	for _, want := range []string{"api", "commands", "guide", "context", "alias", "config", "completion", "version", "login", "logout", "whoami", "runs", "trigger", "events", "dead-letters", "approvals", "init", "dev", "test", "sync", "apply", "diff", "workers"} {
		if !slices.Contains(got, want) {
			t.Errorf("root lacks the %q command; has %v", want, got)
		}
	}
	for _, gone := range []string{"deploy", "jobs", "auth", "extension", "migrate", "tui", "llms", "worker", "endpoint", "billing", "analytics", "export"} {
		if slices.Contains(got, gone) {
			t.Errorf("root still has the v1 command %q", gone)
		}
	}
}

func TestCommandsJSONShape(t *testing.T) {
	t.Parallel()
	r := runCLI(t, "commands", "--json")
	if r.code != 0 || r.stderr != "" {
		t.Fatalf("exit %d, stderr %q", r.code, r.stderr)
	}
	var tree struct {
		Name        string `json:"name"`
		GlobalFlags []struct {
			Name string `json:"name"`
		} `json:"global_flags"`
		ExitCodes []struct {
			Code int    `json:"code"`
			Name string `json:"name"`
		} `json:"exit_codes"`
		Commands []struct {
			Path     string `json:"path"`
			Short    string `json:"short"`
			NeedsKey bool   `json:"needs_key"`
			Args     []struct {
				Name     string `json:"name"`
				Required bool   `json:"required"`
			} `json:"args"`
			Flags []struct {
				Name    string `json:"name"`
				Type    string `json:"type"`
				Default string `json:"default"`
			} `json:"flags"`
		} `json:"commands"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &tree); err != nil {
		t.Fatalf("not JSON: %v", err)
	}
	if tree.Name != "strait" || len(tree.ExitCodes) != 11 {
		t.Errorf("name %q, %d exit codes", tree.Name, len(tree.ExitCodes))
	}
	global := make([]string, 0, len(tree.GlobalFlags))
	for _, f := range tree.GlobalFlags {
		global = append(global, f.Name)
	}
	for _, want := range []string{"format", "quiet", "project", "context"} {
		if !slices.Contains(global, want) {
			t.Errorf("global flags %v lack %q", global, want)
		}
	}
	paths := map[string]int{}
	for i, c := range tree.Commands {
		paths[c.Path] = i
		if c.Short == "" {
			t.Errorf("%s has no short text", c.Path)
		}
	}
	call, ok := paths["strait api call"]
	if !ok {
		t.Fatalf("no 'strait api call' in %v", paths)
	}
	c := tree.Commands[call]
	if !c.NeedsKey || len(c.Args) != 1 || c.Args[0].Name != "operation-id" || !c.Args[0].Required {
		t.Errorf("api call = %+v", c)
	}
	flagTypes := map[string]string{}
	for _, f := range c.Flags {
		flagTypes[f.Name] = f.Type
	}
	if flagTypes["param"] != "stringArray" || flagTypes["paginate"] != "bool" || flagTypes["input"] != "string" || flagTypes["idempotency-key"] != "string" {
		t.Errorf("api call flags = %v", flagTypes)
	}
	if list := tree.Commands[paths["strait api list"]]; list.NeedsKey {
		t.Error("api list needs no key")
	}
	if tree.Commands[paths["strait guide"]].NeedsKey || tree.Commands[paths["strait commands"]].NeedsKey {
		t.Error("guide and commands need no key")
	}
}

func TestCommandsNeedsNoNetworkOrKey(t *testing.T) {
	t.Parallel()
	r := runCLIEnv(t, map[string]string{"STRAIT_SERVER": "http://127.0.0.1:1"}, "commands")
	if r.code != 0 || !strings.Contains(r.stdout, "strait api call") {
		t.Errorf("exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
}

func TestGuide(t *testing.T) {
	t.Parallel()
	r := runCLI(t, "guide")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	for _, want := range []string{"# Strait guide", "strait commands --json", "strait api describe", "dev --detach", "trigger", "sync", "apply", "STRAIT_API_KEY", `"error"`} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("guide lacks %q", want)
		}
	}
	if strings.ContainsAny(r.stdout, "\u2014\u2013") {
		t.Error("guide holds an em or en dash")
	}
	j := runCLI(t, "guide", "--format", "json")
	if got, _ := decode(t, j.stdout)["guide"].(string); !strings.HasPrefix(got, "# Strait guide") {
		t.Errorf("guide --format json = %.60s", j.stdout)
	}
}

func TestVersionHonorsFormat(t *testing.T) {
	t.Parallel()
	r := runCLI(t, "version", "--format", "json")
	got := decode(t, r.stdout)
	if r.code != 0 || got["version"] != version || got["go"] == "" {
		t.Errorf("exit %d, version output %v", r.code, got)
	}
	if short := runCLI(t, "version", "--short"); strings.TrimSpace(short.stdout) != version {
		t.Errorf("--short = %q", short.stdout)
	}
	yaml := runCLI(t, "version", "--format", "yaml")
	if !strings.Contains(yaml.stdout, "version: ") {
		t.Errorf("yaml = %q", yaml.stdout)
	}
}

func TestVersionCheckServer(t *testing.T) {
	t.Parallel()
	srv := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		respondJSON(t, w, 200, map[string]string{"status": "ok", "version": "2.1.0", "api_version": "2", "min_cli_version": "99.0.0"})
	}))
	r := runCLI(t, "version", "--check-server", "--server", srv.URL, "--format", "json")
	server, _ := decode(t, r.stdout)["server"].(map[string]any)
	if r.code != 0 || !isTrue(server["reachable"]) || !isFalse(server["compatible"]) || !strings.Contains(server["hint"].(string), "upgrade") {
		t.Errorf("exit %d, server %v", r.code, server)
	}
}

func TestUnknownCommandAndFlagAreUsageErrors(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"nope"}, {"api", "nope"}, {"version", "--bogus"}, {"api", "describe"}, {"context", "use"}} {
		r := runCLI(t, args...)
		e := errorOf(t, r)
		if r.code != ExitConfigError || e["code"] != "usage" || e["hint"] == "" || r.stderr != "" {
			t.Errorf("%v: exit %d, error %v, stderr %q; want exit 3, code usage, a hint, empty stderr", args, r.code, e, r.stderr)
		}
	}
}

func TestAPIList(t *testing.T) {
	t.Parallel()
	r := runCLI(t, "api", "list", "--filter", "TRIGGER-JOB")
	var rows []map[string]any
	if err := json.Unmarshal([]byte(r.stdout), &rows); err != nil || r.code != 0 {
		t.Fatalf("exit %d, %v\n%s", r.code, err, r.stdout)
	}
	var found map[string]any
	for _, row := range rows {
		if row["id"] == "trigger-job" {
			found = row
		}
	}
	if found == nil || found["method"] != "POST" || found["permission"] == "" || len(rows) > 3 {
		t.Errorf("rows = %v", rows)
	}
	all := runCLI(t, "api", "list")
	if err := json.Unmarshal([]byte(all.stdout), &rows); err != nil || len(rows) < 300 {
		t.Errorf("api list gave %d rows (%v)", len(rows), err)
	}
	none := runCLI(t, "api", "list", "--filter", "zzzz-no-such")
	if strings.TrimSpace(none.stdout) != "[]" {
		t.Errorf("no match = %q, want []", none.stdout)
	}
}

func TestAPIDescribe(t *testing.T) {
	t.Parallel()
	r := runCLI(t, "api", "describe", "trigger-job")
	got := decode(t, r.stdout)
	if r.code != 0 || got["id"] != "trigger-job" || got["request_schema"] == nil || got["parameters"] == nil || got["responses"] == nil {
		t.Errorf("exit %d, %.200s", r.code, r.stdout)
	}
	bad := runCLI(t, "api", "describe", "trigger-jo")
	if e := errorOf(t, bad); bad.code != ExitConfigError || !strings.Contains(e["message"].(string), "did you mean") {
		t.Errorf("exit %d, error %v", bad.code, e)
	}
}

func TestAPICallSendsKeyProjectAndBody(t *testing.T) {
	t.Parallel()
	var gotAuth, gotProject, gotIdem, gotBody, gotPath string
	srv := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotProject, gotIdem, gotPath = r.Header.Get("Authorization"), r.Header.Get("X-Project-Id"), r.Header.Get("Idempotency-Key"), r.URL.Path
		var b strings.Builder
		buf := make([]byte, 512)
		for {
			n, err := r.Body.Read(buf)
			b.Write(buf[:n])
			if err != nil {
				break
			}
		}
		gotBody = b.String()
		respondJSON(t, w, 201, map[string]any{"id": "run_01"})
	}))
	r := runCLIEnv(t, map[string]string{"STRAIT_API_KEY": testKey, "STRAIT_SERVER": srv.URL},
		"api", "call", "trigger-job", "-p", "job_id=job_1", "-f", "payload.n=3", "-f", "priority=2", "--project", "proj_9", "--idempotency-key", "ik_7")
	if r.code != 0 || decode(t, r.stdout)["id"] != "run_01" {
		t.Fatalf("exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
	if gotAuth != "Bearer "+testKey || gotProject != "proj_9" || gotIdem != "ik_7" || gotPath != "/v2/jobs/job_1/trigger" {
		t.Errorf("auth %q, project %q, idempotency %q, path %q", gotAuth, gotProject, gotIdem, gotPath)
	}
	body := decode(t, gotBody)
	if body["priority"] != float64(2) || body["payload"].(map[string]any)["n"] != float64(3) {
		t.Errorf("body = %s", gotBody)
	}
}

func TestAPICallPaginate(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	srv := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Query().Get("cursor") == "" {
			respondJSON(t, w, 200, map[string]any{"data": []map[string]string{{"id": "run_1"}, {"id": "run_2"}}, "has_more": true, "next_cursor": "c2"})
			return
		}
		respondJSON(t, w, 200, map[string]any{"data": []map[string]string{{"id": "run_3"}}, "has_more": false})
	}))
	env := map[string]string{"STRAIT_API_KEY": testKey, "STRAIT_SERVER": srv.URL}
	r := runCLIEnv(t, env, "api", "call", "list-runs", "--paginate")
	var items []map[string]string
	if err := json.Unmarshal([]byte(r.stdout), &items); err != nil || len(items) != 3 || calls.Load() != 2 {
		t.Errorf("items %v (%v), %d calls\n%s", items, err, calls.Load(), r.stdout)
	}
	quiet := runCLIEnv(t, env, "api", "call", "list-runs", "--paginate", "--quiet")
	if strings.TrimSpace(quiet.stdout) != "run_1\nrun_2\nrun_3" {
		t.Errorf("--quiet = %q", quiet.stdout)
	}
}

func TestAPICallTakesNoURL(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"https://evil.example/v2/me", "/v2/me", "../x"} {
		r := runCLIEnv(t, map[string]string{"STRAIT_API_KEY": testKey}, "api", "call", id)
		e := errorOf(t, r)
		if r.code != ExitConfigError || e["code"] != "usage" || !strings.Contains(e["message"].(string), "operation id") {
			t.Errorf("%q: exit %d, error %v", id, r.code, e)
		}
	}
}

func TestAPICallNoKeyExits4(t *testing.T) {
	t.Parallel()
	r := runCLI(t, "api", "call", "get-run", "-p", "run_id=run_1")
	e := errorOf(t, r)
	if r.code != ExitAuthError || e["code"] != "authentication_required" || !strings.Contains(e["hint"].(string), "STRAIT_API_KEY") {
		t.Errorf("exit %d, error %v", r.code, e)
	}
}

func TestAPICallOperationWithoutPermissionNeedsNoKey(t *testing.T) {
	t.Parallel()
	var sawAuth atomic.Bool
	srv := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuth.Store(r.Header.Get("Authorization") != "")
		respondJSON(t, w, 200, map[string]string{"status": "ok"})
	}))
	r := runCLIEnv(t, map[string]string{"STRAIT_SERVER": srv.URL}, "api", "call", "health-check")
	if r.code != 0 || sawAuth.Load() || decode(t, r.stdout)["status"] != "ok" {
		t.Errorf("exit %d, stdout %q, auth sent %v", r.code, r.stdout, sawAuth.Load())
	}
}

func TestAPICallValidationNamesFieldAndSendsNothing(t *testing.T) {
	t.Parallel()
	var hit atomic.Bool
	srv := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hit.Store(true)
		respondJSON(t, w, 200, map[string]any{})
	}))
	env := map[string]string{"STRAIT_API_KEY": testKey, "STRAIT_SERVER": srv.URL}
	r := runCLIEnv(t, env, "api", "call", "create-environment", "-f", "name=qa")
	e := errorOf(t, r)
	if r.code != ExitValidation || e["code"] != "validation_failed" || e["field"] != "slug" || !strings.Contains(e["hint"].(string), "strait api describe create-environment") || hit.Load() {
		t.Errorf("exit %d, error %v, server hit %v", r.code, e, hit.Load())
	}
	r = runCLIEnv(t, env, "api", "call", "create-environment", "-f", "name=qa", "-f", "slug=qa", "-f", "bogus=1")
	if e := errorOf(t, r); r.code != ExitValidation || e["field"] != "bogus" {
		t.Errorf("unknown field: exit %d, error %v", r.code, e)
	}
}

// TestJSONErrorShapeAndExitCodes covers CLI-009 through the whole CLI.
func TestJSONErrorShapeAndExitCodes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		status   int
		code     string
		wantExit int
	}{
		{"not found", 404, "not_found", ExitNotFound},
		{"unauthorized", 401, "authentication_required", ExitAuthError},
		{"conflict", 409, "invalid_run_status", ExitConflict},
		{"validation", 422, "validation_failed", ExitValidation},
		{"server", 500, "internal_error", ExitServerError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				respondJSON(t, w, tc.status, map[string]any{"error": map[string]any{"code": tc.code, "message": "boom"}, "request_id": "req_5"})
			}))
			env := map[string]string{"STRAIT_API_KEY": testKey, "STRAIT_SERVER": srv.URL}
			r := runCLIEnv(t, env, "api", "call", "get-run", "-p", "run_id=run_1")
			e := errorOf(t, r)
			if r.code != tc.wantExit || e["code"] != tc.code || e["message"] != "boom" || e["request_id"] != "req_5" || r.stderr != "" {
				t.Errorf("exit %d, error %v, stderr %q", r.code, e, r.stderr)
			}
		})
	}
}

func TestErrorIsOneStyledLineOnStderrWithATableFormat(t *testing.T) {
	t.Parallel()
	srv := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		respondJSON(t, w, 404, map[string]any{"error": map[string]any{"code": "not_found", "message": "run not found"}})
	}))
	env := map[string]string{"STRAIT_API_KEY": testKey, "STRAIT_SERVER": srv.URL, "NO_COLOR": "1"}
	r := runCLIEnv(t, env, "api", "call", "get-run", "-p", "run_id=run_1", "--format", "table")
	line := strings.TrimSuffix(r.stderr, "\n")
	if r.code != ExitNotFound || r.stdout != "" || strings.Contains(line, "\n") || !strings.Contains(line, "run not found") || !strings.Contains(line, "hint:") {
		t.Errorf("exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
}

func TestV1ServerHint(t *testing.T) {
	t.Parallel()
	srv := newTestServer(t, http.NotFoundHandler())
	env := map[string]string{"STRAIT_API_KEY": testKey, "STRAIT_SERVER": srv.URL}
	r := runCLIEnv(t, env, "api", "call", "get-me")
	if e := errorOf(t, r); r.code != ExitNotFound || !strings.Contains(e["hint"].(string), "CLI 0.1.x") {
		t.Errorf("exit %d, error %v", r.code, e)
	}
}

// TestUpgradeMessage covers CLI-010 through the whole CLI: a call that fails because the CLI is too old says so.
func TestUpgradeMessage(t *testing.T) {
	t.Parallel()
	srv := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			respondJSON(t, w, 200, map[string]string{"status": "ok", "min_cli_version": "99.0.0"})
			return
		}
		respondJSON(t, w, 422, map[string]any{"error": map[string]any{"code": "validation_failed", "message": "unknown field"}})
	}))
	env := map[string]string{"STRAIT_API_KEY": testKey, "STRAIT_SERVER": srv.URL}
	r := runCLIEnv(t, env, "api", "call", "get-run", "-p", "run_id=run_1")
	e := errorOf(t, r)
	if r.code != ExitConfigError || e["code"] != "upgrade_required" || !strings.Contains(e["message"].(string), "upgrade") {
		t.Errorf("exit %d, error %v", r.code, e)
	}
}

// TestOutputHasNoSecret covers SEC-045 through the whole CLI.
func TestOutputHasNoSecret(t *testing.T) {
	t.Parallel()
	newKey := "strait_" + strings.Repeat("9f", 32)
	srv := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/me" {
			respondJSON(t, w, 401, map[string]any{"error": map[string]any{"code": "authentication_required", "message": "key " + testKey + " is revoked"}})
			return
		}
		respondJSON(t, w, 201, map[string]any{"id": "key_1", "key": newKey})
	}))
	env := map[string]string{"STRAIT_API_KEY": testKey, "STRAIT_SERVER": srv.URL}
	hidden := runCLIEnv(t, env, "api", "call", "create-api-key", "-f", "name=ci", "-f", `scopes=["runs:read"]`)
	if strings.Contains(hidden.stdout+hidden.stderr, newKey) || !strings.Contains(hidden.stdout, "[redacted]") {
		t.Errorf("the new key was printed: %s", hidden.stdout)
	}
	shown := runCLIEnv(t, env, "api", "call", "create-api-key", "-f", "name=ci", "-f", `scopes=["runs:read"]`, "--reveal")
	if !strings.Contains(shown.stdout, newKey) {
		t.Errorf("--reveal did not print the key: %s", shown.stdout)
	}
	failed := runCLIEnv(t, env, "api", "call", "get-me")
	if strings.Contains(failed.stdout+failed.stderr, testKey) {
		t.Errorf("an error printed the key in use: %s", failed.stdout)
	}
}

func TestDebugNeverPrintsTheKey(t *testing.T) {
	t.Parallel()
	srv := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		respondJSON(t, w, 200, map[string]any{"id": "usr_1"})
	}))
	r := runCLIEnv(t, map[string]string{"STRAIT_API_KEY": testKey, "STRAIT_SERVER": srv.URL}, "api", "call", "get-me", "--debug")
	if !strings.Contains(r.stderr, "GET /v2/me -> 200") || strings.Contains(r.stdout+r.stderr, testKey) {
		t.Errorf("stderr = %q", r.stderr)
	}
}
