package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/spf13/pflag"
)

func ciEnv(url string) map[string]string {
	return map[string]string{"STRAIT_SERVER": url, "STRAIT_API_KEY": "key_test"}
}

func errorBody(t *testing.T, r result) map[string]any {
	t.Helper()
	var env struct {
		Error map[string]any `json:"error"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &env); err != nil || env.Error == nil {
		t.Fatalf("stdout is not an error body: %q (%v)", r.stdout, err)
	}
	return env.Error
}

func TestSyncHasNoCanaryFlag(t *testing.T) {
	t.Parallel()
	root, _ := newRootCommand(nil, nil, nil, osEnvironment())
	cmd, _, err := root.Find([]string{"sync"})
	if err != nil || cmd.Name() != "sync" {
		t.Fatalf("no sync command: %v", err)
	}
	cmd.Flags().VisitAll(func(f *pflag.Flag) {
		if strings.Contains(strings.ToLower(f.Name), "canary") {
			t.Errorf("sync has the flag --%s, CLI-040 says no canary", f.Name)
		}
	})
	r := runCLIEnv(t, ciEnv("http://127.0.0.1:1"), "sync", "--url", "https://a.example.com", "--env", "production", "--canary")
	if r.code != ExitConfigError {
		t.Fatalf("--canary exit = %d, want 3; stdout %q", r.code, r.stdout)
	}
}

func syncServer(t *testing.T, status int, body any, calls *atomic.Int32) string {
	t.Helper()
	return newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls != nil {
			calls.Add(1)
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v2/endpoints/sync" {
			respondJSON(t, w, http.StatusNotFound, map[string]any{"error": map[string]any{"code": "not_found", "message": "no route"}})
			return
		}
		respondJSON(t, w, status, body)
	})).URL
}

func TestSyncCommandCreatedThenUnchanged(t *testing.T) {
	t.Parallel()
	answer := map[string]any{
		"code_version": "abc123", "url": "https://a.example.com", "status": "created",
		"workflows":         []map[string]string{{"slug": "welcome", "status": "created"}},
		"jobs":              []map[string]string{},
		"missing_workflows": []string{"old-flow"},
	}
	args := []string{"sync", "--url", "https://a.example.com", "--env", "production"}
	r := runCLIEnv(t, ciEnv(syncServer(t, http.StatusOK, answer, nil)), args...)
	if r.code != 0 {
		t.Fatalf("exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(r.stdout), &got); err != nil {
		t.Fatalf("stdout: %v: %q", err, r.stdout)
	}
	if !isTrue(got["changed"]) || got["code_version"] != "abc123" || got["environment"] != "production" {
		t.Fatalf("output = %v", got)
	}
	if !strings.Contains(r.stderr, "they stay on the server") {
		t.Fatalf("stderr lacks the missing-workflows line: %q", r.stderr)
	}

	answer["status"], answer["missing_workflows"] = "unchanged", []string{}
	answer["workflows"] = []map[string]string{{"slug": "welcome", "status": "unchanged"}}
	r = runCLIEnv(t, ciEnv(syncServer(t, http.StatusOK, answer, nil)), args...)
	if r.code != 0 || !strings.Contains(r.stdout, `"changed": false`) {
		t.Fatalf("unchanged: exit %d stdout %q", r.code, r.stdout)
	}
}

func TestSyncCommandNotSupported(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusNotFound, http.StatusMethodNotAllowed} {
		srv := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "nope", status) }))
		r := runCLIEnv(t, ciEnv(srv.URL), "sync", "--url", "https://a.example.com", "--env", "production")
		body := errorBody(t, r)
		if body["code"] != "sync_not_supported" || r.code != ExitServerError || !strings.Contains(body["hint"].(string), "sync route") {
			t.Fatalf("status %d: exit %d body %v", status, r.code, body)
		}
	}
}

func TestSyncCommandNeedsKeyAndFlags(t *testing.T) {
	t.Parallel()
	r := runCLIEnv(t, map[string]string{"STRAIT_SERVER": "http://127.0.0.1:1"}, "sync", "--url", "https://a.example.com", "--env", "production")
	if r.code != ExitAuthError {
		t.Fatalf("no key: exit %d", r.code)
	}
	r = runCLIEnv(t, ciEnv("http://127.0.0.1:1"), "sync", "--env", "production")
	if r.code != ExitConfigError {
		t.Fatalf("no --url: exit %d", r.code)
	}
}

// bundleServer fakes check-bundle and apply-bundle. checkStatus 200 answers the diff.
type bundleServer struct {
	checks, applies atomic.Int32
	applyBody       atomic.Value // map[string]any
	applyKey        atomic.Value // string
	checkBody       atomic.Value // map[string]any
}

func (b *bundleServer) start(t *testing.T, checkStatus int, checkAnswer any, applyStatus int) string {
	t.Helper()
	return newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch r.URL.Path {
		case "/v2/bundles/check":
			b.checks.Add(1)
			b.checkBody.Store(body)
			respondJSON(t, w, checkStatus, checkAnswer)
		case "/v2/bundles/apply":
			b.applies.Add(1)
			b.applyBody.Store(body)
			b.applyKey.Store(r.Header.Get("Idempotency-Key"))
			if applyStatus != http.StatusOK {
				respondJSON(t, w, applyStatus, map[string]any{"error": map[string]any{"code": "conflict", "message": "the project changed since the check"}})
				return
			}
			respondJSON(t, w, applyStatus, map[string]any{
				"checksum": "cs_1", "created": 1, "updated": 1, "skipped": 1, "failed": 0, "diff": []any{},
				"applied": []map[string]string{{"action": "CREATE", "resource_type": "schedule", "id": "sch_1", "slug": "nightly"}},
			})
		default:
			respondJSON(t, w, http.StatusNotFound, map[string]any{"error": map[string]any{"code": "not_found", "message": "no route"}})
		}
	})).URL
}

func goodCheck() map[string]any {
	return map[string]any{
		"checksum": "cs_1", "created": 1, "updated": 1, "skipped": 1, "failed": 0,
		"diff": []map[string]any{
			{"action": "CREATE", "resource_type": "schedule", "slug": "nightly", "path": "resources.schedules[0]", "desired_digest": "d1", "fields": []string{}},
			{"action": "UPDATE", "resource_type": "job", "slug": "resize", "path": "resources.jobs[1]", "desired_digest": "d2", "fields": []string{"timeout_secs", "retry_policy"}},
			{"action": "SKIP", "resource_type": "environment", "slug": "production", "path": "resources.environments[0]", "desired_digest": "d3", "fields": []string{}},
		},
	}
}

func writeBundle(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "strait.bundle.yaml")
	if err := os.WriteFile(path, []byte("version: 1\nresources:\n  schedules: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDiffPrintsActionsAndFields(t *testing.T) {
	t.Parallel()
	var bs bundleServer
	url := bs.start(t, http.StatusOK, goodCheck(), http.StatusOK)
	r := runCLIEnv(t, ciEnv(url), "diff", writeBundle(t), "--env", "production")
	if r.code != 0 {
		t.Fatalf("exit %d: %q %q", r.code, r.stdout, r.stderr)
	}
	var out struct {
		Checksum string `json:"checksum"`
		Created  int    `json:"created"`
		Diff     []struct {
			Action string   `json:"action"`
			Path   string   `json:"path"`
			Fields []string `json:"fields"`
		} `json:"diff"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &out); err != nil {
		t.Fatalf("stdout: %v: %q", err, r.stdout)
	}
	actions := []string{out.Diff[0].Action, out.Diff[1].Action, out.Diff[2].Action}
	if !slices.Equal(actions, []string{"CREATE", "UPDATE", "SKIP"}) || !slices.Equal(out.Diff[1].Fields, []string{"timeout_secs", "retry_policy"}) || out.Checksum != "cs_1" {
		t.Fatalf("out = %+v", out)
	}
	if bs.applies.Load() != 0 {
		t.Fatal("diff must never apply")
	}
	sent, _ := bs.checkBody.Load().(map[string]any)
	if !strings.Contains(sent["bundle"].(string), "schedules") {
		t.Fatalf("the bundle text was not sent: %v", sent)
	}
}

