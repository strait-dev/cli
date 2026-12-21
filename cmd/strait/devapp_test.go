package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/strait-dev/cli/internal/app"
	"github.com/strait-dev/cli/internal/credentials"
	"github.com/strait-dev/cli/internal/localstack"
)

// fakeAppNPM puts an npm on PATH whose `run dev` runs body, so the detached app is a real process.
func fakeAppNPM(t *testing.T, body string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("running the app in the background needs a Unix shell")
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "npm"), []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// withSecrets gives the rig a credential-backed secret store over a fake keychain, as the real CLI has.
func (r *devRig) withSecrets(t *testing.T) *devRig {
	t.Helper()
	r.secrets = localstack.NewCredentialSecrets(credentials.Options{
		Getenv: func(string) string { return "" }, Keyring: &fakeKeyring{}, ConfigDir: t.TempDir(),
	})
	return r
}

func (r *devRig) detach(t *testing.T, extra ...string) map[string]any {
	t.Helper()
	res := r.run(t.Context(), t, userVars, append([]string{"dev", "--detach"}, extra...)...)
	if res.code != 0 {
		t.Fatalf("dev --detach exit %d: %s%s", res.code, res.stdout, res.stderr)
	}
	return decode(t, res.stdout)
}

func appOf(t *testing.T, status map[string]any) map[string]any {
	t.Helper()
	a, ok := status["app"].(map[string]any)
	if !ok {
		t.Fatalf("no app object in %v", status)
	}
	return a
}

