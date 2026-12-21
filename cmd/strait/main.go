package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/strait-dev/cli/internal/api"
	"github.com/strait-dev/cli/internal/credentials"
	"github.com/strait-dev/cli/internal/localstack"
	"github.com/strait-dev/cli/internal/output"
	"github.com/strait-dev/cli/internal/styles"
)

var (
	version = "0.2.0-dev"
	commit  = "none"
	date    = "unknown"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr) // printdata-ok: the process entry point owns the real streams
	cancel()
	os.Exit(code)
}

// run executes the CLI with args and returns its exit code. Machine output goes
// to stdout and styled text to stderr; both are parameters so tests need no
// process-wide swap.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return runWith(ctx, args, stdout, stderr, osEnvironment())
}

// environment is what the CLI reads from the machine: environment variables,
// the stored keys and the terminal. Tests pass their own.
type environment struct {
	// Getenv reads an environment variable.
	Getenv func(string) string
	// Credentials holds the keys of the contexts. STRAIT_API_KEY wins over it.
	Credentials *credentials.Store
	// OpenBrowser opens a URL for `strait login`. Nil opens nothing.
	OpenBrowser func(ctx context.Context, url string) error
	// Terminal reports whether stdin and stdout are terminals. Nil asks the process.
	Terminal func() (stdin, stdout bool)
	// Sleep waits between polls of the device code. Nil uses a timer.
	Sleep func(ctx context.Context, d time.Duration) error
	// DevSecrets keeps the key and signing secret of the local stack of `strait dev`, apart from the
	// key of a login. Nil keeps them in dev.json.
	DevSecrets localstack.SecretStore
}

func osEnvironment() environment {
	return environment{
		Getenv:      os.Getenv,
		Credentials: credentials.New(credentials.Options{Getenv: os.Getenv}),
		OpenBrowser: openBrowser,
		DevSecrets:  localstack.NewCredentialSecrets(credentials.Options{Getenv: os.Getenv, Warn: os.Stderr}),
	}
}

func runWith(ctx context.Context, args []string, stdout, stderr io.Writer, env environment) (exitCode int) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(stderr, "fatal: %v\n", r)
			exitCode = ExitPanic
		}
	}()

	// cobra hands ctx to every command through ExecuteContext and cmd.Context(), so the commands built here take none.
	root, state := newRootCommand(args, stdout, stderr, env) //nolint:contextcheck // false positive: ctx reaches the commands through root.ExecuteContext(ctx) below
	if err := root.ExecuteContext(ctx); err != nil {
		return reportError(state, err, args, stdout, stderr)
	}
	return ExitOK
}

// reportError prints err as the JSON error on stdout (when stdout is not a
// terminal, or with --format json) or as one styled line on stderr, and returns
// the exit code for it.
func reportError(state *appState, err error, args []string, stdout, stderr io.Writer) int {
	// cobra's own check of a required flag is a plain error: it is a wrong command line, exit 3.
	if strings.HasPrefix(err.Error(), "required flag(s)") {
		err = &api.UsageError{Message: err.Error(), Hint: "run `strait commands --json` for the flags of every command"}
	}
	code := api.ExitCode(err)
	shaped := api.As(err)
	if exit, ok := errors.AsType[*api.ExitError](err); ok {
		switch {
		case exit.Silent():
			// The command's own output already said what went wrong.
			return code
		case exit.Printed:
			// The command already printed its answer on stdout; the reason is one line on stderr.
			body := output.ErrorBody{Code: "run_failed", Message: exit.Error(), Hint: exit.Hint}
			styles.Fprintln(stderr, output.ErrorLine(body))
			return code
		case exit.Err == nil:
			shaped = &api.Error{Code: api.CodeInternal, Message: exit.Message, Hint: exit.Hint}
		}
	}
	format := state.opts.outputFormat
	if format == "" {
		format = formatFromArgs(args, state.env.Getenv("STRAIT_FORMAT"))
	}
	body := output.ErrorBody{
		Code: shaped.Code, Message: shaped.Message, Field: shaped.Field, Hint: shaped.Hint, RequestID: shaped.RequestID,
	}
	if state.opts.noColor {
		styles.ForceNoColor()
	}
	if werr := output.WriteError(stdout, stderr, body, output.ErrorsAsJSON(format, state.stdoutIsTTY()), state.secrets()...); werr != nil {
		fmt.Fprintln(stderr, shaped.Message)
	}
	return code
}

// formatFromArgs finds the output format when cobra failed before the flags
// were resolved: --format or -o in args, else the environment value.
func formatFromArgs(args []string, env string) string {
	for i, arg := range args {
		if (arg == "--format" || arg == "-o") && i+1 < len(args) {
			return strings.TrimSpace(args[i+1])
		}
		for _, prefix := range []string{"--format=", "-o="} {
			if f, ok := strings.CutPrefix(arg, prefix); ok {
				return strings.TrimSpace(f)
			}
		}
	}
	return strings.TrimSpace(env)
}
