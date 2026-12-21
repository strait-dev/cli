//go:build !windows

package app_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/strait-dev/cli/internal/app"
)

// syncBuffer is a bytes.Buffer safe to read while a script writes to it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// project makes a folder whose scripts are shell files, and a fake `npm` on PATH that runs
// `npm run NAME` as `sh ./NAME.sh`. It returns the detected app.
func project(t *testing.T, scripts map[string]string) app.App {
	t.Helper()
	files := map[string]string{}
	names := make([]string, 0, len(scripts))
	for name, body := range scripts {
		files[name+".sh"] = body
		names = append(names, `"`+name+`":"sh ./`+name+`.sh"`)
	}
	files["package.json"] = `{"name":"fixture","scripts":{` + strings.Join(names, ",") + `}}`
	dir := fixture(t, files)

	bin := t.TempDir()
	fake := filepath.Join(bin, "npm")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nexec sh \"./$2.sh\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	a, err := app.Detect(dir)
	if err != nil {
		t.Fatal(err)
	}
	// The fake is named by its path, so the test needs no PATH of its own and can run in parallel.
	a.PackageManager = app.PackageManager(fake)
	return a
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRunCarriesTheExitCode(t *testing.T) {
	t.Parallel()
	a := project(t, map[string]string{"ok": "exit 0", "fail": "echo boom >&2; exit 7"})
	if err := a.Run(t.Context(), "ok", nil, nil, nil); err != nil {
		t.Fatalf("ok: %v", err)
	}
	var stderr bytes.Buffer
	err := a.Run(t.Context(), "fail", nil, nil, &stderr)
	var ee *app.ExitError
	if !errors.As(err, &ee) || ee.Code != 7 || ee.Script != "fail" {
		t.Fatalf("err = %v, want ExitError code 7", err)
	}
	if strings.TrimSpace(stderr.String()) != "boom" {
		t.Errorf("stderr = %q", stderr.String())
	}
}

func TestRunPassesEnvAndSeparatesStreams(t *testing.T) {
	t.Parallel()
	a := project(t, map[string]string{"show": `echo "out:$STRAIT_API_URL"; echo "err:$STRAIT_API_KEY" >&2`})
	var out, errb bytes.Buffer
	err := a.Run(t.Context(), "show", []string{"STRAIT_API_URL=http://127.0.0.1:9", "STRAIT_API_KEY=k"}, &out, &errb)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out.String()) != "out:http://127.0.0.1:9" || strings.TrimSpace(errb.String()) != "err:k" {
		t.Errorf("out=%q err=%q", out.String(), errb.String())
	}
}

func TestRunUnknownScript(t *testing.T) {
	t.Parallel()
	a := project(t, map[string]string{"dev": "exit 0"})
	err := a.Run(t.Context(), "test", nil, nil, nil)
	if !errors.Is(err, app.ErrScriptNotFound) || !strings.Contains(err.Error(), "dev") {
		t.Errorf("err = %v", err)
	}
}

func TestRunCancelStopsTheWholeGroup(t *testing.T) {
	t.Parallel()
	a := project(t, map[string]string{"dev": "sleep 300 &\necho $! > child.pid\necho ready\nwait\n"})
	var out syncBuffer
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	errc := make(chan error, 1)
	go func() { errc <- a.Run(ctx, "dev", nil, &out, nil) }()
	waitFor(t, "the script to start", func() bool { return strings.Contains(out.String(), "ready") })

	raw, err := os.ReadFile(filepath.Join(a.Dir, "child.pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("the grandchild must be running before the cancel: %v", err)
	}

	cancel()
	select {
	case err := <-errc:
		var ee *app.ExitError
		if !errors.As(err, &ee) || !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want an ExitError caused by context.Canceled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after the cancel")
	}
	waitFor(t, "the grandchild to die", func() bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) })
}

func TestRunKillsAScriptThatIgnoresSIGTERM(t *testing.T) {
	t.Parallel()
	a := project(t, map[string]string{"stubborn": "trap '' TERM\necho ready\nwhile :; do sleep 0.05; done\n"})
	a.StopGrace = 200 * time.Millisecond
	var out syncBuffer
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	errc := make(chan error, 1)
	go func() { errc <- a.Run(ctx, "stubborn", nil, &out, nil) }()
	waitFor(t, "the script to start", func() bool { return strings.Contains(out.String(), "ready") })
	start := time.Now()
	cancel()
	select {
	case err := <-errc:
		var ee *app.ExitError
		if !errors.As(err, &ee) {
			t.Fatalf("err = %v", err)
		}
		if ee.Code != 128+int(syscall.SIGKILL) {
			t.Errorf("code = %d, want %d", ee.Code, 128+int(syscall.SIGKILL))
		}
		if time.Since(start) > 4*time.Second {
			t.Errorf("took %v", time.Since(start))
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return")
	}
}

// TestRunForwardsSIGINT stays serial: it signals the test process, and every Run of a parallel test would forward that signal too.
func TestRunForwardsSIGINT(t *testing.T) { //nolint:paralleltest // see above
	a := project(t, map[string]string{"dev": "trap 'exit 42' INT\necho ready\nwhile :; do sleep 0.05; done\n"})
	var out syncBuffer
	errc := make(chan error, 1)
	go func() { errc <- a.Run(t.Context(), "dev", nil, &out, nil) }()
	waitFor(t, "the script to start", func() bool { return strings.Contains(out.String(), "ready") })
	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-errc:
		var ee *app.ExitError
		if !errors.As(err, &ee) || ee.Code != 42 {
			t.Fatalf("err = %v, want exit code 42 from the forwarded SIGINT", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("SIGINT was not forwarded")
	}
}

func TestRunStartsNothingWhenTheManagerIsMissing(t *testing.T) {
	dir := fixture(t, map[string]string{"package.json": `{"scripts":{"dev":"x"},"packageManager":"bun@1"}`})
	a, err := app.Detect(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	err = a.Run(t.Context(), "dev", nil, nil, nil)
	if !errors.Is(err, exec.ErrNotFound) {
		t.Errorf("err = %v, want exec.ErrNotFound", err)
	}
}