func TestApplyBundleCheckNamesPath(t *testing.T) {
	t.Parallel()
	problems := map[string]any{"error": map[string]any{
		"code": "validation_failed", "message": "the bundle has problems",
		"details": []string{"resources.schedules[2].cron (line 14): is not a cron expression", "resources.jobs[0].slug: is required"},
	}}
	for _, cmd := range []string{"diff", "apply"} {
		var bs bundleServer
		url := bs.start(t, http.StatusUnprocessableEntity, problems, http.StatusOK)
		r := runCLIEnv(t, ciEnv(url), cmd, writeBundle(t))
		body := errorBody(t, r)
		msg, _ := body["message"].(string)
		if r.code != ExitValidation || body["field"] != "resources.schedules[2].cron" ||
			!strings.Contains(msg, "resources.schedules[2].cron") || !strings.Contains(msg, "resources.jobs[0].slug") {
			t.Fatalf("%s: exit %d body %v", cmd, r.code, body)
		}
		if bs.applies.Load() != 0 {
			t.Fatalf("%s applied a bundle with problems", cmd)
		}
	}
}

func TestApplySendsChecksumOfTheCheck(t *testing.T) {
	t.Parallel()
	var bs bundleServer
	url := bs.start(t, http.StatusOK, goodCheck(), http.StatusOK)
	r := runCLIEnv(t, ciEnv(url), "apply", writeBundle(t), "--env", "production", "--yes")
	if r.code != 0 {
		t.Fatalf("exit %d: %q %q", r.code, r.stdout, r.stderr)
	}
	body, _ := bs.applyBody.Load().(map[string]any)
	if bs.applies.Load() != 1 || body["checksum"] != "cs_1" || !strings.Contains(body["bundle"].(string), "version: 1") {
		t.Fatalf("applies %d body %v", bs.applies.Load(), body)
	}
	if key, _ := bs.applyKey.Load().(string); !strings.HasPrefix(key, "apply_") {
		t.Fatalf("apply sent Idempotency-Key %q", key)
	}
	if !strings.Contains(r.stdout, `"applied": true`) || !strings.Contains(r.stdout, "CREATE schedule nightly") {
		t.Fatalf("stdout = %q", r.stdout)
	}
}

