package main

import (
	"context"
	"errors"
	"strings"

	"github.com/spf13/cobra"

	"github.com/strait-dev/cli/internal/api"
	"github.com/strait-dev/cli/internal/app"
)

const (
	testScript = "test"
	// exitInterrupted is the code of a script stopped by Ctrl-C.
	exitInterrupted = 130
)

func newTestCommand(state *appState) *cobra.Command {
	return &cobra.Command{
		Use:   "test [-- args...]",
		Short: "Run the project's tests offline, with no key and no server",
		Long: `Runs the "test" script of the package.json in the current folder with STRAIT_TEST=1. The script's environment
has no STRAIT_API_KEY, STRAIT_API_URL, STRAIT_WORKER_ADDR or STRAIT_SIGNING_SECRET, so the tests run against
the SDK's in-memory engine: no key, no network, no Docker. The script's stdout and stderr are passed through,
and the exit code is the script's.

Arguments after -- go to the script: ` + "`strait test -- -t \"my workflow\"`" + `.
Without a test script the command exits 3: ` + "`strait init`" + ` writes one.`,
		Example: "  strait test\n  strait test -- --reporter=verbose",
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 && cmd.ArgsLenAtDash() != 0 {
				return &api.UsageError{
					Message: "unexpected argument " + args[0],
					Hint:    "put the arguments of the test runner after --, as in `strait test -- -t name`",
				}
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			return state.runTest(cmd.Context(), args)
		},
	}
}

func (s *appState) runTest(ctx context.Context, extra []string) error {
	dir, err := s.dev.projectDir()
	if err != nil {
		return err
	}
	project, err := app.Detect(dir)
	switch {
	case errors.Is(err, app.ErrNoPackageJSON):
		return api.Usagef("run `strait init` here, or cd into the project", "no package.json in %s", dir)
	case err != nil:
		return api.Usagef("fix package.json", "%v", err)
	case !project.HasScript(testScript):
		return api.Usagef("add a \"test\" script to package.json (`strait init` writes one)",
			"package.json has no %q script (it has: %s)", testScript, strings.Join(project.ScriptNames(), ", "))
	}
	project.DropEnv = connectionEnv
	project.Args = extra

	runErr := s.dev.run(ctx, project, testScript, []string{envTest + "=1"}, s.out(), s.errOut())
	if runErr == nil {
		return nil
	}
	if ee, ok := errors.AsType[*app.ExitError](runErr); ok {
		code := ee.Code
		if ctx.Err() != nil && code == 0 {
			code = exitInterrupted
		}
		// The script's own output said what failed: print no error of ours.
		return &api.ExitError{Code: code}
	}
	return &api.Error{
		Code:    "test_not_run",
		Message: "the test script could not run: " + runErr.Error(),
		Hint:    "install the dependencies and the package manager, then run `strait test` again",
	}
}
