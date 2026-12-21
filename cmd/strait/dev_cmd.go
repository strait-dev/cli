package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/strait-dev/cli/internal/api"
	"github.com/strait-dev/cli/internal/app"
	"github.com/strait-dev/cli/internal/localstack"
	"github.com/strait-dev/cli/internal/styles"
)

const (
	maxPort = 65535
	// devStopTimeout bounds the stop of the stack after Ctrl-C: the server drains for up
	// to its drain timeout and a margin, then the data containers stop.
	devStopTimeout = 5 * time.Minute
	devScript      = "dev"
)

type devFlags struct {
	detach     bool
	image      string
	apiPort    int
	workerPort int
}

func newDevCommand(state *appState) *cobra.Command {
	var f devFlags
	cmd := &cobra.Command{
		Use:   "dev",
		Short: "Run the local stack (server, Postgres, Redis in Docker) and your app",
		Long: `Starts a local Strait stack in Docker (the v2 server in all mode, Postgres and Redis), then runs the
"dev" script of the package.json in the current folder with the stack's settings in its environment
(STRAIT_API_URL, STRAIT_API_KEY, STRAIT_WORKER_ADDR, STRAIT_SIGNING_SECRET). The app's output is streamed
to stderr with keys and secrets removed. The key is the stack's own: the key you signed in with is never
read, sent to docker or passed to the app.

Ctrl-C stops the app, then the stack drains the runs in flight and is removed, and the exit code is 0. If
the app exits on its own, the stack is stopped and the exit code is the app's.

--detach starts the stack only and prints its status as JSON, so an agent can run its own app and then
` + "`strait trigger`" + `. Manage it with ` + "`strait dev status`, `strait dev logs` and `strait dev stop`" + `.

Image: until the server publishes a v2 image, pass --image <ref> or set STRAIT_DEV_IMAGE. The default is
` + localstack.DefaultImage + `.

Needs Docker. Errors have a code: docker_missing, docker_not_running, port_in_use, image_not_found.`,
		Example: "  strait dev\n  strait dev --detach --image strait-server:local\n  strait dev status\n  strait dev logs --follow\n  strait dev stop",
		Args:    usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return state.runDev(cmd.Context(), f)
		},
	}
	cmd.Flags().BoolVar(&f.detach, "detach", false, "start the stack only, print its status as JSON and return")
	cmd.Flags().StringVar(&f.image, "image", "", "server image (default: $"+envDevImage+", else "+localstack.DefaultImage+")")
	cmd.Flags().IntVar(&f.apiPort, "api-port", 0, "host port of the local API (default: a free port)")
	cmd.Flags().IntVar(&f.workerPort, "worker-port", 0, "host port of the worker gateway (default: a free port)")

	cmd.AddCommand(newDevStatusCommand(state))
	cmd.AddCommand(newDevLogsCommand(state))
	cmd.AddCommand(newDevStopCommand(state))
	return cmd
}

func (s *appState) stackOptions(f devFlags) (localstack.Options, error) {
	for name, port := range map[string]int{"--api-port": f.apiPort, "--worker-port": f.workerPort} {
		if port < 0 || port > maxPort {
			return localstack.Options{}, api.Usagef("pass a port from 1 to 65535, or leave it out for a free one", "%s %d is not a port", name, port)
		}
	}
	if f.apiPort != 0 && f.apiPort == f.workerPort {
		return localstack.Options{}, api.Usagef("pass two different ports", "--api-port and --worker-port are both %d", f.apiPort)
	}
	o := s.dev.Stack
	o.Image = cmp.Or(f.image, s.env.Getenv(envDevImage), o.Image)
	o.APIPort = cmp.Or(f.apiPort, o.APIPort)
	o.WorkerPort = cmp.Or(f.workerPort, o.WorkerPort)
	o.Logs = s.errOut()
	return o, nil
}

func (s *appState) runDev(ctx context.Context, f devFlags) error {
	opts, err := s.stackOptions(f)
	if err != nil {
		return err
	}
	if f.detach {
		return s.runDevDetached(ctx, opts)
	}

	dir, err := s.dev.projectDir()
	if err != nil {
		return err
	}
	project, err := app.Detect(dir)
	switch {
	case errors.Is(err, app.ErrNoPackageJSON):
		return api.Usagef("run `strait init` here, or `strait dev --detach` and start your app yourself", "no package.json in %s", dir)
	case err != nil:
		return api.Usagef("fix package.json", "%v", err)
	case !project.HasScript(devScript):
		return api.Usagef("add a \"dev\" script to package.json, or run `strait dev --detach` and start your app yourself",
			"package.json has no %q script (it has: %v)", devScript, project.ScriptNames())
	}

	stack, err := localstack.Start(ctx, opts)
	if err != nil {
		return devError(err)
	}
	secrets := []string{stack.Key.Reveal(), stack.SigningSecret.Reveal()}
	out := s.errOut()
	styles.Fprintln(out, styles.Success("local stack is ready"))
	styles.Fprintln(out, styles.KeyValue("API", stack.APIURL))
	styles.Fprintln(out, styles.KeyValue("worker", stack.WorkerAddr))
	styles.Fprintln(out, styles.KeyValue("project", stack.ProjectID))
	styles.Fprintln(out, styles.Muted("running `"+string(project.PackageManager)+" run "+devScript+"`; Ctrl-C stops the app and the stack"))

	project.DropEnv = connectionEnv
	appOut := newRedactWriter(out, secrets...)
	runErr := s.dev.run(ctx, project, devScript, stack.AppEnv(), appOut, appOut)
	appOut.Flush()
	interrupted := ctx.Err() != nil

	// Drain with a context that outlives Ctrl-C: the one of the command is already done.
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), devStopTimeout)
	defer cancel()
	stopErr := stack.Stop(stopCtx)

	code, appErr := appResult(runErr, interrupted)
	if stopErr != nil {
		if code == 0 {
			return devError(stopErr)
		}
		styles.Fprintln(out, styles.Warn("the stack could not be removed: run `strait dev stop`"))
	}
	if appErr != nil {
		return &exitError{Code: code, Err: appErr}
	}
	if !interrupted {
		styles.Fprintln(out, styles.Muted("the app exited; the stack is stopped"))
	}
	return nil
}

