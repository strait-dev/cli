//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/strait-dev/cli/internal/credentials"
	"github.com/strait-dev/cli/internal/localstack"
)

// appReadyWait bounds the wait for the scaffolded app to answer after `dev --detach` started it.
const appReadyWait = 3 * time.Minute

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

// TestE2EDevAppRunsAWorkflow follows the loop of `strait guide` with a real app and no key:
// `strait init --host express` with the published @strait/ts, `strait dev --detach` (which registers the
// app), `strait trigger hello --wait`, a workflow added while a run is in flight and registered with
// `strait dev sync`, `strait test`, and `strait dev stop`. It needs STRAIT_TS_PACKAGE (a version such as 0.7.0, or a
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

	// 2. Start: the stack, the app, and the app's registration with the local server.
	upCtx, upCancel := context.WithTimeout(ctx, devReadyWait)
	defer upCancel()
	out, errOut, code := r.strait(upCtx, dir, nil, "dev", "--detach", "--image", r.image)
	if code != 0 {
		t.Fatalf("dev --detach exit %d\nstdout: %s\nstderr: %s", code, out, errOut)
	}
	var started struct {
		devStatus

		App struct {
			Running bool `json:"running"`
		} `json:"app"`
		AppURL struct {
			Local  string `json:"local_url"`
			Server string `json:"server_url"`
		} `json:"app_url"`
		Sync syncAnswer `json:"sync"`
	}
	if err := json.Unmarshal([]byte(out), &started); err != nil || !started.App.Running {
		t.Fatalf("dev --detach did not start the app: %v\n%s", err, out)
	}
	if started.Sync.CodeVersion == "" || started.Sync.workflowStatus("hello") == "" {
		t.Fatalf("dev --detach did not register the app: %s", out)
	}
	t.Logf("the SDK reported code version %q at %s", started.Sync.CodeVersion, started.AppURL.Server)
	appBase := strings.TrimSuffix(started.AppURL.Local, "/api/strait")
	key := r.stackKey(t)
	secret := r.stackSigningSecret(t)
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
	trigger := func(t *testing.T, args ...string) (string, string, int) {
		t.Helper()
		// No key and no server: the CLI uses the running stack, as the guide says.
		out, errOut, code := r.strait(ctx, dir, nil, append([]string{"trigger"}, args...)...)
		noSecrets(t, out+errOut)
		return out, errOut, code
	}

	// 3. Run, with no key.
	t.Run("a workflow run through the app completes with no key", func(t *testing.T) {
		out, errOut, code := trigger(t, "hello", "--input", `{"name":"Ada"}`, "--wait", "--timeout", "2m")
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

	// 4. Change the code while a run is in flight: the app's watcher reloads, `strait dev sync` registers the
	// new workflow, and the run in flight still ends.
	t.Run("a workflow added while the app reloads runs, and the run in flight ends", func(t *testing.T) {
		out, errOut, code := trigger(t, "hello", "--input", `{"name":"Grace"}`)
		if code != 0 {
			t.Fatalf("trigger exit %d: %s%s", code, out, errOut)
		}
		var inFlight finalRun
		if err := json.Unmarshal([]byte(out), &inFlight); err != nil || inFlight.ID == "" {
			t.Fatalf("trigger printed no run id: %v\n%s", err, out)
		}
		addWorkflow(t, dir)
		waitForApp(ctx, t, appBase+"/healthz")
		var synced syncAnswer
		for range 10 {
			out, errOut, code = r.strait(ctx, dir, nil, "dev", "sync", "--format", "json")
			noSecrets(t, out+errOut)
			if code == 0 && json.Unmarshal([]byte(out), &synced) == nil && synced.workflowStatus("bye") != "" {
				break
			}
			time.Sleep(2 * time.Second)
		}
		if synced.workflowStatus("bye") == "" {
			t.Fatalf("dev sync never registered the new workflow: exit %d\n%s%s\nlogs:\n%s", code, out, errOut, logs())
		}
		out, errOut, code = trigger(t, "bye", "--input", `{"name":"Ada"}`, "--wait", "--timeout", "2m")
		if code != 0 || !strings.Contains(out, "Bye, Ada.") {
			t.Fatalf("trigger bye exit %d\nstdout: %s\nstderr: %s\nlogs:\n%s", code, out, errOut, logs())
		}
		out, errOut, code = r.strait(ctx, dir, nil, "runs", "watch", inFlight.ID, "--until-done", "--timeout", "2m")
		if code != 0 {
			t.Errorf("the run in flight did not complete: exit %d\nstdout: %s\nstderr: %s\nlogs:\n%s", code, out, errOut, logs())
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

// addWorkflow adds the workflow bye to the express app and mounts it, which makes the app's watcher reload.
func addWorkflow(t *testing.T, dir string) {
	t.Helper()
	bye := `import { defineWorkflow } from "@strait/ts";
import { Schema } from "effect";

export const bye = defineWorkflow(
  {
    name: "bye",
    input: Schema.Struct({ name: Schema.String }),
    output: Schema.Struct({ farewell: Schema.String }),
  },
  async ({ name }, step) => {
    const farewell = await step.run("say", () => ` + "`Bye, ${name}.`" + `);
    return { farewell };
  },
);
`
	if err := os.WriteFile(filepath.Join(dir, "src", "workflows", "bye.ts"), []byte(bye), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "src", "server.ts")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	src := strings.Replace(string(raw), "workflows: [hello]", "workflows: [hello, bye]", 1)
	src = `import { bye } from "./workflows/bye.js";` + "\n" + src
	if src == string(raw) {
		t.Fatal("server.ts has no `workflows: [hello]` to extend")
	}
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
}
