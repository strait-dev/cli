//go:build e2e

// Package e2e runs the CLI's modules against real Docker. It needs Docker, git and network
// access: it clones the public strait-dev/strait repository (branch master) and builds the server
// image from apps/strait/Dockerfile.
//
// Set STRAIT_E2E_SERVER_DIR to a checkout of apps/strait to skip the clone, and STRAIT_E2E_IMAGE
// to an image to skip the build. STRAIT_E2E_IMAGE=default runs the image the CLI picks by itself,
// with no --image and no STRAIT_DEV_IMAGE.
//
//	go test -tags e2e -timeout 30m ./e2e/ -run TestE2ELocalStack -v
package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/strait-dev/cli/internal/localstack"
)

const (
	serverRepo   = "https://github.com/strait-dev/strait"
	serverBranch = "master"
	// defaultImageMode is the STRAIT_E2E_IMAGE value that runs the default image of the CLI.
	defaultImageMode = "default"
	buildTimeout     = 20 * time.Minute
)

func run(ctx context.Context, t *testing.T, dir, name string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, tail(out.String()))
	}
	return out.String()
}

func tail(s string) string {
	const keep = 4000
	if len(s) > keep {
		return "..." + s[len(s)-keep:]
	}
	return s
}

func serverImage(t *testing.T) string {
	t.Helper()
	switch img := os.Getenv("STRAIT_E2E_IMAGE"); img {
	case defaultImageMode:
		return localstack.DefaultImage
	case "":
	default:
		return img
	}
	ctx, cancel := context.WithTimeout(context.Background(), buildTimeout)
	defer cancel()
	srcDir := os.Getenv("STRAIT_E2E_SERVER_DIR")
	if srcDir == "" {
		repo := filepath.Join(t.TempDir(), "strait")
		run(ctx, t, "", "git", "clone", "--depth", "1", "--branch", serverBranch, serverRepo, repo)
		t.Logf("cloned %s at %s", serverRepo, strings.TrimSpace(run(ctx, t, repo, "git", "rev-parse", "--short", "HEAD")))
		srcDir = filepath.Join(repo, "apps", "strait")
	}
	suffix := make([]byte, 4)
	_, _ = rand.Read(suffix)
	image := "strait-e2e:" + hex.EncodeToString(suffix)
	start := time.Now()
	run(ctx, t, srcDir, "docker", "build", "--tag", image, "--file", "Dockerfile", ".")
	t.Logf("built %s in %s", image, time.Since(start).Round(time.Second))
	t.Cleanup(func() { _ = exec.Command("docker", "rmi", "--force", image).Run() })
	return image
}

func dockerList(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).Output()
	if err != nil {
		t.Fatalf("docker %s: %v", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out))
}

type testLog struct{ t *testing.T }

func (l testLog) Write(p []byte) (int, error) {
	l.t.Log(strings.TrimSpace(string(p)))
	return len(p), nil
}

func TestE2ELocalStack(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker is not installed")
	}
	image := serverImage(t)

	suffix := make([]byte, 3)
	_, _ = rand.Read(suffix)
	name := "strait-e2e-" + hex.EncodeToString(suffix)
	stateDir := filepath.Join(t.TempDir(), "state")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	stack, err := localstack.Start(ctx, localstack.Options{
		Image: image, Name: name, StateDir: stateDir, Logs: testLog{t},
		ReadyTimeout: 5 * time.Minute,
	})
	if err != nil {
		t.Fatalf("Start: %v (code %s, hint %s)", err, localstack.CodeOf(err), localstack.HintOf(err))
	}
	stopped := false
	t.Cleanup(func() {
		if stopped {
			return
		}
		c, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		_ = stack.Stop(c)
	})
	t.Logf("api %s, workers %s, project %s", stack.APIURL, stack.WorkerAddr, stack.ProjectID)

	get := func(path, bearer string) (int, []byte) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, stack.APIURL+path, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, body
	}

	if code, body := get("/health/ready", ""); code != http.StatusOK {
		t.Fatalf("/health/ready = %d: %s", code, body)
	}
	if stack.Key.IsZero() {
		t.Fatal("seeding gave no key")
	}
	code, body := get("/v2/me", stack.Key.Reveal())
	if code != http.StatusOK {
		t.Fatalf("GET /v2/me = %d: %s", code, body)
	}
	var me struct {
		Kind        string   `json:"kind"`
		ProjectID   string   `json:"project_id"`
		Permissions []string `json:"permissions"`
	}
	if err := json.Unmarshal(body, &me); err != nil {
		t.Fatal(err)
	}
	t.Logf("/v2/me: kind=%s project=%s permissions=%v", me.Kind, me.ProjectID, me.Permissions)
	if me.Kind != "api_key" || me.ProjectID == "" {
		t.Errorf("/v2/me = %s", body)
	}
	if code, _ := get("/v2/me", ""); code != http.StatusUnauthorized {
		t.Errorf("GET /v2/me without a key = %d, want 401", code)
	}

	status, err := stack.Status(ctx)
	if err != nil || !status.Running || !status.Ready {
		t.Fatalf("Status = %+v, %v", status, err)
	}
	var logs bytes.Buffer
	if err := stack.Logs(ctx, &logs, false); err != nil || logs.Len() == 0 {
		t.Errorf("Logs: %d bytes, %v", logs.Len(), err)
	}
	if strings.Contains(logs.String(), stack.Key.Reveal()) {
		t.Error("the server log holds the API key")
	}

	// A later process: Load from the state file.
	loaded, err := localstack.Load(t.Context(), stateDir)
	if err != nil || loaded.APIURL != stack.APIURL {
		t.Fatalf("Load: %v", err)
	}

	start := time.Now()
	stopCtx, stopCancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer stopCancel()
	if err := loaded.Stop(stopCtx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	stopped = true
	t.Logf("stopped in %s", time.Since(start).Round(time.Millisecond))

	filter := "label=" + "dev.strait.stack=" + name
	if out := dockerList(t, "ps", "-a", "--filter", filter, "--format", "{{.Names}}"); out != "" {
		t.Errorf("containers left: %s", out)
	}
	if out := dockerList(t, "network", "ls", "--filter", filter, "--format", "{{.Name}}"); out != "" {
		t.Errorf("networks left: %s", out)
	}
	if out := dockerList(t, "volume", "ls", "--filter", filter, "--format", "{{.Name}}"); out != "" {
		t.Errorf("volumes left: %s", out)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "dev.json")); !os.IsNotExist(err) {
		t.Errorf("dev.json left: %v", err)
	}
	u, _ := url.Parse(stack.APIURL)
	if resp, err := http.Get("http://" + u.Host + "/health/ready"); err == nil {
		_ = resp.Body.Close()
		t.Error("the API still answers after Stop")
	}
}