// appResult is the exit code and the error to print for the end of the app. Ctrl-C is a
// clean end whatever the app answered to the signal.
func appResult(runErr error, interrupted bool) (int, error) {
	if runErr == nil || interrupted {
		return 0, nil
	}
	var ee *app.ExitError
	if errors.As(runErr, &ee) {
		return ee.Code, &api.Error{
			Code:    "dev_app_exited",
			Message: fmt.Sprintf("the app exited with code %d; the stack is stopped", ee.Code),
			Hint:    "read the output above, fix the app, then run `strait dev` again",
		}
	}
	return api.ExitGeneralError, &api.Error{
		Code:    "dev_app_failed",
		Message: "the app could not run: " + runErr.Error(),
		Hint:    "check that the package manager is installed and the dependencies are installed, then run `strait dev` again",
	}
}

func (s *appState) runDevDetached(ctx context.Context, opts localstack.Options) error {
	stack, err := localstack.Start(ctx, opts)
	if err != nil {
		return devError(err)
	}
	st, err := stack.Status(ctx)
	if err != nil {
		return devError(err)
	}
	data, err := asMap(st)
	if err != nil {
		return err
	}
	data["next"] = "run your app against the local stack, then `strait trigger <name> --wait`; remove the stack with `strait dev stop`"
	return printData(s, data)
}

// loadStack reads the stack a `strait dev --detach` left.
func (s *appState) loadStack() (*localstack.Stack, error) {
	var opts []localstack.LoadOption
	if r := s.dev.Stack.Runner; r != nil {
		opts = append(opts, localstack.WithRunner(r))
	}
	if c := s.dev.Stack.HTTPClient; c != nil {
		opts = append(opts, localstack.WithHTTPClient(c))
	}
	if st := s.dev.Stack.Secrets; st != nil {
		opts = append(opts, localstack.WithSecretStore(st))
	}
	stack, err := localstack.Load(s.dev.Stack.StateDir, opts...)
	if err != nil {
		return nil, devError(err)
	}
	return stack, nil
}

func newDevStatusCommand(state *appState) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show the local stack: its URLs, project and containers",
		Long: `Shows the stack that "strait dev --detach" started: the API URL, the worker address, the project, the image,
each container's state, and whether the server answers /health/ready. Exits 5 with the code
dev_not_running when there is no stack.`,
		Example: "  strait dev status",
		Args:    usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			stack, err := state.loadStack()
			if err != nil {
				return err
			}
			st, err := stack.Status(cmd.Context())
			if err != nil {
				return devError(err)
			}
			data, err := asMap(st)
			if err != nil {
				return err
			}
			return printData(state, data)
		},
	}
}

func newDevLogsCommand(state *appState) *cobra.Command {
	var follow bool
	cmd := &cobra.Command{
		Use:   "logs",
		Short: "Print the log of the local server",
		Long: `Prints the log of the local Strait server container to stdout, with keys and secrets removed. With --follow it
keeps streaming until Ctrl-C.`,
		Example: "  strait dev logs\n  strait dev logs --follow",
		Args:    usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			stack, err := state.loadStack()
			if err != nil {
				return err
			}
			w := newRedactWriter(state.out(), stack.Key.Reveal(), stack.SigningSecret.Reveal())
			defer w.Flush()
			if err := stack.Logs(cmd.Context(), w, follow); err != nil {
				return devError(err)
			}
			return nil
		},
	}
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "keep streaming new lines until Ctrl-C")
	return cmd
}

func newDevStopCommand(state *appState) *cobra.Command {
	return &cobra.Command{
		Use:   "stop",
		Short: "Stop and remove the local stack",
		Long: `Stops the local server (it drains the runs in flight first), then removes the containers, the network, the
volume and the state file. Exits 5 with the code dev_not_running when there is no stack.`,
		Example: "  strait dev stop",
		Args:    usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			stack, err := state.loadStack()
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(context.WithoutCancel(cmd.Context()), devStopTimeout)
			defer cancel()
			if err := stack.Stop(ctx); err != nil {
				return devError(err)
			}
			return printData(state, map[string]any{"stopped": true, "name": stack.Name})
		},
	}
}
