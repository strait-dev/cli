package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/strait-dev/cli/internal/app"
	"github.com/strait-dev/cli/internal/credentials"
	"github.com/strait-dev/cli/internal/localstack"
	straitsync "github.com/strait-dev/cli/internal/sync"
)

const (
	localKey    = "strait_" + "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
	storedKey   = "strait_" + "ffeeddccbbaa99887766554433221100ffeeddccbbaa99887766554433221100"
	envKeyValue = "strait_" + "abababababababababababababababababababababababababababababababab"
)

// fakeDocker answers the docker CLI and records every call.
type fakeDocker struct {
	mu       sync.Mutex
	calls    []localstack.Command
	liveStop []bool
	missing  bool
	removed  bool
	logLine  string
	// onStop, when set, runs at the first stop or rm of a container.
	onStop func()
}

func (f *fakeDocker) Run(ctx context.Context, c localstack.Command) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, c)
	switch c.Args[0] {
	case "version":
		if f.missing {
			return nil, fmt.Errorf("run docker version: %w", exec.ErrNotFound)
		}
		return []byte("29.0.0\n"), nil
	case "exec":
		if len(c.Args) > 3 && c.Args[3] == "ping" {
			return []byte("PONG\n"), nil
		}
	case "inspect":
		return []byte("running\n"), nil
	case "ps":
		if f.removed {
			return nil, nil
		}
		return []byte("strait-dev-server\trunning\nstrait-dev-postgres\trunning\nstrait-dev-redis\trunning\n"), nil
	case "stop", "rm":
		if f.onStop != nil {
			f.onStop()
			f.onStop = nil
		}
		f.liveStop = append(f.liveStop, ctx.Err() == nil)
		if c.Args[0] == "rm" && slices.Contains(c.Args, "strait-dev-server") {
			f.removed = true
		}
	case "logs":
		if c.Stdout != nil {
			_, _ = io.WriteString(c.Stdout, f.logLine)
		}
	}
	return nil, nil
}

// text is every argument and every environment entry of every docker call.
func (f *fakeDocker) text() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var b strings.Builder
	for _, c := range f.calls {
		b.WriteString(strings.Join(c.Args, " "))
		b.WriteString(" ")
		b.WriteString(strings.Join(c.Env, " "))
		b.WriteString("\n")
	}
	return b.String()
}

func (f *fakeDocker) has(sub string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.ContainsFunc(f.calls, func(c localstack.Command) bool { return strings.Contains(strings.Join(c.Args, " "), sub) })
}

func (f *fakeDocker) started() bool { return f.has("run -d --name strait-dev-server") }

type okTransport struct{}

func (okTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: r, Header: http.Header{}}, nil
}

type fixedSeeder struct{}

func (fixedSeeder) Seed(context.Context, localstack.SeedTarget) (localstack.Seed, error) {
	return localstack.Seed{ProjectID: "proj_local", Key: localstack.NewSecret(localKey)}, nil
}

// devRig is the machine of one run: a fake docker, a state folder and a project folder.
type devRig struct {
	docker   *fakeDocker
	stateDir string
	dir      string
	script   scriptRunner
	// secrets, when set, keeps the stack's key out of dev.json as the real CLI does.
	secrets localstack.SecretStore
	// appSettle is how long dev --detach waits to see the app end at once.
	appSettle time.Duration
	// registrar stands in for the sync of the app to the local server.
	registrar *fakeRegistrar
	// worker stands in for the worker of a worker app connecting to the local server.
	worker *fakeWorker
}

// fakeWorker answers a wait for a worker with id, or with err when set, and counts the waits.
type fakeWorker struct {
	id    string
	err   error
	waits atomic.Int32
}

func (f *fakeWorker) wait(_ context.Context, _ *localstack.Stack, _ time.Duration) (string, error) {
	f.waits.Add(1)
	return f.id, f.err
}

// fakeRegistrar records each registration of the app and answers with report, or err when set.
type fakeRegistrar struct {
	mu     sync.Mutex
	urls   []devAppURL
	report straitsync.Report
	// repeat answers every call after the first, as a server answers a sync of the same code.
	repeat *straitsync.Report
	err    error
}

