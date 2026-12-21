package localstack

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
)

const (
	defaultDockerBinary = "docker"
	waitDelay           = 5 * time.Second
)

// Command is one call of the docker CLI.
//
// Env holds extra KEY=VALUE pairs for the docker process. A value that must
// not show in the process list goes here and is named in Args as "-e KEY",
// which makes docker read it from its own environment.
type Command struct {
	// Args are the arguments after the docker binary.
	Args []string
	// Env is added to the environment of the docker process.
	Env []string
	// Stdout, when set, receives the output as it arrives and Run returns none.
	Stdout io.Writer
}

// Runner runs docker. ExecRunner is the real one; unit tests pass a fake.
type Runner interface {
	// Run runs the command and returns its standard output. A non-zero exit is a *CommandError.
	Run(ctx context.Context, c Command) ([]byte, error)
}

// CommandError is a docker call that exited non-zero.
type CommandError struct {
	// Subcommand is the first argument, such as "run". The rest of the arguments are left out of the message.
	Subcommand string
	ExitCode   int
	Stderr     string
	Err        error
}

// Error implements error.
func (e *CommandError) Error() string {
	msg := strings.TrimSpace(e.Stderr)
	if msg == "" {
		return fmt.Sprintf("docker %s exited with code %d", e.Subcommand, e.ExitCode)
	}
	return fmt.Sprintf("docker %s exited with code %d: %s", e.Subcommand, e.ExitCode, msg)
}

// Unwrap returns the cause.
func (e *CommandError) Unwrap() error {
	return e.Err
}

// ExecRunner runs the docker binary. The zero value uses "docker" from PATH.
type ExecRunner struct {
	Binary string
	// Environ returns the environment the docker process inherits. Nil means the environment of this process.
	Environ func() []string
}

// Run implements Runner.
func (r ExecRunner) Run(ctx context.Context, c Command) ([]byte, error) {
	bin := cmp.Or(r.Binary, defaultDockerBinary)
	cmd := exec.CommandContext(ctx, bin, c.Args...)
	environ := r.Environ
	if environ == nil {
		environ = os.Environ //nolint:forbidigo // the one place the real environment goes to docker; tests set ExecRunner.Environ
	}
	cmd.Env = append(environ(), c.Env...)
	cmd.WaitDelay = waitDelay
	var stdout, stderr bytes.Buffer
	if c.Stdout != nil {
		cmd.Stdout = c.Stdout
	} else {
		cmd.Stdout = &stdout
	}
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("docker %s: %w", subcommand(c.Args), ctxErr)
		}
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			return stdout.Bytes(), &CommandError{
				Subcommand: subcommand(c.Args),
				ExitCode:   exitErr.ExitCode(),
				Stderr:     stderr.String(),
				Err:        err,
			}
		}
		return nil, fmt.Errorf("run docker %s: %w", subcommand(c.Args), err)
	}
	return stdout.Bytes(), nil
}

func subcommand(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[0]
}