func (r *devRig) readFile(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(r.stateDir, name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(raw)
}

func TestDevDetachStartsTheAppAndStopEndsItFirst(t *testing.T) { //nolint:paralleltest // it sets PATH
	fakeAppNPM(t, `echo "env key=$STRAIT_API_KEY url=$STRAIT_API_URL worker=$STRAIT_WORKER_ADDR"; echo "app is up"; exec sleep 60`)
	rig := newDevRig(t, devPackage).withSecrets(t)
	rig.docker.logLine = "server log line\n"
	rig.appSettle = 50 * time.Millisecond

	res := rig.run(t.Context(), t, userVars, "dev", "--detach")
	if res.code != 0 {
		t.Fatalf("exit %d: %s%s", res.code, res.stdout, res.stderr)
	}
	status := decode(t, res.stdout)
	a := appOf(t, status)
	pid := int(a["pid"].(float64))
	if !isTrue(a["running"]) || pid <= 1 || a["script"] != "dev" {
		t.Fatalf("app = %v", a)
	}
	t.Cleanup(func() { _ = app.StopGroup(context.Background(), pid, time.Second) })
	if next, _ := status["next"].(string); !strings.Contains(next, "strait trigger") || !strings.Contains(next, "strait dev logs --app") {
		t.Errorf("next = %q", next)
	}

	// No secret in what the CLI printed, nor in the files that hold no secret by design.
	for name, text := range map[string]string{"stdout": res.stdout, "stderr": res.stderr, "dev.json": rig.readFile(t, "dev.json"), "dev-app.json": rig.readFile(t, "dev-app.json")} {
		if strings.Contains(text, localKey) || strings.Contains(text, "esec_") {
			t.Errorf("%s holds a secret: %s", name, text)
		}
	}
	// The app got the stack's settings: it echoed them to its log (a file of mode 0600).
	logPath := filepath.Join(rig.stateDir, "dev-app.log")
	waitUntil(t, "the app to write its log", func() bool { return strings.Contains(rig.readFile(t, "dev-app.log"), "app is up") })
	if raw := rig.readFile(t, "dev-app.log"); !strings.Contains(raw, "key="+localKey) || !strings.Contains(raw, "url=http://127.0.0.1:") {
		t.Errorf("the app did not get the stack environment: %q", raw)
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(logPath); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("app log: %v %v, want mode 0600", info, err)
		}
	}

	t.Run("status reports the app", func(t *testing.T) { //nolint:paralleltest // a step of one test: it uses the stack the steps before it left
		st := rig.run(t.Context(), t, nil, "dev", "status")
		if st.code != 0 {
			t.Fatalf("exit %d: %s", st.code, st.stdout)
		}
		got := appOf(t, decode(t, st.stdout))
		if !isTrue(got["running"]) || int(got["pid"].(float64)) != pid {
			t.Errorf("app = %v", got)
		}
	})

	t.Run("logs show both, redacted", func(t *testing.T) { //nolint:paralleltest // a step of one test: it uses the stack the steps before it left
		lg := rig.run(t.Context(), t, nil, "dev", "logs")
		if lg.code != 0 {
			t.Fatalf("exit %d: %s%s", lg.code, lg.stdout, lg.stderr)
		}
		for _, want := range []string{"[server] server log line", "[app] app is up", "[app] env key=[redacted]"} {
			if !strings.Contains(lg.stdout, want) {
				t.Errorf("logs lack %q: %q", want, lg.stdout)
			}
		}
		if strings.Contains(lg.stdout, localKey) || strings.Contains(lg.stderr, localKey) {
			t.Errorf("logs show the key: %q", lg.stdout)
		}
	})

	t.Run("logs pick one", func(t *testing.T) { //nolint:paralleltest // a step of one test: it uses the stack the steps before it left
		onlyApp := rig.run(t.Context(), t, nil, "dev", "logs", "--app")
		if onlyApp.code != 0 || strings.Contains(onlyApp.stdout, "server log line") || strings.Contains(onlyApp.stdout, "[app]") ||
			!strings.Contains(onlyApp.stdout, "app is up") {
			t.Errorf("--app: exit %d, %q", onlyApp.code, onlyApp.stdout)
		}
		onlyServer := rig.run(t.Context(), t, nil, "dev", "logs", "--server")
		if onlyServer.code != 0 || strings.Contains(onlyServer.stdout, "app is up") || !strings.Contains(onlyServer.stdout, "server log line") {
			t.Errorf("--server: exit %d, %q", onlyServer.code, onlyServer.stdout)
		}
	})

	t.Run("follow of the app ends when the app does", func(t *testing.T) { //nolint:paralleltest // a step of one test: it uses the stack the steps before it left
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan result, 1)
		go func() { done <- rig.run(ctx, t, nil, "dev", "logs", "--app", "--follow") }()
		select {
		case <-done:
			t.Fatal("--follow ended while the app still runs")
		case <-time.After(500 * time.Millisecond):
		}
		cancel()
		<-done
	})

	// Stop: the app is gone before the first docker stop.
	appAliveAtDockerStop := true
	rig.docker.mu.Lock()
	rig.docker.onStop = func() { appAliveAtDockerStop = app.GroupAlive(t.Context(), pid) }
	rig.docker.mu.Unlock()
	stop := rig.run(t.Context(), t, nil, "dev", "stop")
	if stop.code != 0 {
		t.Fatalf("stop exit %d: %s%s", stop.code, stop.stdout, stop.stderr)
	}
	if got := decode(t, stop.stdout); !isTrue(got["stopped"]) || !isTrue(got["app_stopped"]) {
		t.Errorf("stop = %s", stop.stdout)
	}
	if appAliveAtDockerStop {
		t.Error("the stack was stopped while the app still ran")
	}
	if app.GroupAlive(t.Context(), pid) {
		t.Error("the app survives dev stop")
	}
	for _, name := range []string{"dev.json", "dev-app.json", "dev-app.log", "dev-app.exit"} {
		if _, err := os.Stat(filepath.Join(rig.stateDir, name)); !os.IsNotExist(err) {
			t.Errorf("%s survives dev stop: %v", name, err)
		}
	}
}