func (f *fakeRegistrar) register(_ context.Context, _ *localstack.Stack, u devAppURL, _ time.Duration) (straitsync.Report, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.urls = append(f.urls, u)
	if f.err != nil {
		return straitsync.Report{}, f.err
	}
	if f.repeat != nil && len(f.urls) > 1 {
		return *f.repeat, nil
	}
	return f.report, nil
}

func (f *fakeRegistrar) calls() []devAppURL {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.urls)
}

// fakeAppPort is the free port the rig gives the app.
const fakeAppPort = 4321

func newDevRig(t *testing.T, packageJSON string) *devRig {
	t.Helper()
	dir := t.TempDir()
	if packageJSON != "" {
		if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(packageJSON), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return &devRig{
		docker: &fakeDocker{}, stateDir: filepath.Join(t.TempDir(), "state"), dir: dir, worker: &fakeWorker{id: "wkr_test"},
		registrar: &fakeRegistrar{report: straitsync.Report{
			Environment: devSyncEnvironment, CodeVersion: "sha256:abc", Status: straitsync.StatusCreated,
			Workflows: []straitsync.Change{{Slug: "hello", Status: straitsync.StatusCreated}},
		}, repeat: &straitsync.Report{
			Environment: devSyncEnvironment, CodeVersion: "sha256:abc", Status: straitsync.StatusUnchanged,
			Workflows: []straitsync.Change{{Slug: "hello", Status: straitsync.StatusUnchanged}},
		}},
	}
}

func (r *devRig) env() devEnv {
	return devEnv{
		Stack: localstack.Options{
			Runner: r.docker, StateDir: r.stateDir, Seeder: fixedSeeder{},
			HTTPClient:   &http.Client{Transport: okTransport{}},
			PollInterval: time.Millisecond, ReadyTimeout: 5 * time.Second, Secrets: r.secrets,
		},
		Dir:         r.dir,
		RunScript:   r.script,
		AppSettle:   r.appSettle,
		RegisterApp: r.registrar.register,
		WaitWorker:  r.worker.wait,
		ResyncEvery: time.Millisecond,
		FreePort:    func() (int, error) { return fakeAppPort, nil },
	}
}

// run is runWith with the machine of the rig and a stored key and an environment key set.
func (r *devRig) run(ctx context.Context, t *testing.T, vars map[string]string, args ...string) result {
	t.Helper()
	return runWithDev(ctx, t, r.env(), vars, nil, args...)
}

func runWithDev(ctx context.Context, t *testing.T, dev devEnv, vars map[string]string, tweak func(*appState), args ...string) result {
	t.Helper()
	getenv := func(name string) string { return vars[name] }
	env := environment{
		Getenv: getenv,
		Credentials: credentials.New(credentials.Options{
			Getenv:    getenv,
			Keyring:   &fakeKeyring{data: map[string]string{"default": storedKey}},
			ConfigDir: t.TempDir(),
		}),
	}
	args = append([]string{"--config", filepath.Join(t.TempDir(), "config.yaml")}, args...)
	var stdout, stderr bytes.Buffer
	root, state := newRootCommand(args, &stdout, &stderr, env)
	state.dev = dev
	if tweak != nil {
		tweak(state)
	}
	code := ExitOK
	if err := root.ExecuteContext(ctx); err != nil {
		code = reportError(state, err, args, &stdout, &stderr)
	}
	return result{stdout: stdout.String(), stderr: stderr.String(), code: code}
}

const devPackage = `{"name":"demo","scripts":{"dev":"node server.js","test":"vitest run"}}`

var userVars = map[string]string{"STRAIT_API_KEY": envKeyValue}

func TestInitEmptyFolder(t *testing.T) {
	t.Parallel()
	dest := filepath.Join(t.TempDir(), "demo")
	r := runCLI(t, "init", dest, "--host", "express", "--name", "demo")
	if r.code != 0 {
		t.Fatalf("exit %d: %s%s", r.code, r.stdout, r.stderr)
	}
	got := decode(t, r.stdout)
	created, _ := got["created"].([]any)
	if len(created) == 0 {
		t.Fatalf("report lists no created file: %s", r.stdout)
	}
	for _, key := range []string{"updated", "skipped"} {
		if _, ok := got[key].([]any); !ok {
			t.Errorf("report has no %q array: %s", key, r.stdout)
		}
	}
	if next, _ := got["next"].(string); !strings.Contains(next, "strait dev") {
		t.Errorf("next = %q, want a hint to run strait dev", next)
	}
	for _, f := range []string{"package.json", "AGENTS.md"} {
		if _, err := os.Stat(filepath.Join(dest, f)); err != nil {
			t.Errorf("init did not write %s: %v", f, err)
		}
	}

	again := runCLI(t, "init", dest, "--host", "express", "--name", "demo")
	if again.code != 0 {
		t.Fatalf("second init exit %d: %s", again.code, again.stdout)
	}
	if c, _ := decode(t, again.stdout)["created"].([]any); len(c) != 0 {
		t.Errorf("second init created %v", c)
	}
}

func TestInitWithoutHostAndTerminalExits3(t *testing.T) {
	t.Parallel()
	r := runCLI(t, "init", t.TempDir())
	if r.code != ExitConfigError {
		t.Fatalf("exit %d, want 3: %s", r.code, r.stdout)
	}
	e := errorOf(t, r)
	hint, _ := e["hint"].(string)
	for _, host := range []string{"vercel", "cloudflare", "express", "lambda", "netlify"} {
		if !strings.Contains(hint, host) {
			t.Errorf("hint %q lacks the host %s", hint, host)
		}
	}
}

func TestInitAsksOnATerminal(t *testing.T) {
	t.Parallel()
	dest := t.TempDir()
	r := runWithDev(t.Context(), t, devEnv{}, nil, func(s *appState) {
		s.ttyFn = func() bool { return true }
		s.stdin = strings.NewReader("express\n")
	}, "init", dest, "--format", "json")
	if r.code != 0 {
		t.Fatalf("exit %d: %s%s", r.code, r.stdout, r.stderr)
	}
	if !strings.Contains(r.stderr, "Where will the code run?") {
		t.Errorf("no question on stderr: %q", r.stderr)
	}
	if got, _ := decode(t, r.stdout)["host"].(string); got != "express" {
		t.Errorf("host = %q, want express", got)
	}
}

func TestInitUnknownHostExits3(t *testing.T) {
	t.Parallel()
	r := runCLI(t, "init", t.TempDir(), "--host", "heroku")
	if r.code != ExitConfigError {
		t.Fatalf("exit %d, want 3: %s", r.code, r.stdout)
	}
}

func TestDevLoopCommandsNeedNoKey(t *testing.T) {
	t.Parallel()
	r := runCLI(t, "commands", "--json")
	var tree struct {
		Commands []struct {
			Path     string `json:"path"`
			NeedsKey bool   `json:"needs_key"`
		} `json:"commands"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &tree); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, c := range tree.Commands {
		for _, p := range []string{"strait init", "strait dev", "strait dev status", "strait dev logs", "strait dev stop", "strait test"} {
			if c.Path == p {
				seen[p] = true
				if c.NeedsKey {
					t.Errorf("%s is marked as needing a key", p)
				}
			}
		}
	}
	if len(seen) != 6 {
		t.Errorf("commands --json lists %v", seen)
	}
}

func TestDevNeverSendsStoredKey(t *testing.T) {
	t.Parallel()
	rig := newDevRig(t, devPackage)
	var gotEnv []string
	var gotDrop []string
	rig.script = func(_ context.Context, a app.App, script string, env []string, stdout, _ io.Writer) error {
		gotEnv, gotDrop = env, a.DropEnv
		if script != "dev" {
			return fmt.Errorf("ran script %q", script)
		}
		// An app that echoes its environment: the output must not show the secrets.
		_, _ = io.WriteString(stdout, strings.Join(env, "\n")+"\n")
		return nil
	}
	r := rig.run(t.Context(), t, userVars, "dev")
	if r.code != 0 {
		t.Fatalf("exit %d: %s%s", r.code, r.stdout, r.stderr)
	}
	if !rig.docker.started() {
		t.Fatal("the stack was not started")
	}
	appEnv := strings.Join(gotEnv, "\n")
	if !strings.Contains(appEnv, "STRAIT_API_KEY="+localKey) {
		t.Errorf("the app does not get the local key: %q", gotEnv)
	}
	for _, name := range connectionEnv {
		if !slices.Contains(gotDrop, name) {
			t.Errorf("%s is not dropped from the inherited environment of the app", name)
		}
	}
	signing := ""
	for _, kv := range gotEnv {
		if v, ok := strings.CutPrefix(kv, "STRAIT_SIGNING_SECRET="); ok {
			signing = v
		}
	}
	if signing == "" {
		t.Fatal("the app gets no signing secret")
	}
	for name, secret := range map[string]string{"STRAIT_API_KEY of the environment": envKeyValue, "stored key": storedKey} {
		for where, text := range map[string]string{"docker": rig.docker.text(), "app env": appEnv, "stdout": r.stdout, "stderr": r.stderr} {
			if strings.Contains(text, secret) {
				t.Errorf("the %s reaches %s", name, where)
			}
		}
	}
	for name, secret := range map[string]string{"local key": localKey, "signing secret": signing} {
		for where, text := range map[string]string{"docker args": rig.docker.text(), "stdout": r.stdout, "stderr": r.stderr} {
			if strings.Contains(text, secret) {
				t.Errorf("the %s reaches %s", name, where)
			}
		}
	}
	if !strings.Contains(r.stderr, "[redacted]") {
		t.Errorf("the echoed environment was not redacted: %q", r.stderr)
	}
	for _, want := range []string{"http://127.0.0.1:", "proj_local"} {
		if !strings.Contains(r.stderr, want) {
			t.Errorf("stderr lacks %q: %q", want, r.stderr)
		}
	}
}

func TestDevDockerMissing(t *testing.T) {
	t.Parallel()
	rig := newDevRig(t, devPackage)
	rig.docker.missing = true
	ran := false
	rig.script = func(context.Context, app.App, string, []string, io.Writer, io.Writer) error {
		ran = true
		return nil
	}
	r := rig.run(t.Context(), t, nil, "dev")
	if r.code != ExitGeneralError {
		t.Fatalf("exit %d, want 1: %s", r.code, r.stdout)
	}
	e := errorOf(t, r)
	if e["code"] != localstack.CodeDockerMissing || e["hint"] == "" {
		t.Errorf("error = %v, want code %s and a hint", e, localstack.CodeDockerMissing)
	}
	if ran {
		t.Error("the app ran without a stack")
	}
}

func TestDevPortInUse(t *testing.T) {
	t.Parallel()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	port := l.Addr().(*net.TCPAddr).Port
	rig := newDevRig(t, devPackage)
	r := rig.run(t.Context(), t, nil, "dev", "--detach", "--api-port", strconv.Itoa(port))
	if r.code != ExitGeneralError {
		t.Fatalf("exit %d, want 1: %s", r.code, r.stdout)
	}
	e := errorOf(t, r)
	if e["code"] != localstack.CodePortInUse || e["hint"] == "" {
		t.Errorf("error = %v, want code %s and a hint", e, localstack.CodePortInUse)
	}
	if rig.docker.started() {
		t.Error("docker started a container although the port is in use")
	}
}

func TestDevAppExits(t *testing.T) {
	t.Parallel()
	rig := newDevRig(t, devPackage)
	rig.script = func(_ context.Context, _ app.App, _ string, _ []string, _, _ io.Writer) error {
		return &app.ExitError{Script: "dev", Code: 7, Err: errors.New("exit status 7")}
	}
	r := rig.run(t.Context(), t, nil, "dev")
	if r.code != 7 {
		t.Fatalf("exit %d, want the app's 7: %s%s", r.code, r.stdout, r.stderr)
	}
	if e := errorOf(t, r); e["code"] != "dev_app_exited" {
		t.Errorf("error code = %v", e["code"])
	}
	for _, want := range []string{"stop --time", "network rm"} {
		if !rig.docker.has(want) {
			t.Errorf("the stack was not stopped: no docker %q", want)
		}
	}
	if _, err := os.Stat(filepath.Join(rig.stateDir, "dev.json")); !os.IsNotExist(err) {
		t.Errorf("the state file is still there: %v", err)
	}
}

func TestDevAppExitsCleanlyStopsStack(t *testing.T) {
	t.Parallel()
	rig := newDevRig(t, devPackage)
	rig.script = func(context.Context, app.App, string, []string, io.Writer, io.Writer) error { return nil }
	r := rig.run(t.Context(), t, nil, "dev")
	if r.code != 0 {
		t.Fatalf("exit %d: %s%s", r.code, r.stdout, r.stderr)
	}
	if !rig.docker.has("network rm") {
		t.Error("the stack was not stopped")
	}
}

func TestDevCtrlCDrainsWithALiveContext(t *testing.T) {
	t.Parallel()
	rig := newDevRig(t, devPackage)
	ctx, cancel := context.WithCancel(t.Context())
	rig.script = func(_ context.Context, _ app.App, _ string, _ []string, _, _ io.Writer) error {
		cancel() // Ctrl-C
		return &app.ExitError{Script: "dev", Code: 143, Err: context.Canceled}
	}
	r := rig.run(ctx, t, nil, "dev")
	if r.code != 0 {
		t.Fatalf("exit %d, want 0 after Ctrl-C: %s%s", r.code, r.stdout, r.stderr)
	}
	rig.docker.mu.Lock()
	defer rig.docker.mu.Unlock()
	if len(rig.docker.liveStop) == 0 {
		t.Fatal("the stack was not stopped")
	}
	for i, live := range rig.docker.liveStop {
		if !live {
			t.Errorf("stop call %d ran with the cancelled context, so the drain would be cut", i)
		}
	}
}

func TestDevWithoutDevScriptExits3(t *testing.T) {
	t.Parallel()
	rig := newDevRig(t, `{"name":"demo","scripts":{"build":"tsc"}}`)
	r := rig.run(t.Context(), t, nil, "dev")
	if r.code != ExitConfigError {
		t.Fatalf("exit %d, want 3: %s", r.code, r.stdout)
	}
	if rig.docker.started() {
		t.Error("the stack started for a project that cannot run")
	}
}

func TestDevDetachStatusLogsStop(t *testing.T) {
	t.Parallel()
	rig := newDevRig(t, "")
	rig.docker.logLine = "server ready with " + localKey + "\n"

	up := rig.run(t.Context(), t, userVars, "dev", "--detach", "--no-app", "--image", "strait-server:test")
	if up.code != 0 {
		t.Fatalf("detach exit %d: %s%s", up.code, up.stdout, up.stderr)
	}
	got := decode(t, up.stdout)
	if !isTrue(got["running"]) || got["project_id"] != "proj_local" || got["image"] != "strait-server:test" {
		t.Errorf("detach status = %s", up.stdout)
	}
	if !strings.HasPrefix(fmt.Sprint(got["api_url"]), "http://127.0.0.1:") {
		t.Errorf("api_url = %v", got["api_url"])
	}
	if _, err := os.Stat(filepath.Join(rig.stateDir, "dev.json")); err != nil {
		t.Fatalf("no state file after detach: %v", err)
	}

	status := rig.run(t.Context(), t, nil, "dev", "status")
	if status.code != 0 || !isTrue(decode(t, status.stdout)["running"]) {
		t.Fatalf("status exit %d: %s", status.code, status.stdout)
	}

	logs := rig.run(t.Context(), t, nil, "dev", "logs")
	if logs.code != 0 || !strings.Contains(logs.stdout, "server ready") {
		t.Fatalf("logs exit %d: %q", logs.code, logs.stdout)
	}
	if strings.Contains(logs.stdout, localKey) {
		t.Errorf("the log shows the key: %q", logs.stdout)
	}

	stop := rig.run(t.Context(), t, nil, "dev", "stop")
	if stop.code != 0 || !isTrue(decode(t, stop.stdout)["stopped"]) {
		t.Fatalf("stop exit %d: %s%s", stop.code, stop.stdout, stop.stderr)
	}
	if _, err := os.Stat(filepath.Join(rig.stateDir, "dev.json")); !os.IsNotExist(err) {
		t.Errorf("the state file survives dev stop: %v", err)
	}

	gone := rig.run(t.Context(), t, nil, "dev", "status")
	if gone.code != ExitNotFound {
		t.Fatalf("status without a stack: exit %d, want 5", gone.code)
	}
	if e := errorOf(t, gone); e["code"] != localstack.CodeNoStack || e["hint"] == "" {
		t.Errorf("error = %v", e)
	}
}

func TestDevOutputHasNoSecret(t *testing.T) {
	t.Parallel()
	rig := newDevRig(t, devPackage)
	rig.docker.logLine = "key " + localKey + " signing esec_" + strings.Repeat("ab", 32) + "\n"
	rig.script = func(_ context.Context, _ app.App, _ string, env []string, stdout, stderr io.Writer) error {
		_, _ = io.WriteString(stdout, strings.Join(env, " ")+"\n")
		_, _ = io.WriteString(stderr, "Authorization: Bearer "+localKey+"\n")
		return nil
	}
	runs := map[string]result{
		"dev":    rig.run(t.Context(), t, userVars, "dev"),
		"detach": rig.run(t.Context(), t, userVars, "dev", "--detach", "--no-app"),
		"status": rig.run(t.Context(), t, userVars, "dev", "status"),
		"logs":   rig.run(t.Context(), t, userVars, "dev", "logs"),
	}
	for name, r := range runs {
		for _, text := range []string{r.stdout, r.stderr} {
			for _, secret := range []string{localKey, storedKey, envKeyValue, "esec_"} {
				if strings.Contains(text, secret) {
					t.Errorf("%s output holds %q: %s", name, secret, text)
				}
			}
		}
	}
}

// fakeNPM puts an npm on PATH that records its arguments and environment and exits
// with $FAKE_EXIT. It returns the file the records go to.
func fakeNPM(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	record := filepath.Join(t.TempDir(), "record")
	script := "#!/bin/sh\n{ echo \"args: $*\"; env; } > \"$FAKE_RECORD\"\necho \"tests ran\"\nexit \"${FAKE_EXIT:-0}\"\n"
	if err := os.WriteFile(filepath.Join(bin, "npm"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_RECORD", record)
	return record
}

func TestTestPassesExitCode(t *testing.T) {
	for _, code := range []int{0, 1, 3, 42} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			fakeNPM(t)
			t.Setenv("FAKE_EXIT", strconv.Itoa(code))
			rig := newDevRig(t, devPackage)
			r := rig.run(t.Context(), t, nil, "test")
			if r.code != code {
				t.Fatalf("exit %d, want %d: %s%s", r.code, code, r.stdout, r.stderr)
			}
			if !strings.Contains(r.stdout, "tests ran") {
				t.Errorf("the script's output is not passed through: %q", r.stdout)
			}
			if code != 0 && strings.Contains(r.stdout, `"error"`) {
				t.Errorf("a failing script gets an error object of ours: %s", r.stdout)
			}
		})
	}
}

func TestTestRunsWithoutKeyOrServer(t *testing.T) {
	record := fakeNPM(t)
	for _, name := range connectionEnv {
		t.Setenv(name, "from-the-user-"+name)
	}
	t.Setenv("STRAIT_API_KEY", envKeyValue)
	rig := newDevRig(t, devPackage)
	r := rig.run(t.Context(), t, userVars, "test", "--", "-t", "my workflow")
	if r.code != 0 {
		t.Fatalf("exit %d: %s%s", r.code, r.stdout, r.stderr)
	}
	raw, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(raw), "\n")
	if lines[0] != "args: run test -- -t my workflow" {
		t.Errorf("the script got %q", lines[0])
	}
	env := map[string]string{}
	for _, l := range lines[1:] {
		if k, v, ok := strings.Cut(l, "="); ok {
			env[k] = v
		}
	}
	if env["STRAIT_TEST"] != "1" {
		t.Errorf("STRAIT_TEST = %q, want 1", env["STRAIT_TEST"])
	}
	for _, name := range connectionEnv {
		if _, ok := env[name]; ok {
			t.Errorf("%s reaches the test script", name)
		}
	}
	if rig.docker.started() || len(rig.docker.calls) > 0 {
		t.Error("test used docker")
	}
}

func TestTestWithoutScriptExits3(t *testing.T) {
	t.Parallel()
	for name, pkg := range map[string]string{
		"no test script":  `{"name":"demo","scripts":{"dev":"x"}}`,
		"no package.json": "",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newDevRig(t, pkg).run(t.Context(), t, nil, "test")
			if r.code != ExitConfigError {
				t.Fatalf("exit %d, want 3: %s", r.code, r.stdout)
			}
			if errorOf(t, r)["hint"] == "" {
				t.Error("no hint")
			}
		})
	}
}

func TestTestRefusesLooseArguments(t *testing.T) {
	t.Parallel()
	r := newDevRig(t, devPackage).run(t.Context(), t, nil, "test", "-t", "x")
	if r.code != ExitConfigError {
		t.Fatalf("exit %d, want 3: %s", r.code, r.stdout)
	}
}
