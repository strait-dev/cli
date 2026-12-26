package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/strait-dev/cli/internal/api"
	"github.com/strait-dev/cli/internal/app"
	cliconfig "github.com/strait-dev/cli/internal/config"
	"github.com/strait-dev/cli/internal/localstack"
)

func TestResolveAppURL(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		file       string
		flag, port string
		wantLocal  string
		wantServer string
		wantEnv    string
		wantUsage  bool
	}{
		{
			name: "a free port given to the app", wantLocal: "http://localhost:4321/api/strait",
			wantServer: "http://host.docker.internal:4321/api/strait", wantEnv: "PORT=4321",
		},
		{
			name: "PORT already set", port: "5000", wantLocal: "http://localhost:5000/api/strait",
			wantServer: "http://host.docker.internal:5000/api/strait",
		},
		{
			name: "a wrangler project", file: "wrangler.jsonc", wantLocal: "http://localhost:8787/api/strait",
			wantServer: "http://host.docker.internal:8787/api/strait",
		},
		{
			name: "a Netlify project", file: "netlify.toml", wantLocal: "http://localhost:8888/api/strait",
			wantServer: "http://host.docker.internal:8888/api/strait",
		},
		{
			name: "--app-url on this machine", flag: "http://127.0.0.1:9000/hooks/strait",
			wantLocal: "http://127.0.0.1:9000/hooks/strait", wantServer: "http://host.docker.internal:9000/hooks/strait",
		},
		{
			name: "--app-url elsewhere is kept", flag: "https://tunnel.example.com/api/strait",
			wantLocal: "https://tunnel.example.com/api/strait", wantServer: "https://tunnel.example.com/api/strait",
		},
		{name: "--app-url that is not a URL", flag: "localhost:3000", wantUsage: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if tt.file != "" {
				if err := os.WriteFile(filepath.Join(dir, tt.file), []byte("{}"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			getenv := func(name string) string {
				if name == envPort {
					return tt.port
				}
				return ""
			}
			u, env, err := resolveAppURL(dir, tt.flag, getenv, func() (int, error) { return fakeAppPort, nil })
			if tt.wantUsage {
				if api.ExitCode(err) != api.ExitConfigError {
					t.Fatalf("err = %v, want a usage error", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if u.Local != tt.wantLocal || u.Server != tt.wantServer {
				t.Errorf("url = %+v, want local %s and server %s", u, tt.wantLocal, tt.wantServer)
			}
			if got := strings.Join(env, " "); got != tt.wantEnv {
				t.Errorf("app env = %q, want %q", got, tt.wantEnv)
			}
		})
	}
}

func TestDevDetachRegistersTheApp(t *testing.T) { //nolint:paralleltest // it sets PATH
	fakeAppNPM(t, `echo "port=$PORT"; exec sleep 60`)
	rig := newDevRig(t, devPackage).withSecrets(t)
	rig.appSettle = 50 * time.Millisecond

	res := rig.run(t.Context(), t, userVars, "dev", "--detach")
	if res.code != 0 {
		t.Fatalf("exit %d: %s%s", res.code, res.stdout, res.stderr)
	}
	status := decode(t, res.stdout)
	stopApp(t, status)
	calls := rig.registrar.calls()
	if len(calls) != 1 || calls[0].Server != "http://host.docker.internal:4321/api/strait" {
		t.Fatalf("registrations = %+v, want one of the app's URL as the server sees it", calls)
	}
	sync, _ := status["sync"].(map[string]any)
	if sync["code_version"] != "sha256:abc" || !isTrue(sync["changed"]) {
		t.Errorf("sync = %v, want the registration report", status["sync"])
	}
	if next, _ := status["next"].(string); !strings.Contains(next, "strait trigger") || !strings.Contains(next, "strait dev sync") {
		t.Errorf("next = %q", next)
	}
	waitUntil(t, "the app to write its port", func() bool { return strings.Contains(rig.readFile(t, "dev-app.log"), "port=4321") })
	if raw := rig.readFile(t, "dev-app.json"); !strings.Contains(raw, "host.docker.internal:4321") {
		t.Errorf("the app record keeps no URL for `dev sync`: %s", raw)
	}

	t.Run("dev sync registers the same URL again", func(t *testing.T) {
		again := rig.run(t.Context(), t, nil, "dev", "sync")
		if again.code != 0 {
			t.Fatalf("exit %d: %s%s", again.code, again.stdout, again.stderr)
		}
		calls := rig.registrar.calls()
		if len(calls) != 2 || calls[1] != calls[0] {
			t.Errorf("registrations = %+v, want the first URL twice", calls)
		}
	})
}

func TestDevDetachKeepsAnAppThatDidNotRegister(t *testing.T) { //nolint:paralleltest // it sets PATH
	fakeAppNPM(t, `exec sleep 60`)
	rig := newDevRig(t, devPackage).withSecrets(t)
	rig.appSettle = 50 * time.Millisecond
	rig.registrar.err = errors.New("wait for the app: it never answered")

	res := rig.run(t.Context(), t, userVars, "dev", "--detach")
	if res.code != 0 {
		t.Fatalf("exit %d, want 0: the stack and the app keep running\n%s%s", res.code, res.stdout, res.stderr)
	}
	status := decode(t, res.stdout)
	stopApp(t, status)
	if !isTrue(appOf(t, status)["running"]) {
		t.Fatalf("app = %v, want running", status["app"])
	}
	if sync, _ := status["sync"].(map[string]any); !strings.Contains(sync["message"].(string), "never answered") {
		t.Errorf("sync = %v, want the error", status["sync"])
	}
	if next, _ := status["next"].(string); !strings.Contains(next, "strait dev sync") || !strings.Contains(next, "strait dev logs --app") {
		t.Errorf("next = %q", next)
	}
}

func TestDevSyncNeedsAStackAndAURL(t *testing.T) {
	t.Parallel()
	t.Run("no stack", func(t *testing.T) {
		t.Parallel()
		rig := newDevRig(t, devPackage)
		if res := rig.run(t.Context(), t, nil, "dev", "sync"); res.code != api.ExitNotFound {
			t.Fatalf("exit %d, want 5: %s%s", res.code, res.stdout, res.stderr)
		}
	})
	t.Run("a stack started without the app", func(t *testing.T) {
		t.Parallel()
		rig := newDevRig(t, devPackage)
		if res := rig.run(t.Context(), t, nil, "dev", "--detach", "--no-app"); res.code != 0 {
			t.Fatalf("dev --detach --no-app exit %d: %s%s", res.code, res.stdout, res.stderr)
		}
		res := rig.run(t.Context(), t, nil, "dev", "sync")
		if res.code != api.ExitConfigError || !strings.Contains(res.stdout+res.stderr, "--app-url") {
			t.Fatalf("exit %d, want 3 naming --app-url: %s%s", res.code, res.stdout, res.stderr)
		}
		if res := rig.run(t.Context(), t, nil, "dev", "sync", "--app-url", "http://localhost:4000/api/strait"); res.code != 0 {
			t.Fatalf("dev sync --app-url exit %d: %s%s", res.code, res.stdout, res.stderr)
		}
		if calls := rig.registrar.calls(); len(calls) != 1 || calls[0].Server != "http://host.docker.internal:4000/api/strait" {
			t.Errorf("registrations = %+v", calls)
		}
	})
}

func TestDevForegroundKeepsTheAppRegistered(t *testing.T) {
	t.Parallel()
	rig := newDevRig(t, devPackage)
	var appEnv []string
	rig.script = func(_ context.Context, _ app.App, _ string, env []string, _, _ io.Writer) error {
		appEnv = env
		waitUntil(t, "three registrations", func() bool { return len(rig.registrar.calls()) >= 3 })
		return nil
	}
	res := rig.run(t.Context(), t, nil, "dev")
	if res.code != 0 {
		t.Fatalf("exit %d: %s%s", res.code, res.stdout, res.stderr)
	}
	if !slices.Contains(appEnv, "PORT=4321") {
		t.Errorf("app env = %v, want PORT=4321", appEnv)
	}
	if n := strings.Count(res.stderr, "registered code version sha256:abc"); n != 1 {
		t.Errorf("printed the registration %d times, want once: the repeats changed nothing\n%s", n, res.stderr)
	}
}

func TestCommandsUseTheRunningDevStack(t *testing.T) {
	t.Parallel()
	rig := newDevRig(t, devPackage)
	if res := rig.run(t.Context(), t, nil, "dev", "--detach", "--no-app"); res.code != 0 {
		t.Fatalf("dev --detach --no-app exit %d: %s%s", res.code, res.stdout, res.stderr)
	}
	stack, err := localstack.Load(t.Context(), rig.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name      string
		resolved  cliconfig.Resolved
		stateDir  string
		wantStack bool
	}{
		{name: "no key and no server", resolved: cliconfig.Resolved{ServerURL: cliconfig.DefaultServer}, stateDir: rig.stateDir, wantStack: true},
		{name: "a key is set", resolved: cliconfig.Resolved{ServerURL: cliconfig.DefaultServer, Credential: envKeyValue}, stateDir: rig.stateDir},
		{name: "a server is set", resolved: cliconfig.Resolved{ServerURL: "https://api.strait.dev"}, stateDir: rig.stateDir},
		{name: "no stack", resolved: cliconfig.Resolved{ServerURL: cliconfig.DefaultServer}, stateDir: t.TempDir()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			state := &appState{env: environment{Getenv: func(string) string { return "" }}}
			state.dev.Stack.StateDir = tt.stateDir
			got := tt.resolved
			state.useDevStack(t.Context(), &got)
			if !tt.wantStack {
				if got != tt.resolved || state.keySource != "" {
					t.Errorf("resolved = %+v (source %q), want it unchanged", got, state.keySource)
				}
				return
			}
			if got.ServerURL != stack.APIURL || got.Credential != localKey || got.ProjectID != stack.ProjectID ||
				state.keySource != credentialSourceDev {
				t.Errorf("resolved = %+v (source %q), want the stack at %s", got, state.keySource, stack.APIURL)
			}
		})
	}
	t.Run("no state folder and no home in the environment", func(t *testing.T) {
		t.Parallel()
		state := &appState{env: environment{Getenv: func(string) string { return "" }}}
		got := cliconfig.Resolved{ServerURL: cliconfig.DefaultServer}
		state.useDevStack(t.Context(), &got)
		if got.Credential != "" {
			t.Error("looked for a stack in the real home folder")
		}
	})
}

// stopApp ends the app a `dev --detach` started, when the test ends.
func stopApp(t *testing.T, status map[string]any) {
	t.Helper()
	if a, ok := status["app"].(map[string]any); ok {
		if pid, ok := a["pid"].(float64); ok && pid > 1 {
			t.Cleanup(func() { _ = app.StopGroup(context.Background(), int(pid), time.Second) })
		}
	}
}

// writeWorkerApp makes the project of rig a worker app: it imports the worker and no serve entry.
func writeWorkerApp(t *testing.T, rig *devRig) {
	t.Helper()
	src := filepath.Join(rig.dir, "src")
	if err := os.MkdirAll(src, 0o750); err != nil {
		t.Fatal(err)
	}
	body := `import { createWorker } from "@strait/ts/worker";` + "\n"
	if err := os.WriteFile(filepath.Join(src, "worker.ts"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestDevDetachWithAWorkerAppSyncsNothing proves a worker app is not waited for nor synced, gets no PORT,
// says how its jobs are registered, and that `dev sync` explains there is no URL.
func TestDevDetachWithAWorkerAppSyncsNothing(t *testing.T) { //nolint:paralleltest // it sets PATH
	fakeAppNPM(t, `echo "port=${PORT:-none}"; exec sleep 60`)
	rig := newDevRig(t, devPackage).withSecrets(t)
	rig.appSettle = 50 * time.Millisecond
	writeWorkerApp(t, rig)

	res := rig.run(t.Context(), t, userVars, "dev", "--detach")
	if res.code != 0 {
		t.Fatalf("exit %d: %s%s", res.code, res.stdout, res.stderr)
	}
	status := decode(t, res.stdout)
	stopApp(t, status)
	if calls := rig.registrar.calls(); len(calls) != 0 {
		t.Fatalf("registrations = %+v, want none for a worker", calls)
	}
	sync, _ := status["sync"].(map[string]any)
	if !isTrue(sync["skipped"]) || !strings.Contains(sync["message"].(string), "worker") {
		t.Errorf("sync = %v, want skipped for a worker", status["sync"])
	}
	if worker, _ := status["worker"].(map[string]any); !isTrue(worker["connected"]) || worker["id"] != "wkr_test" {
		t.Errorf("worker = %v, want wkr_test connected", status["worker"])
	}
	if next, _ := status["next"].(string); !strings.Contains(next, "strait trigger") || !strings.Contains(next, "signingSecret") {
		t.Errorf("next = %q, want the trigger and the register call of a worker", next)
	}
	if _, ok := status["app_url"]; ok {
		t.Errorf("a worker app has no app_url: %v", status["app_url"])
	}
	waitUntil(t, "the app to start", func() bool { return strings.Contains(rig.readFile(t, "dev-app.log"), "port=none") })

	again := rig.run(t.Context(), t, nil, "dev", "sync")
	if again.code != api.ExitConfigError || !strings.Contains(again.stdout+again.stderr, "worker") {
		t.Fatalf("dev sync exit %d, want 3 naming the worker: %s%s", again.code, again.stdout, again.stderr)
	}
}

// TestDevDetachSaysWhenNoWorkerConnects proves a worker app whose worker never connects keeps running, and
// the answer says so and how to find out why.
func TestDevDetachSaysWhenNoWorkerConnects(t *testing.T) { //nolint:paralleltest // it sets PATH
	fakeAppNPM(t, `exec sleep 60`)
	rig := newDevRig(t, devPackage).withSecrets(t)
	rig.appSettle = 50 * time.Millisecond
	rig.worker.err = errors.New("no worker connected to the local stack within 2m0s")
	writeWorkerApp(t, rig)

	res := rig.run(t.Context(), t, userVars, "dev", "--detach")
	if res.code != 0 {
		t.Fatalf("exit %d, want 0: the stack and the app keep running\n%s%s", res.code, res.stdout, res.stderr)
	}
	status := decode(t, res.stdout)
	stopApp(t, status)
	if worker, _ := status["worker"].(map[string]any); isTrue(worker["connected"]) || !strings.Contains(fmt.Sprint(worker["message"]), "no worker") {
		t.Errorf("worker = %v, want not connected with the reason", status["worker"])
	}
	if next, _ := status["next"].(string); !strings.Contains(next, "strait dev logs --app") {
		t.Errorf("next = %q, want the logs", next)
	}
}

// TestDevForegroundWithAWorkerAppSyncsNothing proves the foreground dev runs a worker app without a sync,
// and says when its worker connects.
func TestDevForegroundWithAWorkerAppSyncsNothing(t *testing.T) {
	t.Parallel()
	rig := newDevRig(t, devPackage)
	writeWorkerApp(t, rig)
	var appEnv []string
	rig.script = func(_ context.Context, _ app.App, _ string, env []string, _, _ io.Writer) error {
		appEnv = env
		waitUntil(t, "the wait for the worker", func() bool { return rig.worker.waits.Load() > 0 })
		return nil
	}
	res := rig.run(t.Context(), t, nil, "dev")
	if res.code != 0 {
		t.Fatalf("exit %d: %s%s", res.code, res.stdout, res.stderr)
	}
	if calls := rig.registrar.calls(); len(calls) != 0 {
		t.Errorf("registrations = %+v, want none for a worker", calls)
	}
	if slices.ContainsFunc(appEnv, func(v string) bool { return strings.HasPrefix(v, "PORT=") }) {
		t.Errorf("app env = %v, want no PORT for a worker", appEnv)
	}
	for _, want := range []string{"runs on a worker", "worker wkr_test is connected"} {
		if !strings.Contains(res.stderr, want) {
			t.Errorf("stderr lacks %q:\n%s", want, res.stderr)
		}
	}
}