func TestDevDetachAppThatEndsAtOnce(t *testing.T) { //nolint:paralleltest // it sets PATH
	fakeAppNPM(t, `echo "boom: cannot start"; exit 3`)
	rig := newDevRig(t, devPackage)
	rig.appSettle = 5 * time.Second
	status := rig.detach(t)
	a := appOf(t, status)
	if !isFalse(a["running"]) || a["exit_code"] != float64(3) {
		t.Fatalf("app = %v, want not running with exit code 3", a)
	}
	if next, _ := status["next"].(string); !strings.Contains(next, "ended at once") {
		t.Errorf("next = %q", next)
	}
	st := rig.run(t.Context(), t, nil, "dev", "status")
	if got := appOf(t, decode(t, st.stdout)); got["exit_code"] != float64(3) {
		t.Errorf("status app = %v", got)
	}
	lg := rig.run(t.Context(), t, nil, "dev", "logs", "--app")
	if !strings.Contains(lg.stdout, "boom: cannot start") {
		t.Errorf("logs = %q", lg.stdout)
	}
	if stop := rig.run(t.Context(), t, nil, "dev", "stop"); stop.code != 0 {
		t.Fatalf("stop exit %d: %s", stop.code, stop.stderr)
	}
}

func TestDevDetachNoAppAndLogsAppWithoutOne(t *testing.T) {
	t.Parallel()
	rig := newDevRig(t, "")
	rig.docker.logLine = "server only\n"
	status := rig.detach(t, "--no-app")
	if _, has := status["app"]; has {
		t.Errorf("--no-app reports an app: %v", status["app"])
	}
	if next, _ := status["next"].(string); !strings.Contains(next, "strait dev exec --") {
		t.Errorf("next = %q", next)
	}
	lg := rig.run(t.Context(), t, nil, "dev", "logs", "--app")
	if lg.code != ExitNotFound {
		t.Fatalf("logs --app exit %d, want 5: %s", lg.code, lg.stdout)
	}
	if e := errorOf(t, lg); e["code"] != codeDevNoApp || e["hint"] == "" {
		t.Errorf("error = %v", e)
	}
	both := rig.run(t.Context(), t, nil, "dev", "logs")
	if both.code != 0 || strings.TrimSpace(both.stdout) != "server only" {
		t.Errorf("logs without an app: exit %d, %q", both.code, both.stdout)
	}
	stop := rig.run(t.Context(), t, nil, "dev", "stop")
	if got := decode(t, stop.stdout); stop.code != 0 || !isFalse(got["app_stopped"]) {
		t.Errorf("stop = %s", stop.stdout)
	}
}

func TestDevDetachWithoutProjectExits3BeforeDocker(t *testing.T) {
	t.Parallel()
	rig := newDevRig(t, "")
	res := rig.run(t.Context(), t, nil, "dev", "--detach")
	if res.code != ExitConfigError {
		t.Fatalf("exit %d, want 3: %s", res.code, res.stdout)
	}
	if hint, _ := errorOf(t, res)["hint"].(string); !strings.Contains(hint, "--no-app") {
		t.Errorf("hint = %q, want it to name --no-app", hint)
	}
	if len(rig.docker.calls) != 0 {
		t.Error("docker ran for a project that cannot run")
	}
}

func TestDevForegroundNoAppWaitsForCtrlC(t *testing.T) {
	t.Parallel()
	rig := newDevRig(t, "")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var out lockedWriter
	done := make(chan result, 1)
	go func() {
		done <- runWithDev(ctx, t, rig.env(), nil, func(s *appState) { s.stderr = &out }, "dev", "--no-app")
	}()
	waitUntil(t, "the stack to be ready", func() bool { return strings.Contains(out.String(), "no app: run yours") })
	cancel()
	res := <-done
	if res.code != 0 {
		t.Fatalf("exit %d after Ctrl-C: %s", res.code, res.stdout)
	}
	if !rig.docker.has("network rm") {
		t.Error("the stack was not stopped")
	}
}

