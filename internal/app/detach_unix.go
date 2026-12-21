//go:build !windows

package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// wrapperScript runs the command in "$@" and writes its exit code to the file named by $1 when it ends on
// its own, so a later process can read how the script ended. A script stopped by StopGroup leaves no file.
const wrapperScript = `f=$1; shift; "$@"; code=$?; printf '%s' "$code" > "$f"; exit "$code"`

// wrapperName is the $0 of the wrapper shell. It shows in the argument list of the group leader, which is how
// ownGroup tells a group this package started from a process that later got the same number.
const wrapperName = "strait-app"

// argsRereads and argsRereadDelay bound how long ownGroup waits for a leader with no arguments to show
// them: a program that has just started shows them within a few milliseconds.
const (
	argsRereads     = 10
	argsRereadDelay = 10 * time.Millisecond
)

// psTimeout bounds the call of ps that reads the arguments of a process where /proc has none.
const psTimeout = 2 * time.Second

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
func (a App) Start(ctx context.Context, script string, env []string, logFile *os.File, exitFile string) (int, error) {
	if !a.HasScript(script) {
		return 0, fmt.Errorf("%w: %q (scripts: %s)", ErrScriptNotFound, script, strings.Join(a.ScriptNames(), ", "))
	}
	args := append([]string{"-c", wrapperScript, wrapperName, exitFile, string(a.PackageManager)}, a.runArgs(script)...)
	// The script must outlive this process and the caller's context, so cancelling ctx does not end it.
	cmd := exec.CommandContext(context.WithoutCancel(ctx), "sh", args...)
	cmd.Dir = a.Dir
	cmd.Env = append(a.inheritedEnv(), env...)
	cmd.Stdout, cmd.Stderr = logFile, logFile
	cmd.Stdin = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("start %s run %s in the background: %w", a.PackageManager, script, err)
	}
	// Reap the process if this one outlives it; when this process exits first, init does. The goroutine
	// ends with the process: nothing else holds it.
	go func() { _ = cmd.Wait() }()
	return cmd.Process.Pid, nil
}

// GroupAlive reports whether the process group pid, as Start created it, still has a process. A group
// that exists under that number but was not started by Start, such as one that got the number after a
// reboot, is not ours and reports false.
func GroupAlive(ctx context.Context, pid int) bool {
	if pid <= 1 {
		return false
	}
	err := syscall.Kill(-pid, 0)
	if err != nil && !errors.Is(err, syscall.EPERM) {
		return false
	}
	return ownGroup(ctx, pid)
}

// ownGroup reports whether the group led by pid is one Start started. The kernel never gives a number
// to a new process while a group of that number still has members, so when the leader is gone the
// members left are ours. When the leader is there, its arguments must show the wrapper of Start: a
// recorded pid that a reboot gave to another program fails this check, so StopGroup never signals it.
// When the arguments cannot be read the group is not treated as ours: it is safer to leave a process
// running than to signal one that is not ours.
func ownGroup(ctx context.Context, pid int) bool {
	if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
		return true
	}
	for attempt := 0; ; attempt++ {
		info, ok := readProcess(ctx, pid)
		if !ok {
			// The leader may have ended between the two checks: its members are then ours.
			return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
		}
		if !info.noArgs {
			return strings.Contains(info.args, wrapperName)
		}
		// A zombie leader is the one Start started, and the members left are ours. A leader with no
		// arguments that is not a zombie is either on its way out or a program that is just starting: the
		// kernel shows no arguments for a moment after exec. Read again until the arguments appear or the
		// process becomes a zombie; one that stays without arguments is treated as on its way out.
		if info.zombie || attempt == argsRereads {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(argsRereadDelay):
		}
	}
}

// processInfo is what ownGroup needs to know about the leader of a group.
type processInfo struct {
	args string
	// noArgs is true when the process shows no argument list: it has ended or is exiting, or it has just
	// started a new program and its arguments are not set yet.
	noArgs bool
	// zombie is true for a process that has ended and is not reaped yet.
	zombie bool
}

// readProcess reads the state and argument list of a process: from /proc where it exists, else from ps,
// which macOS has and /proc it lacks.
func readProcess(ctx context.Context, pid int) (processInfo, bool) {
	id := strconv.Itoa(pid)
	if stat, err := os.ReadFile("/proc/" + id + "/stat"); err == nil {
		// The state is the first field after the command name, which is in parentheses and may hold spaces.
		i := strings.LastIndex(string(stat), ") ")
		cmdline, cmdErr := os.ReadFile("/proc/" + id + "/cmdline")
		if i < 0 || cmdErr != nil {
			return processInfo{}, false
		}
		zombie := strings.HasPrefix(string(stat)[i+2:], "Z")
		return processInfo{args: strings.ReplaceAll(string(cmdline), "\x00", " "), noArgs: len(cmdline) == 0 || zombie, zombie: zombie}, true
	}
	ctx, cancel := context.WithTimeout(ctx, psTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ps", "-o", "stat=,command=", "-p", id).Output()
	if err != nil {
		return processInfo{}, false
	}
	state, args, _ := strings.Cut(strings.TrimSpace(string(out)), " ")
	args = strings.TrimSpace(args)
	// ps shows the name in parentheses for a process that has no argument list left.
	zombie := strings.HasPrefix(state, "Z")
	return processInfo{args: args, noArgs: args == "" || zombie || strings.HasPrefix(args, "("), zombie: zombie}, true
}

// StopGroup ends the process group pid: SIGTERM, then SIGKILL when it is still there after grace. It
// returns nil when the group is gone, including when it was gone before the call, and when the number
// belongs to a group Start did not start. The pid must be one Start returned; 1 and below are refused.
func StopGroup(ctx context.Context, pid int, grace time.Duration) error {
	if pid <= 1 {
		return fmt.Errorf("refusing to stop process group %d", pid)
	}
	if !GroupAlive(ctx, pid) {
		return nil
	}
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	if waitGone(ctx, pid, grace) {
		return nil
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	if waitGone(ctx, pid, killWait) {
		return nil
	}
	return fmt.Errorf("process group %d did not end after SIGKILL", pid)
}

func waitGone(ctx context.Context, pid int, limit time.Duration) bool {
	deadline := time.Now().Add(limit)
	for GroupAlive(ctx, pid) {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(stopPollInterval)
	}
	return true
}
