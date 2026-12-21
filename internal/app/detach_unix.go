//go:build !windows

package app

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// wrapperScript runs the command in "$@" and writes its exit code to the file named by $1 when it ends on
// its own, so a later process can read how the script ended. A script stopped by StopGroup leaves no file.
const wrapperScript = `f=$1; shift; "$@"; code=$?; printf '%s' "$code" > "$f"; exit "$code"`

// stopPollInterval paces the wait of StopGroup.
const stopPollInterval = 50 * time.Millisecond

// killWait is how long StopGroup waits for the group to be gone after the kill.
const killWait = 2 * time.Second

// Start runs a package.json script in the background, in a session and process group of its own, and
// returns its pid, which is also its process group id, at once. The script keeps running after this
// process exits. Its standard output and error go to logFile, which the caller opens (append mode, 0600)
// and may close after Start returns. Standard input is empty. When the script ends on its own its exit
// code is written to exitFile; a script that StopGroup stopped leaves no file.
//
// DropEnv names are removed from the inherited environment and env is added, as in Run.
func (a App) Start(script string, env []string, logFile *os.File, exitFile string) (int, error) {
	if !a.HasScript(script) {
		return 0, fmt.Errorf("%w: %q (scripts: %s)", ErrScriptNotFound, script, strings.Join(a.ScriptNames(), ", "))
	}
	args := append([]string{"-c", wrapperScript, "strait-app", exitFile, string(a.PackageManager)}, a.runArgs(script)...)
	cmd := exec.Command("sh", args...) //nolint:gosec // a fixed script; the package manager is one of four known names
	cmd.Dir = a.Dir
	cmd.Env = append(a.inheritedEnv(), env...)
	cmd.Stdout, cmd.Stderr = logFile, logFile
	cmd.Stdin = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("start %s run %s in the background: %w", a.PackageManager, script, err)
	}
	// Reap the process if this one outlives it; when this process exits first, init does.
	go func() { _ = cmd.Wait() }()
	return cmd.Process.Pid, nil
}

// GroupAlive reports whether any process of the process group pid still exists.
func GroupAlive(pid int) bool {
	if pid <= 1 {
		return false
	}
	err := syscall.Kill(-pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// StopGroup ends the process group pid: SIGTERM, then SIGKILL when it is still there after grace. It
// returns nil when the group is gone, including when it was gone before the call. The pid must be one
// Start returned: a group id that is not ours is refused only for 1 and below.
func StopGroup(pid int, grace time.Duration) error {
	if pid <= 1 {
		return fmt.Errorf("refusing to stop process group %d", pid)
	}
	if !GroupAlive(pid) {
		return nil
	}
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	if waitGone(pid, grace) {
		return nil
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	if waitGone(pid, killWait) {
		return nil
	}
	return fmt.Errorf("process group %d did not end after SIGKILL", pid)
}

func waitGone(pid int, limit time.Duration) bool {
	deadline := time.Now().Add(limit)
	for GroupAlive(pid) {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(stopPollInterval)
	}
	return true
}
