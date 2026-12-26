//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// workerApp is a project that runs one job on a worker, set up as the guide says: it registers the job
// with the stack's signing secret, then runs the worker.
const workerApp = `import { createClient, defineApp, defineJob, register } from "@strait/ts";
import { createWorker } from "@strait/ts/worker";
import { Schema } from "effect";

export const ping = defineJob(
  { slug: "ping", input: Schema.Struct({ name: Schema.String }) },
  async ({ name }) => ({ pong: name }),
);

const app = defineApp({ jobs: [ping] });
await register(createClient(), app, { worker: true, signingSecret: process.env["STRAIT_SIGNING_SECRET"] });
await createWorker({ jobs: [ping] }).run();
`

// TestE2EDevWorkerAppRunsAJob runs a worker app in `strait dev --detach`: the dev does not wait for a URL
// the worker never opens, syncs nothing, returns once the worker is connected, and a job triggered right
// after with no key runs on the worker and completes.
// It needs STRAIT_TS_PACKAGE and npm, as TestE2EDevAppRunsAWorkflow does.
func TestE2EDevWorkerAppRunsAJob(t *testing.T) {
	pkg := os.Getenv(straitTSPackageEnv)
	if pkg == "" {
		t.Skipf("%s is not set: pass a version of @strait/ts such as 0.8.1, or a tarball path", straitTSPackageEnv)
	}
	if _, err := exec.LookPath("npm"); err != nil {
		t.Skipf("npm is not on PATH: %v", err)
	}
	spec, err := dependencySpec(pkg)
	if err != nil {
		t.Fatalf("%s: %v", straitTSPackageEnv, err)
	}
	r := newDevRig(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Minute)
	defer cancel()

	dir := filepath.Join(t.TempDir(), "worker")
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o750); err != nil {
		t.Fatal(err)
	}
	pkgJSON, err := json.Marshal(map[string]any{
		"name": "worker", "private": true, "type": "module",
		"scripts": map[string]string{"dev": "tsx src/worker.ts"},
		"dependencies": map[string]string{
			straitTSDependency: spec, "effect": "^4.2.1", "tsx": "^4.23.16",
			"@bufbuild/protobuf": "^2", "@connectrpc/connect": "^2", "@connectrpc/connect-node": "^2",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string][]byte{"package.json": pkgJSON, filepath.Join("src", "worker.ts"): []byte(workerApp)} {
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	runStep(t, dir, nil, "npm", "install", "--no-audit", "--no-fund")

	upCtx, upCancel := context.WithTimeout(ctx, devReadyWait)
	defer upCancel()
	start := time.Now()
	out, errOut, code := r.strait(upCtx, dir, nil, "dev", "--detach", "--image", r.image)
	if code != 0 {
		t.Fatalf("dev --detach exit %d\nstdout: %s\nstderr: %s", code, out, errOut)
	}
	var started struct {
		App struct {
			Running bool `json:"running"`
		} `json:"app"`
		Sync struct {
			Skipped bool `json:"skipped"`
		} `json:"sync"`
		Worker struct {
			Connected bool `json:"connected"`
		} `json:"worker"`
	}
	if err := json.Unmarshal([]byte(out), &started); err != nil || !started.App.Running || !started.Sync.Skipped || !started.Worker.Connected {
		t.Fatalf("dev --detach = %v, want the worker running and connected, and the sync skipped\n%s", err, out)
	}
	if took := time.Since(start); took > devReadyWait/2 {
		t.Errorf("dev --detach took %s: it waited for a URL the worker never opens", took.Round(time.Second))
	}

	out, errOut, code = r.strait(ctx, dir, nil, "trigger", "ping", "-f", "name=Ada", "--wait", "--timeout", "3m")
	if code != 0 || !strings.Contains(out, `"pong"`) || !strings.Contains(out, "Ada") {
		logs, logsErr, _ := r.strait(ctx, dir, nil, "dev", "logs", "--app")
		t.Fatalf("trigger ping exit %d, want 0 with the job's output\nstdout: %s\nstderr: %s\napp: %s%s", code, out, errOut, logs, logsErr)
	}

	if _, _, code := r.strait(ctx, dir, nil, "dev", "sync"); code != 3 {
		t.Errorf("dev sync of a worker app exit %d, want 3", code)
	}
}
