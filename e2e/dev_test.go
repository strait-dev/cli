//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/strait-dev/cli/internal/credentials"
	"github.com/strait-dev/cli/internal/localstack"
)

const (
	devStackLabel = "label=dev.strait.stack=strait-dev"
	devReadyWait  = 5 * time.Minute
	devStopWait   = 5 * time.Minute
)

// devRig is one isolated run of the built CLI: its own state folder and config.
type devRig struct {
	bin   string
	state string
	// home is XDG_CONFIG_HOME of the CLI: the credential file lives under it when there is no keychain.
	home  string
	cfg   string
	image string
}

func newDevRig(t *testing.T) *devRig {
	t.Helper()
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker is not installed")
	}
	image := serverImage(t)

	ctx, cancel := context.WithTimeout(t.Context(), buildTimeout)
	defer cancel()
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "strait")
	run(ctx, t, root, "go", "build", "-o", bin, "./cmd/strait")

	r := &devRig{
		bin: bin, state: filepath.Join(t.TempDir(), "state-home"), home: filepath.Join(t.TempDir(), "config-home"),
		cfg: filepath.Join(t.TempDir(), "config.yaml"), image: image,
	}
	t.Cleanup(func() {
		// A failed test must not leave the stack behind.
		c, cancel := context.WithTimeout(context.Background(), devStopWait)
		defer cancel()
		_, _, _ = r.strait(c, "", nil, "dev", "stop")
	})
	return r
}

func (r *devRig) environ(extra []string) []string {
	// CI is cleared and the key of the machine removed: the CLI under test starts from nothing.
	env := []string{"XDG_STATE_HOME=" + r.state, "XDG_CONFIG_HOME=" + r.home, "STRAIT_DEV_IMAGE=" + r.image, "CI=false", "STRAIT_API_KEY="}
	return append(append(os.Environ(), env...), extra...)
}

// strait runs the built CLI and returns its stdout, stderr and exit code.
func (r *devRig) strait(ctx context.Context, dir string, extraEnv []string, args ...string) (string, string, int) {
	cmd := exec.CommandContext(ctx, r.bin, append([]string{"--config", r.cfg}, args...)...)
	cmd.Dir = dir
	cmd.Env = r.environ(extraEnv)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return stdout.String(), stderr.String(), 0
	case errors.As(err, &exit):
		return stdout.String(), stderr.String(), exit.ExitCode()
	default:
		return stdout.String(), stderr.String() + err.Error(), -1
	}
}

// stackKey reads the local key of the stack the way the CLI keeps it: in the credential store (the keychain,
// else the 0600 file under XDG_CONFIG_HOME), never in dev.json. It also checks dev.json holds none.
func (r *devRig) stackKey(t *testing.T) string {
	t.Helper()
	stateDir := filepath.Join(r.state, "strait")
	raw, err := os.ReadFile(filepath.Join(stateDir, "dev.json"))
	if err != nil {
		t.Fatalf("read the state: %v", err)
	}
	store := localstack.NewCredentialSecrets(credentials.Options{ConfigDir: r.home})
	stack, err := localstack.Load(stateDir, localstack.WithSecretStore(store))
	if err != nil {
		t.Fatalf("load the stack: %v", err)
	}
	key := stack.Key.Reveal()
	if key == "" {
		t.Fatal("the credential store has no key for the stack")
	}
	if strings.Contains(string(raw), key) || strings.Contains(string(raw), stack.SigningSecret.Reveal()) {
		t.Fatalf("dev.json holds a secret: %s", raw)
	}
	return key
}

type devStatus struct {
	APIURL    string `json:"api_url"`
	ProjectID string `json:"project_id"`
	Running   bool   `json:"running"`
	Ready     bool   `json:"ready"`
}

func decodeStatus(t *testing.T, out string) devStatus {
	t.Helper()
	var st devStatus
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		t.Fatalf("status is not JSON: %v\n%s", err, out)
	}
	return st
}

func stackLeftovers(t *testing.T) string {
	t.Helper()
	return dockerList(t, "ps", "-a", "--filter", devStackLabel, "--format", "{{.Names}}")
}

