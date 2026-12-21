package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"
)

const (
	groupPollInterval = 50 * time.Millisecond
	// signalBuffer lets a second Ctrl-C arrive without blocking the sender.
	signalBuffer = 2
)

// ExitError is a script that ended with an exit code other than zero, or that
// Run stopped because its context ended.
type ExitError struct {
	// Script is the name of the script.
	Script string
	// Code is the exit code. A script ended by a signal has 128 plus the signal number.
	Code int
	// Err is the cause: the context error when Run stopped the script, else the error of the process.
	Err error
}

// Error implements error.
func (e *ExitError) Error() string {
	if errors.Is(e.Err, context.Canceled) || errors.Is(e.Err, context.DeadlineExceeded) {
		return fmt.Sprintf("script %q stopped with exit code %d: %v", e.Script, e.Code, e.Err)
	}
	return fmt.Sprintf("script %q exited with code %d", e.Script, e.Code)
}

// Unwrap returns the cause.
func (e *ExitError) Unwrap() error {
	return e.Err
}

// Run runs a package.json script with the package manager, in Dir, in its own
// process group. env is added to the environment of the current process.
//
// SIGINT and SIGTERM sent to this process are forwarded to the group. When ctx
// ends, the group gets SIGTERM, and after StopGrace it is killed. A script that
// exits non-zero gives an *ExitError with its code; so does a script that ctx
// stopped, with ctx.Err() as the cause.
func (a App) Run(ctx context.Context, script string, env []string, stdout, stderr io.Writer) error {
	if !a.HasScript(script) {
		return fmt.Errorf("%w: %q (scripts: %s)", ErrScriptNotFound, script, strings.Join(a.ScriptNames(), ", "))
	}
	if err := ctx.Err(); err != nil {
		return &ExitError{Script: script, Code: 0, Err: err}
	}
	cmd := exec.CommandContext(context.WithoutCancel(ctx), string(a.PackageManager), a.runArgs(script)...) //nolint:gosec // G204: the package manager is one of four known names
	cmd.Dir = a.Dir
	cmd.Env = append(a.inheritedEnv(), env...)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	return runGroup(ctx, cmd, script, string(a.PackageManager)+" run "+script, a.stopGrace())
}

// Exec runs any command, not a script, in Dir and in its own process group, with the same signal and
// stop behavior as Run. argv[0] is looked up on PATH. The environment is the one of this process without
// the DropEnv names, plus env. A command that exits non-zero gives an *ExitError whose Script is argv[0].
func (a App) Exec(ctx context.Context, argv, env []string, stdout, stderr io.Writer) error {
	if len(argv) == 0 {
		return errors.New("no command to run")
	}
	if err := ctx.Err(); err != nil {
		return &ExitError{Script: argv[0], Code: 0, Err: err}
	}
	cmd := exec.CommandContext(context.WithoutCancel(ctx), argv[0], argv[1:]...) //nolint:gosec // G204: running the command the user gave is the point
	cmd.Dir = a.Dir
	cmd.Env = append(a.inheritedEnv(), env...)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	return runGroup(ctx, cmd, argv[0], argv[0], a.stopGrace())
}

// runGroup starts cmd in a process group of its own and waits for it. SIGINT and SIGTERM sent to this
// process are forwarded to the group; when ctx ends the group gets SIGTERM and, after grace, a kill.
func runGroup(ctx context.Context, cmd *exec.Cmd, script, what string, grace time.Duration) error {
	cmd.Stdin = nil
	configureGroup(cmd)

	sigs := make(chan os.Signal, signalBuffer)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigs)

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %s: %w", what, err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	for {
		select {
		case sig := <-sigs:
			signalGroup(cmd, sig)
		case <-ctx.Done():
			return stopGroup(cmd, done, script, ctx.Err(), grace)
		case err := <-done:
			return waitResult(script, err, nil)
		}
	}
}

// runArgs are the arguments of the package manager for the script and its Args.
func (a App) runArgs(script string) []string {
	args := []string{"run", script}
	if len(a.Args) == 0 {
		return args
	}
	if a.PackageManager == NPM {
		args = append(args, "--")
	}
	return append(args, a.Args...)
}

// inheritedEnv is the environment of this process without the DropEnv names.
func (a App) inheritedEnv() []string {
	environ := a.Environ
	if environ == nil {
		environ = os.Environ //nolint:forbidigo // the one place the real environment goes to the script; tests set App.Environ
	}
	env := environ()
	if len(a.DropEnv) == 0 {
		return env
	}
	return slices.DeleteFunc(env, func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return slices.Contains(a.DropEnv, name)
	})
}

// stopGroup ends the group: SIGTERM, then a kill after the grace period, and waits for the process.
func stopGroup(cmd *exec.Cmd, done <-chan error, script string, cause error, graceFor time.Duration) error {
	terminateGroup(cmd)
	grace := time.NewTimer(graceFor)
	defer grace.Stop()
	var waitErr error
	select {
	case waitErr = <-done:
	case <-grace.C:
		killGroup(cmd)
		return waitResult(script, <-done, cause)
	}
	// The main process is gone; anything it started that ignores SIGTERM gets the rest of the grace period.
	for groupAlive(cmd) {
		select {
		case <-grace.C:
			killGroup(cmd)
			return waitResult(script, waitErr, cause)
		case <-time.After(groupPollInterval):
		}
	}
	return waitResult(script, waitErr, cause)
}

func waitResult(script string, err, cause error) error {
	if err == nil {
		if cause != nil {
			return &ExitError{Script: script, Code: 0, Err: cause}
		}
		return nil
	}
	if ee, ok := errors.AsType[*exec.ExitError](err); ok {
		out := &ExitError{Script: script, Code: exitCode(ee), Err: err}
		if cause != nil {
			out.Err = cause
		}
		return out
	}
	return fmt.Errorf("run script %q: %w", script, err)
}