func TestApplyNeedsYesWithoutTerminal(t *testing.T) {
	t.Parallel()
	var bs bundleServer
	url := bs.start(t, http.StatusOK, goodCheck(), http.StatusOK)
	r := runCLIEnv(t, ciEnv(url), "apply", writeBundle(t))
	body := errorBody(t, r)
	if r.code != ExitConfigError || !strings.Contains(body["hint"].(string), "--yes") {
		t.Fatalf("exit %d body %v", r.code, body)
	}
	if bs.applies.Load() != 0 {
		t.Fatal("apply wrote without --yes")
	}
	if !strings.Contains(r.stderr, "CREATE") {
		t.Fatalf("the diff should still be shown on stderr: %q", r.stderr)
	}
}

func TestApplyNothingToApplyAndConflict(t *testing.T) {
	t.Parallel()
	same := map[string]any{"checksum": "cs_0", "created": 0, "updated": 0, "skipped": 2, "failed": 0, "diff": []any{}}
	var bs bundleServer
	r := runCLIEnv(t, ciEnv(bs.start(t, http.StatusOK, same, http.StatusOK)), "apply", writeBundle(t), "--yes", "--format", "json")
	if r.code != 0 || bs.applies.Load() != 0 {
		t.Fatalf("nothing to apply: exit %d applies %d", r.code, bs.applies.Load())
	}
	// `strait apply --yes --format json | jq` must work: the sentence goes to stderr, stdout is the JSON alone.
	var parsed map[string]any
	if err := json.Unmarshal([]byte(r.stdout), &parsed); err != nil {
		t.Fatalf("stdout is not JSON alone: %v\n%q", err, r.stdout)
	}
	if !strings.Contains(r.stderr, "nothing to apply") {
		t.Fatalf("stderr = %q, want the nothing-to-apply sentence", r.stderr)
	}

	var bs2 bundleServer
	r = runCLIEnv(t, ciEnv(bs2.start(t, http.StatusOK, goodCheck(), http.StatusConflict)), "apply", writeBundle(t), "--yes")
	body := errorBody(t, r)
	if r.code != ExitConflict || !strings.Contains(body["hint"].(string), "strait diff") {
		t.Fatalf("exit %d body %v", r.code, body)
	}
}

