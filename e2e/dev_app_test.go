//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/strait-dev/cli/internal/credentials"
	"github.com/strait-dev/cli/internal/localstack"
)

// appReadyWait bounds the wait for the scaffolded app to answer after `dev --detach` started it.
const appReadyWait = 3 * time.Minute

// freePort is a TCP port free on this machine right now.
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("find a free port: %v", err)
	}
	defer func() { _ = ln.Close() }()
	return ln.Addr().(*net.TCPAddr).Port
}

// waitForApp polls url until it answers 200 or the wait runs out.
func waitForApp(ctx context.Context, t *testing.T, url string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, appReadyWait)
	defer cancel()
	client := &http.Client{Timeout: 5 * time.Second}
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		if resp, err := client.Do(req); err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		select {
		case <-ctx.Done():
			t.Fatalf("the app never answered %s", url)
		case <-time.After(time.Second):
		}
	}
}

// stackSigningSecret reads the local signing secret the stack gave the server and the app.
func (r *devRig) stackSigningSecret(t *testing.T) string {
	t.Helper()
	store := localstack.NewCredentialSecrets(credentials.Options{ConfigDir: r.home})
	stack, err := localstack.Load(t.Context(), filepath.Join(r.state, "strait"), localstack.WithSecretStore(store))
	if err != nil {
		t.Fatalf("load the stack: %v", err)
	}
	return stack.SigningSecret.Reveal()
}

type finalRun struct {
	ID     string          `json:"id"`
	Status string          `json:"status"`
	Result json.RawMessage `json:"result"`
}

// TestE2EDevAppRunsAWorkflow follows the loop of `strait guide` with a real app: `strait init --host express`
// with the published @strait/ts, `strait dev --detach`, a sync of the app's serve URL, `strait trigger hello
// --wait`, `strait test`, and `strait dev stop`. It needs STRAIT_TS_PACKAGE (a version such as 0.7.0, or a
// tarball) and npm, and a firewall that lets containers reach this machine (see TestE2ESyncAgainstTheLocalStack).
func TestE2EDevAppRunsAWorkflow(t *testing.T) {
	pkg := os.Getenv(straitTSPackageEnv)
	if pkg == "" {
		t.Skipf("%s is not set: pass a version of @strait/ts such as 0.7.0, or a tarball path", straitTSPackageEnv)
	}
	if _, err := exec.LookPath("npm"); err != nil {
		t.Skipf("npm is not on PATH: %v", err)
	}
	spec, err := dependencySpec(pkg)
	if err != nil {
		t.Fatalf("%s: %v", straitTSPackageEnv, err)
	}
	r := newDevRig(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Minute)
	defer cancel()

	// 1. Scaffold.
	dir := filepath.Join(t.TempDir(), "app")
	if out, errOut, code := r.strait(ctx, "", nil, "init", dir, "--host", "express"); code != 0 {
		t.Fatalf("init exit %d: %s%s", code, out, errOut)
	}
	if err := pinStraitTS(filepath.Join(dir, "package.json"), spec); err != nil {
		t.Fatalf("pin %s: %v", straitTSDependency, err)
	}
	runStep(t, dir, nil, "npm", "install", "--no-audit", "--no-fund")
	runStep(t, dir, nil, "npm", "run", "typecheck")

	// 2. Start.
	port := freePort(t)
	appEnv := []string{"PORT=" + strconv.Itoa(port)}
	upCtx, upCancel := context.WithTimeout(ctx, devReadyWait)
	defer upCancel()
	out, errOut, code := r.strait(upCtx, dir, appEnv, "dev", "--detach", "--image", r.image)
	if code != 0 {
		t.Fatalf("dev --detach exit %d\nstdout: %s\nstderr: %s", code, out, errOut)
	}
	var started struct {
		devStatus

		App struct {
			Running bool `json:"running"`
		} `json:"app"`
	}
	if err := json.Unmarshal([]byte(out), &started); err != nil || !started.App.Running {
		t.Fatalf("dev --detach did not start the app: %v\n%s", err, out)
	}
	waitForApp(ctx, t, "http://127.0.0.1:"+strconv.Itoa(port)+"/healthz")
	key := r.stackKey(t)
	secret := r.stackSigningSecret(t)
	stackEnv := []string{"STRAIT_SERVER=" + started.APIURL, "STRAIT_API_KEY=" + key, "STRAIT_PROJECT=" + started.ProjectID}
	logs := func() string {
		out, errOut, _ := r.strait(ctx, dir, nil, "dev", "logs")
		return out + errOut
	}
	noSecrets := func(t *testing.T, text string) {
		t.Helper()
		if strings.Contains(text, key) || strings.Contains(text, secret) {
			t.Fatalf("the output holds a stack secret:\n%s", text)
		}
	}

	// The local server learns the app's workflows from a sync of its serve URL; the code version comes from
	// the SDK. Nothing registers them on its own yet, and trigger needs the stack's key passed in.
	t.Run("sync of the app registers the code version the SDK reports", func(t *testing.T) {
		url := "http://host.docker.internal:" + strconv.Itoa(port) + "/api/strait"
		env := append(append([]string{}, stackEnv...), "STRAIT_SIGNING_SECRET="+secret)
		out, errOut, code := r.strait(ctx, dir, env, "sync", "--url", url, "--env", "development", "--with-signing-secret", "--format", "json")
		noSecrets(t, out+errOut)
		if code != 0 {
			t.Fatalf("sync exit %d\nstdout: %s\nstderr: %s", code, out, errOut)
		}
		var ans syncAnswer
		if err := json.Unmarshal([]byte(out), &ans); err != nil {
			t.Fatalf("sync answer is not JSON: %v\n%s", err, out)
		}
		if ans.CodeVersion == "" || ans.workflowStatus("hello") == "" {
			t.Fatalf("answer = %+v, want a code version and the hello workflow", ans)
		}
		t.Logf("the SDK reported code version %q, status %s", ans.CodeVersion, ans.Status)
	})

	// 3. Run.
	t.Run("a workflow run through the app completes", func(t *testing.T) {
		out, errOut, code := r.strait(ctx, dir, stackEnv, "trigger", "hello", "--input", `{"name":"Ada"}`, "--wait", "--timeout", "2m")
		noSecrets(t, out+errOut)
		if code != 0 {
			t.Fatalf("trigger --wait exit %d\nstdout: %s\nstderr: %s\nlogs:\n%s", code, out, errOut, logs())
		}
		var run finalRun
		if err := json.Unmarshal([]byte(out), &run); err != nil {
			t.Fatalf("trigger --wait printed no run: %v\n%s", err, out)
		}
		if run.Status != "completed" || !strings.Contains(string(run.Result), "Hello, Ada! Welcome to Strait.") {
			t.Fatalf("run = %+v (result %s)", run, run.Result)
		}
	})

	// 5. Test.
	t.Run("strait test runs the app's tests offline", func(t *testing.T) {
		if out, errOut, code := r.strait(ctx, dir, nil, "test"); code != 0 {
			t.Fatalf("strait test exit %d: %s%s", code, out, errOut)
		}
	})

	// 6. Stop.
	if _, errOut, code := r.strait(ctx, "", nil, "dev", "stop"); code != 0 {
		t.Fatalf("dev stop exit %d: %s", code, errOut)
	}
	if _, _, code := r.strait(ctx, "", nil, "dev", "status"); code != 5 {
		t.Errorf("dev status after stop exit %d, want 5", code)
	}
}
