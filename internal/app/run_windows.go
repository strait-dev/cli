//go:build windows

package app

import (
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

const (
	createNewProcessGroup = 0x00000200
	ctrlBreakEvent        = 1
)

var generateConsoleCtrlEvent = syscall.NewLazyDLL("kernel32.dll").NewProc("GenerateConsoleCtrlEvent")

// configureGroup starts the script in a new process group, so a console event can be sent to it alone.
func configureGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNewProcessGroup}
}

// signalGroup asks the group to stop with a CTRL_BREAK event, the nearest thing Windows has to
// SIGTERM for a console program. Any signal maps to it.
func signalGroup(cmd *exec.Cmd, _ os.Signal) {
	if cmd.Process == nil {
		return
	}
	_, _, _ = generateConsoleCtrlEvent.Call(ctrlBreakEvent, uintptr(cmd.Process.Pid))
}

func terminateGroup(cmd *exec.Cmd) { signalGroup(cmd, nil) }

// killGroup ends the process and its children with taskkill /T, which walks the process tree.
func killGroup(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	_ = exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid)).Run() //nolint:gosec // a pid we started
}

// groupAlive is false: Windows has no process group to poll, and killGroup walks the tree.
func groupAlive(*exec.Cmd) bool { return false }

func exitCode(ee *exec.ExitError) int { return ee.ExitCode() }
