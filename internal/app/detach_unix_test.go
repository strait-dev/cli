//go:build !windows

package app_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/strait-dev/cli/internal/app"
)

func openLog(t *testing.T) (file *os.File, path string) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "app.log")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f, path
}

func TestStartRunsInTheBackgroundAndRecordsTheExitCode(t *testing.T) {
	t.Parallel()
	a := project(t, map[string]string{"dev": `echo "hello $STRAIT_API_URL"; echo oops >&2; exit 7`})
	logFile, logPath := openLog(t)
	exitFile := filepath.Join(t.TempDir(), "exit")

	pid, err := a.Start(t.Context(), "dev", []string{"STRAIT_API_URL=http://127.0.0.1:9"}, logFile, exitFile)
	if err != nil {
		t.Fatal(err)
	}
	if pid <= 1 {
		t.Fatalf("pid = %d", pid)
	}
	waitFor(t, "the exit file", func() bool { _, err := os.Stat(exitFile); return err == nil })
	raw, _ := os.ReadFile(exitFile)
	if string(raw) != "7" {
		t.Errorf("exit file = %q, want 7", raw)
	}
	log, _ := os.ReadFile(logPath)
	for _, want := range []string{"hello http://127.0.0.1:9", "oops"} {
		if !strings.Contains(string(log), want) {
			t.Errorf("log lacks %q: %q", want, log)
		}
	}
	waitFor(t, "the group to end", func() bool { return !app.GroupAlive(t.Context(), pid) })
}

func TestStartDropsTheInheritedConnectionEnv(t *testing.T) {
	t.Setenv("STRAIT_API_KEY", "from-the-user")
	a := project(t, map[string]string{"dev": `echo "key=[$STRAIT_API_KEY]"`})
	a.DropEnv = []string{"STRAIT_API_KEY"}
	logFile, logPath := openLog(t)
	exitFile := filepath.Join(t.TempDir(), "exit")
	if _, err := a.Start(t.Context(), "dev", nil, logFile, exitFile); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the exit file", func() bool { _, err := os.Stat(exitFile); return err == nil })
	log, _ := os.ReadFile(logPath)
	if !strings.Contains(string(log), "key=[]") {
		t.Errorf("the dropped variable reached the script: %q", log)
	}
}

func TestStartUnknownScript(t *testing.T) {
	t.Parallel()
	a := project(t, map[string]string{"dev": "exit 0"})
	f, _ := openLog(t)
	if _, err := a.Start(t.Context(), "nope", nil, f, filepath.Join(t.TempDir(), "x")); !errors.Is(err, app.ErrScriptNotFound) {
		t.Fatalf("err = %v, want ErrScriptNotFound", err)
	}
}

func TestStopGroupEndsEverythingTheScriptStarted(t *testing.T) {
	t.Parallel()
	a := project(t, map[string]string{"dev": "sleep 60 & sleep 60; wait"})
	logFile, _ := openLog(t)
	pid, err := a.Start(t.Context(), "dev", nil, logFile, filepath.Join(t.TempDir(), "exit"))
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the group to run", func() bool { return app.GroupAlive(t.Context(), pid) })
	if err := app.StopGroup(t.Context(), pid, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the group to end", func() bool { return !app.GroupAlive(t.Context(), pid) })
	if err := app.StopGroup(t.Context(), pid, time.Second); err != nil {
		t.Errorf("stopping a group that is gone: %v", err)
	}
}

func TestStopGroupKillsAScriptThatIgnoresSIGTERM(t *testing.T) {
	t.Parallel()
	a := project(t, map[string]string{"dev": `trap '' TERM; while :; do sleep 1; done`})
	logFile, _ := openLog(t)
	pid, err := a.Start(t.Context(), "dev", nil, logFile, filepath.Join(t.TempDir(), "exit"))
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the group to run", func() bool { return app.GroupAlive(t.Context(), pid) })
	time.Sleep(200 * time.Millisecond) // let the shell install its trap
	start := time.Now()
	if err := app.StopGroup(t.Context(), pid, 300*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) < 250*time.Millisecond {
		t.Errorf("the group was killed before the grace ended")
	}
	waitFor(t, "the group to end", func() bool { return !app.GroupAlive(t.Context(), pid) })
}

func TestStopGroupRefusesPid1(t *testing.T) {
	t.Parallel()
	for _, pid := range []int{0, 1, -5} {
		if err := app.StopGroup(t.Context(), pid, time.Millisecond); err == nil {
			t.Errorf("StopGroup(%d) = nil, want an error", pid)
		}
	}
}

// TestStopGroupLeavesAGroupThatIsNotOurs covers a recorded pid that another program got after a reboot: the
// group exists, but it was not started by Start, so it must be neither reported as running nor signaled.
func TestStopGroupLeavesAGroupThatIsNotOurs(t *testing.T) {
	t.Parallel()
	other := exec.CommandContext(context.WithoutCancel(t.Context()), "sleep", "30")
	other.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() {
		_ = other.Wait()
		close(ended)
	}()
	t.Cleanup(func() {
		_ = other.Process.Kill()
		<-ended
	})
	pid := other.Process.Pid
	if app.GroupAlive(t.Context(), pid) {
		t.Errorf("GroupAlive(%d) = true for a group Start did not start", pid)
	}
	if err := app.StopGroup(t.Context(), pid, time.Second); err != nil {
		t.Errorf("StopGroup: %v", err)
	}
	select {
	case <-ended:
		t.Error("the process of another program was signaled")
	case <-time.After(300 * time.Millisecond):
	}
}

func TestExecRunsAnyCommandWithEnvAndExitCode(t *testing.T) {
	a := app.App{Dir: t.TempDir(), DropEnv: []string{"STRAIT_API_KEY"}}
	t.Setenv("STRAIT_API_KEY", "from-the-user")
	var out, errb bytes.Buffer
	err := a.Exec(t.Context(), []string{"sh", "-c", `echo "k=[$STRAIT_API_KEY] u=$STRAIT_API_URL"; echo bad >&2; exit 4`},
		[]string{"STRAIT_API_URL=http://127.0.0.1:9"}, &out, &errb)
	var ee *app.ExitError
	if !errors.As(err, &ee) || ee.Code != 4 || ee.Script != "sh" {
		t.Fatalf("err = %v, want ExitError code 4", err)
	}
	if strings.TrimSpace(out.String()) != "k=[] u=http://127.0.0.1:9" || strings.TrimSpace(errb.String()) != "bad" {
		t.Errorf("out = %q, err = %q", out.String(), errb.String())
	}
	if err := a.Exec(t.Context(), nil, nil, nil, nil); err == nil {
		t.Error("Exec with no command must fail")
	}
	if err := a.Exec(t.Context(), []string{"strait-no-such-command"}, nil, nil, nil); err == nil {
		t.Error("Exec of a missing command must fail")
	}
}