func TestDevSecretsStayOutOfDevJSONAndReachExec(t *testing.T) {
	t.Setenv("STRAIT_API_KEY", envKeyValue)
	rig := newDevRig(t, "").withSecrets(t)
	rig.detach(t, "--no-app")
	if dev := rig.readFile(t, "dev.json"); strings.Contains(dev, localKey) || strings.Contains(dev, "esec_") {
		t.Fatalf("dev.json holds a secret: %s", dev)
	}

	check := fmt.Sprintf(`test "$STRAIT_API_KEY" = %s && test -n "$STRAIT_API_URL" && test -n "$STRAIT_WORKER_ADDR" && case "$STRAIT_SIGNING_SECRET" in esec_*) exit 0;; esac; exit 9`, localKey)
	if res := rig.run(t.Context(), t, nil, "dev", "exec", "--", "sh", "-c", check); res.code != 0 {
		t.Fatalf("the command did not get the stack environment: exit %d: %s%s", res.code, res.stdout, res.stderr)
	}

	t.Run("exit code and redaction", func(t *testing.T) { //nolint:paralleltest // a step of one test: it uses the stack the steps before it left
		res := rig.run(t.Context(), t, nil, "dev", "exec", "sh", "-c", `echo "key=$STRAIT_API_KEY"; echo "sign=$STRAIT_SIGNING_SECRET" >&2; exit 3`)
		if res.code != 3 {
			t.Fatalf("exit %d, want the command's 3: %s%s", res.code, res.stdout, res.stderr)
		}
		if strings.Contains(res.stdout+res.stderr, localKey) || strings.Contains(res.stdout+res.stderr, "esec_") {
			t.Errorf("the CLI printed a secret: %q %q", res.stdout, res.stderr)
		}
		if !strings.Contains(res.stdout, "key=[redacted]") || !strings.Contains(res.stderr, "sign=[redacted]") {
			t.Errorf("output = %q, %q", res.stdout, res.stderr)
		}
		if strings.Contains(res.stdout, `"error"`) {
			t.Errorf("a failing command gets an error object of ours: %s", res.stdout)
		}
	})

	t.Run("command not found", func(t *testing.T) { //nolint:paralleltest // a step of one test: it uses the stack the steps before it left
		res := rig.run(t.Context(), t, nil, "dev", "exec", "--", "strait-no-such-command")
		if res.code != ExitGeneralError {
			t.Fatalf("exit %d, want 1", res.code)
		}
		if e := errorOf(t, res); e["code"] != "dev_exec_not_run" || e["hint"] == "" {
			t.Errorf("error = %v", e)
		}
	})

	t.Run("no command is a usage error", func(t *testing.T) { //nolint:paralleltest // a step of one test: it uses the stack the steps before it left
		if res := rig.run(t.Context(), t, nil, "dev", "exec"); res.code != ExitConfigError {
			t.Errorf("exit %d, want 3", res.code)
		}
	})

	if stop := rig.run(t.Context(), t, nil, "dev", "stop"); stop.code != 0 {
		t.Fatalf("stop exit %d: %s", stop.code, stop.stderr)
	}
	t.Run("without a stack", func(t *testing.T) { //nolint:paralleltest // a step of one test: it uses the stack the steps before it left
		res := rig.run(t.Context(), t, nil, "dev", "exec", "--", "true")
		if res.code != ExitNotFound {
			t.Fatalf("exit %d, want 5: %s", res.code, res.stdout)
		}
		if errorOf(t, res)["code"] != localstack.CodeNoStack {
			t.Errorf("error = %s", res.stdout)
		}
	})
}

func TestPrefixWriterKeepsLinesWhole(t *testing.T) {
	t.Parallel()
	var out lockedWriter
	a, b := newPrefixWriter(&out, "[a] "), newPrefixWriter(&out, "[b] ")
	_, _ = a.Write([]byte("one\ntw"))
	_, _ = b.Write([]byte("uno\n"))
	_, _ = a.Write([]byte("o\nlast"))
	a.Flush()
	got := strings.Split(strings.TrimSpace(out.String()), "\n")
	want := []string{"[a] one", "[b] uno", "[a] two", "[a] last"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("lines = %q, want %q", got, want)
	}
}

func TestDevAppRecordHasNoSecret(t *testing.T) {
	t.Parallel()
	raw, err := json.Marshal(devAppRecord{PID: 4, Script: "dev", Command: "npm run dev", Dir: "/p"})
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"key", "secret", "env"} {
		if strings.Contains(strings.ToLower(string(raw)), field) {
			t.Errorf("the app record has a %q field: %s", field, raw)
		}
	}
}

// lockedWriter is a writer a test reads while the CLI still writes to it.
type lockedWriter struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedWriter) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