// TestE2EDevRunCompletes starts the stack with `strait dev --detach` from the built binary,
// reaches the server with the stack's key through `strait api call`, and stops it. The part
// that runs a workflow through an app needs @strait/ts 0.7.0 and skips without it.
func TestE2EDevRunCompletes(t *testing.T) {
	r := newDevRig(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Minute)
	defer cancel()

	upCtx, upCancel := context.WithTimeout(ctx, devReadyWait)
	defer upCancel()
	out, errOut, code := r.strait(upCtx, "", nil, "dev", "--detach", "--no-app", "--image", r.image)
	if code != 0 {
		t.Fatalf("dev --detach exit %d\nstdout: %s\nstderr: %s", code, out, errOut)
	}
	up := decodeStatus(t, out)
	if !up.Running || up.APIURL == "" || up.ProjectID == "" {
		t.Fatalf("detach status = %s", out)
	}
	key := r.stackKey(t)
	for _, text := range []string{out, errOut} {
		if strings.Contains(text, key) {
			t.Fatal("dev --detach printed the local key")
		}
	}

	out, errOut, code = r.strait(ctx, "", nil, "dev", "status")
	if code != 0 {
		t.Fatalf("dev status exit %d: %s%s", code, out, errOut)
	}
	if st := decodeStatus(t, out); !st.Running || !st.Ready {
		t.Fatalf("dev status = %s", out)
	}

	out, errOut, code = r.strait(ctx, "", []string{"STRAIT_API_KEY=" + key}, "api", "call", "get-me", "--server", up.APIURL)
	if code != 0 {
		t.Fatalf("api call get-me exit %d against %s\nstdout: %s\nstderr: %s", code, up.APIURL, out, errOut)
	}
	if !json.Valid([]byte(out)) {
		t.Fatalf("get-me answer is not JSON: %s", out)
	}

	t.Run("exec gives a command the stack environment and keeps the key out of the output", func(t *testing.T) {
		check := `test "$STRAIT_API_KEY" = "` + key + `" && test -n "$STRAIT_API_URL" && test -n "$STRAIT_WORKER_ADDR" && test -n "$STRAIT_SIGNING_SECRET"`
		if out, errOut, code := r.strait(ctx, t.TempDir(), nil, "dev", "exec", "--", "sh", "-c", check); code != 0 {
			t.Fatalf("exec exit %d: %s%s", code, out, errOut)
		}
		out, errOut, code := r.strait(ctx, t.TempDir(), nil, "dev", "exec", "--", "sh", "-c", `echo "$STRAIT_API_KEY"; exit 5`)
		if code != 5 {
			t.Fatalf("exec exit %d, want the command's 5", code)
		}
		if strings.Contains(out+errOut, key) {
			t.Error("dev exec printed the key")
		}
	})

	t.Run("workflow run through the app", func(t *testing.T) {
		if os.Getenv(straitTSPackageEnv) == "" {
			t.Skipf("%s is not set: running a workflow through an app needs @strait/ts 0.7.0, "+
				"which is not published yet; pass a tarball path or a version to run this part", straitTSPackageEnv)
		}
		t.Skip("running a workflow needs `strait trigger`, which this build does not have yet")
	})

	_, errOut, code = r.strait(ctx, "", nil, "dev", "stop")
	if code != 0 {
		t.Fatalf("dev stop exit %d: %s", code, errOut)
	}
	if left := stackLeftovers(t); left != "" {
		t.Errorf("containers left after dev stop: %s", left)
	}
	if _, err := os.Stat(filepath.Join(r.state, "strait", "dev.json")); !os.IsNotExist(err) {
		t.Errorf("the state file survives dev stop: %v", err)
	}
}

// TestE2EDevCtrlCDrains runs `strait dev` in the foreground with a small app that
// only waits, sends SIGINT, and checks the exit code is 0 and the stack is gone.
func TestE2EDevCtrlCDrains(t *testing.T) {
	if _, err := exec.LookPath("npm"); err != nil {
		t.Skipf("npm is not on PATH: %v", err)
	}
	r := newDevRig(t)

	project := t.TempDir()
	pkg := `{"name":"idle","private":true,"scripts":{"dev":"node -e \"setInterval(() => {}, 1000)\""}}`
	if err := os.WriteFile(filepath.Join(project, "package.json"), []byte(pkg), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Minute)
	defer cancel()
	cmd := exec.Command(r.bin, "--config", r.cfg, "dev", "--image", r.image) //nolint:gosec // the binary was built by this test
	cmd.Dir = project
	cmd.Env = r.environ(nil)
	var stderr lockedBuffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start strait dev: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })

	// Ready: the app line is printed after the stack is up.
	deadline := time.Now().Add(devReadyWait)
	for !strings.Contains(stderr.String(), "Ctrl-C stops the app and the stack") {
		select {
		case err := <-done:
			t.Fatalf("strait dev ended before it was ready: %v\n%s", err, stderr.String())
		case <-time.After(time.Second):
		}
		if time.Now().After(deadline) {
			t.Fatalf("strait dev was not ready in %s\n%s", devReadyWait, stderr.String())
		}
	}
	if out, _, code := r.strait(ctx, "", nil, "dev", "status"); code != 0 || !decodeStatus(t, out).Ready {
		t.Fatalf("dev status while running: exit %d: %s", code, out)
	}

	if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatalf("send SIGINT: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("strait dev after Ctrl-C: %v\n%s", err, stderr.String())
		}
	case <-time.After(devStopWait):
		t.Fatalf("strait dev did not end after Ctrl-C\n%s", stderr.String())
	}

	if left := stackLeftovers(t); left != "" {
		t.Errorf("containers left after Ctrl-C: %s", left)
	}
	if _, err := os.Stat(filepath.Join(r.state, "strait", "dev.json")); !os.IsNotExist(err) {
		t.Errorf("the state file survives Ctrl-C: %v", err)
	}
}

// lockedBuffer is a buffer a test reads while the process still writes to it.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}