func TestReadBundleDefaultsInOrder(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if _, _, err := readBundle(dir, nil); err == nil {
		t.Fatal("an empty folder has no bundle")
	}
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("strait.bundle.json", `{"a":1}`)
	if name, _, err := readBundle(dir, nil); err != nil || name != "strait.bundle.json" {
		t.Fatalf("name %q err %v", name, err)
	}
	write("strait.bundle.yml", "a: 1\n")
	if name, _, _ := readBundle(dir, nil); name != "strait.bundle.yml" {
		t.Fatalf("yml must come before json, got %q", name)
	}
	write("strait.bundle.yaml", "a: 2\n")
	if name, text, _ := readBundle(dir, nil); name != "strait.bundle.yaml" || text != "a: 2\n" {
		t.Fatalf("yaml must come first, got %q", name)
	}
	write("empty.yaml", "  \n")
	if _, _, err := readBundle(dir, []string{filepath.Join(dir, "empty.yaml")}); err == nil {
		t.Fatal("an empty file is refused")
	}
	if _, _, err := readBundle(dir, []string{filepath.Join(dir, "missing.yaml")}); err == nil {
		t.Fatal("a named file that is missing is an error")
	}
}

// syncBodyServer answers every sync with answer and keeps the last body it got.
func syncBodyServer(t *testing.T, status int, answer any, got *atomic.Value) string {
	t.Helper()
	return newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		got.Store(body)
		respondJSON(t, w, status, answer)
	})).URL
}

func TestSyncWithSigningSecretSendsItAndNeverPrintsIt(t *testing.T) {
	t.Parallel()
	secret := "whsec_" + strings.Repeat("a1", 20)
	answer := map[string]any{
		"code_version": "abc123", "url": "https://a.example.com", "status": "created",
		"workflows": []map[string]string{}, "jobs": []map[string]string{}, "missing_workflows": []string{},
	}
	args := []string{"sync", "--url", "https://a.example.com", "--env", "production"}
	tests := []struct {
		name     string
		withFlag bool
		wantSent bool
	}{
		{"flag sends the variable", true, true},
		{"variable alone sends nothing", false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var got atomic.Value
			env := ciEnv(syncBodyServer(t, http.StatusOK, answer, &got))
			env["STRAIT_SIGNING_SECRET"] = secret
			run := args
			if tt.withFlag {
				run = append(slices.Clone(args), "--with-signing-secret")
			}
			r := runCLIEnv(t, env, run...)
			if r.code != 0 {
				t.Fatalf("exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
			}
			body, _ := got.Load().(map[string]any)
			if sent, ok := body["signing_secret"]; ok != tt.wantSent || (tt.wantSent && sent != secret) {
				t.Fatalf("body = %v, want the secret sent: %v", body, tt.wantSent)
			}
			if strings.Contains(r.stdout+r.stderr, secret) {
				t.Fatal("the signing secret was printed")
			}
		})
	}
}

func TestSyncWithSigningSecretNeedsTheVariable(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	url := syncServer(t, http.StatusOK, map[string]any{}, &calls)
	r := runCLIEnv(t, ciEnv(url), "sync", "--url", "https://a.example.com", "--env", "production", "--with-signing-secret")
	if r.code != ExitConfigError || calls.Load() != 0 || !strings.Contains(errorBody(t, r)["hint"].(string), "STRAIT_SIGNING_SECRET") {
		t.Fatalf("exit %d, calls %d, stdout %q", r.code, calls.Load(), r.stdout)
	}
}

func TestSyncRefusalNeverEchoesTheSigningSecret(t *testing.T) {
	t.Parallel()
	secret := strings.Repeat("z", 40)
	var got atomic.Value
	refusal := map[string]any{"error": map[string]any{"code": "describe_signature_invalid", "message": "endpoint refused secret " + secret}}
	env := ciEnv(syncBodyServer(t, http.StatusBadGateway, refusal, &got))
	env["STRAIT_SIGNING_SECRET"] = secret
	r := runCLIEnv(t, env, "sync", "--url", "https://a.example.com", "--env", "production", "--with-signing-secret")
	if r.code != ExitServerError || strings.Contains(r.stdout+r.stderr, secret) {
		t.Fatalf("exit %d, output holds the secret: %v", r.code, strings.Contains(r.stdout+r.stderr, secret))
	}
	if !strings.Contains(errorBody(t, r)["hint"].(string), "--with-signing-secret") {
		t.Fatalf("hint does not name the flag: %q", r.stdout)
	}
}
