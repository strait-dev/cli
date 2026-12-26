package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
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
	noApp      bool
	image      string
	apiPort    int
	workerPort int
	appURL     string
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
read, sent to docker or passed to the app. The stack's key and signing secret are kept in the OS keychain
(else a 0600 file), never in dev.json.

Ctrl-C stops the app, then the stack drains the runs in flight and is removed, and the exit code is 0. If
the app exits on its own, the stack is stopped and the exit code is the app's.

Once the app answers, dev registers it with the local server: a sync of its serve URL
(http://localhost:$PORT/api/strait) to the development environment, as CI does in production. The app gets a
free PORT unless PORT is set; a wrangler project answers on 8787 and a Netlify one on 8888. --app-url names
another URL. The foreground dev syncs again every few seconds, so a workflow the app adds while it reloads is
registered too; after --detach, run "strait dev sync" when you add or rename one.

A worker app (it imports @strait/ts/worker and no @strait/ts/serve entry) opens no URL: its worker connects
to the stack itself, so dev syncs nothing. Register its jobs with register(createClient(), app, { worker: true,
signingSecret: process.env.STRAIT_SIGNING_SECRET }) before createWorker(...).run().

--detach is for an agent, which cannot hold a foreground process. It starts the stack AND the app's "dev"
script in the background (the app in its own process group, its output appended to a log file in the state
folder), registers the app, prints the status as JSON, and returns. While the stack is up, a command with no
key and no server set uses it, so the loop needs no key. Then:

  strait trigger <workflow> --wait     run a workflow on the local stack
  strait runs steps <run-id>           read what happened
  strait dev sync                      register the app again after you add or rename a workflow
  strait dev status                    the stack and the app (running, pid, exit code if it ended)
  strait dev logs [--follow] [--app|--server]    the app and the server, redacted
  strait dev stop                      end the app, then the stack

--no-app starts the stack without the app (with or without --detach). Run your own app against it with
` + "`strait dev exec -- <command>`" + `, which adds the stack's environment to one command.

Image: until the server publishes a v2 image, pass --image <ref> or set STRAIT_DEV_IMAGE. The default is
` + localstack.DefaultImage + `.

Needs Docker. Errors have a code: docker_missing, docker_not_running, port_in_use, image_not_found.`,
		Example: "  strait dev\n  strait dev --detach\n  strait dev --detach --no-app\n  strait dev exec -- npm run dev\n" +
			"  strait dev status\n  strait dev logs --app --follow\n  strait dev stop",
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return state.runDev(cmd.Context(), f)
		},
	}
	cmd.Flags().BoolVar(&f.detach, "detach", false, "start the stack and the app in the background, print their status as JSON and return")
	cmd.Flags().BoolVar(&f.noApp, "no-app", false, "start the stack without the app: run your own with `strait dev exec -- <command>`")
	cmd.Flags().StringVar(&f.image, "image", "", "server image (default: $"+envDevImage+", else "+localstack.DefaultImage+")")
	cmd.Flags().IntVar(&f.apiPort, "api-port", 0, "host port of the local API (default: a free port)")
	cmd.Flags().IntVar(&f.workerPort, "worker-port", 0, "host port of the worker gateway (default: a free port)")
	cmd.Flags().StringVar(&f.appURL, "app-url", "", "where the app's serve() answers (default: http://localhost:$PORT"+devServePath+")")

	cmd.AddCommand(newDevStatusCommand(state))
	cmd.AddCommand(newDevLogsCommand(state))
	cmd.AddCommand(newDevStopCommand(state))
	cmd.AddCommand(newDevExecCommand(state))
	cmd.AddCommand(newDevSyncCommand(state))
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
	if o.Getenv == nil {
		o.Getenv = s.env.Getenv
	}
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
	var project app.App
	if !f.noApp {
		// Check the project before docker starts anything.
		if project, err = s.devProject(); err != nil {
			return err
		}
	}
	var plan devAppPlan
	if !f.noApp {
		if plan, err = s.planApp(project.Dir, f.appURL); err != nil {
			return err
		}
	}
	if f.detach {
		return s.runDevDetached(ctx, opts, project, f.noApp, plan)
	}

	return s.runDevForeground(ctx, opts, project, f.noApp, plan)
}

// runDevForeground starts the stack and, unless noApp, runs the dev script of the project until it
// ends or Ctrl-C, then stops the stack.
func (s *appState) runDevForeground(ctx context.Context, opts localstack.Options, project app.App, noApp bool, plan devAppPlan) error {
	stack, err := localstack.Start(ctx, opts)
	if err != nil {
		return devError(err)
	}
	out := s.errOut()
	styles.Fprintln(out, styles.Success("local stack is ready"))
	styles.Fprintln(out, styles.KeyValue("API", stack.APIURL))
	styles.Fprintln(out, styles.KeyValue("worker", stack.WorkerAddr))
	styles.Fprintln(out, styles.KeyValue(fieldProject, stack.ProjectID))

	if noApp {
		styles.Fprintln(out, styles.Muted("no app: run yours with `strait dev exec -- <command>` from another terminal; Ctrl-C stops the stack"))
		<-ctx.Done()
		return s.drainStack(ctx, stack)
	}
	styles.Fprintln(out, styles.Muted("running `"+string(project.PackageManager)+" run "+devScript+"`; Ctrl-C stops the app and the stack"))

	project.DropEnv = connectionEnv
	shared := &sharedWriter{w: out}
	appOut := newRedactWriter(shared, stack.Key.Reveal(), stack.SigningSecret.Reveal())
	syncCtx, stopSync := context.WithCancel(ctx)
	synced := make(chan struct{})
	go func() {
		defer close(synced)
		if plan.worker {
			styles.Fprintln(shared, styles.Muted(devWorkerNoSync))
			s.announceWorker(syncCtx, stack, shared)
			return
		}
		s.keepAppRegistered(syncCtx, stack, plan.url, shared)
	}()
	runErr := s.dev.run(ctx, project, devScript, append(stack.AppEnv(), plan.env...), appOut, appOut)
	stopSync()
	<-synced
	appOut.Flush()
	interrupted := ctx.Err() != nil

	return endDev(out, s.drainStack(ctx, stack), runErr, interrupted)
}

// endDev is the result of `strait dev` once the app ended and the stack was stopped (stopErr is why it
// could not be). A stack that cannot be removed is the error unless the app failed too: then the exit
// code is the app's and a warning on stderr names the next command.
func endDev(out io.Writer, stopErr, runErr error, interrupted bool) error {
	code, appErr := appResult(runErr, interrupted)
	if appErr != nil && code != 0 {
		if stopErr != nil {
			styles.Fprintln(out, styles.Warn("the stack could not be removed: run `strait dev stop`"))
		}
		return &api.ExitError{Code: code, Err: appErr}
	}
	if stopErr != nil {
		return stopErr
	}
	if appErr != nil {
		return &api.ExitError{Code: code, Err: appErr}
	}
	if !interrupted {
		styles.Fprintln(out, styles.Muted("the app exited; the stack is stopped"))
	}
	return nil
}

// devProject reads the project in the current folder and checks it can run its dev script.
func (s *appState) devProject() (app.App, error) {
	dir, err := s.dev.projectDir()
	if err != nil {
		return app.App{}, err
	}
	project, err := app.Detect(dir)
	switch {
	case errors.Is(err, app.ErrNoPackageJSON):
		return app.App{}, api.Usagef("run `strait init` here, or start the stack alone with `strait dev --detach --no-app` and run your app with `strait dev exec -- <command>`",
			"no package.json in %s", dir)
	case err != nil:
		return app.App{}, api.Usagef("fix package.json", "%v", err)
	case !project.HasScript(devScript):
		return app.App{}, api.Usagef("add a \"dev\" script to package.json, or start the stack alone with `strait dev --detach --no-app` and run your app with `strait dev exec -- <command>`",
			"package.json has no %q script (it has: %v)", devScript, project.ScriptNames())
	}
	return project, nil
}

// drainStack stops the stack with a context that outlives Ctrl-C: the one of the command is already done.
func (s *appState) drainStack(ctx context.Context, stack *localstack.Stack) error {
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), devStopTimeout)
	defer cancel()
	if err := stack.Stop(stopCtx); err != nil {
		return devError(err)
	}
	return nil
}

// appResult is the exit code and the error to print for the end of the app. Ctrl-C is a
// clean end whatever the app answered to the signal.
func appResult(runErr error, interrupted bool) (int, error) {
	if runErr == nil || interrupted {
		return 0, nil
	}
	if ee, ok := errors.AsType[*app.ExitError](runErr); ok {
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

// runDevDetached starts the stack and, unless noApp, the app's dev script in the background.
func (s *appState) runDevDetached(ctx context.Context, opts localstack.Options, project app.App, noApp bool, plan devAppPlan) error {
	stack, err := localstack.Start(ctx, opts)
	if err != nil {
		return devError(err)
	}
	st, err := stack.Status(ctx)
	if err != nil {
		return errors.Join(devError(err), s.abandon(ctx, stack))
	}
	data, err := asMap(st)
	if err != nil {
		return errors.Join(err, s.abandon(ctx, stack))
	}
	if noApp {
		data["next"] = "run your app against it with `strait dev exec -- <command>` (for example `strait dev exec -- npm run dev`), " +
			"register it with `strait dev sync --app-url <its serve URL>`, then `strait trigger <name> --wait`; remove the stack with `strait dev stop`"
		return printData(s, data)
	}

	project.DropEnv = connectionEnv
	files := devAppFiles{dir: stack.StateDir()}
	rec, err := files.start(ctx, project, devScript, append(stack.AppEnv(), plan.env...), cmp.Or(s.dev.AppSettle, defaultAppSettle))
	if err != nil {
		appErr := &api.Error{
			Code:    "dev_app_failed",
			Message: "the app could not be started: " + err.Error(),
			Hint:    "check that the package manager is installed, then run `strait dev --detach` again, or use `strait dev --detach --no-app`",
		}
		return errors.Join(appErr, s.abandon(ctx, stack))
	}
	rec.Worker = plan.worker
	if !plan.worker {
		rec.AppURL = &plan.url
	}
	if err := files.write(rec); err != nil {
		return errors.Join(err, s.abandon(ctx, stack))
	}
	return s.printDetachedApp(ctx, data, stack, files.status(ctx, rec), plan)
}

// printDetachedApp prints the status of `dev --detach` once the app started: an app that ended at once
// says so, a worker app is not synced, and any other app is registered with the local server.
func (s *appState) printDetachedApp(ctx context.Context, data map[string]any, stack *localstack.Stack, status devAppStatus, plan devAppPlan) error {
	var err error
	if data["app"], err = asMap(status); err != nil {
		return err
	}
	switch {
	case !status.Running:
		data["next"] = "the app ended at once: read why with `strait dev logs --app`, fix it, then `strait dev stop` and `strait dev --detach` again"
		return printData(s, data)
	case plan.worker:
		id, err := s.waitWorker(ctx, stack, devAppReadyWait)
		data["sync"] = map[string]any{"skipped": true, fieldMessage: devWorkerNoSync}
		data["worker"] = devWorkerReport(id, err)
		data["next"] = devWorkerNext
		if err != nil {
			data["next"] = devWorkerMissing
		}
		return printData(s, data)
	}
	return s.printRegisteredApp(ctx, data, stack, plan.url)
}

// abandon removes a stack whose start was not finished, so a failed `dev --detach` leaves nothing behind.
func (s *appState) abandon(ctx context.Context, stack *localstack.Stack) error {
	if err := s.drainStack(ctx, stack); err != nil {
		return fmt.Errorf("remove the stack: %w", err)
	}
	return nil
}

// loadStack reads the stack a `strait dev --detach` left.
func (s *appState) loadStack(ctx context.Context) (*localstack.Stack, error) {
	opts := []localstack.LoadOption{localstack.WithGetenv(s.env.Getenv)}
	if r := s.dev.Stack.Runner; r != nil {
		opts = append(opts, localstack.WithRunner(r))
	}
	if c := s.dev.Stack.HTTPClient; c != nil {
		opts = append(opts, localstack.WithHTTPClient(c))
	}
	if st := s.dev.Stack.Secrets; st != nil {
		opts = append(opts, localstack.WithSecretStore(st))
	}
	stack, err := localstack.Load(ctx, s.dev.Stack.StateDir, opts...)
	if err != nil {
		return nil, devError(err)
	}
	return stack, nil
}

func newDevStatusCommand(state *appState) *cobra.Command {
	return &cobra.Command{
		Use:   fieldStatus,
		Short: "Show the local stack and the app: URLs, project, containers, the app's pid and exit code",
		Long: `Shows the stack that "strait dev --detach" started: the API URL, the worker address, the project, the image,
each container's state, and whether the server answers /health/ready. When the command also started the app, the
"app" object says whether it is running, its pid, its exit code once it ended, and where its log is (read it
with "strait dev logs --app"). Exits 5 with the code dev_not_running when there is no stack.`,
		Example: "  strait dev status",
		Args:    usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			stack, err := state.loadStack(cmd.Context())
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
			files := devAppFiles{dir: stack.StateDir()}
			rec, err := files.read()
			if err != nil {
				return err
			}
			if rec != nil {
				if data["app"], err = asMap(files.status(cmd.Context(), *rec)); err != nil {
					return err
				}
			}
			return printData(state, data)
		},
	}
}

func newDevLogsCommand(state *appState) *cobra.Command {
	var follow, appOnly, serverOnly bool
	cmd := &cobra.Command{
		Use:   "logs",
		Short: "Print the log of the app and of the local server",
		Long: `Prints the log of the app that "strait dev --detach" started and the log of the local Strait server
container to stdout, with keys and secrets removed. Both are shown by default, each line prefixed with [app]
or [server]; with only one of them the lines are plain. --app and --server pick one. With --follow it keeps
streaming until Ctrl-C; with --app alone it also ends when the app has ended and its log is drained.

Without an app (a stack started with --no-app) only the server log is shown, and --app alone is an error
with the code dev_no_app.`,
		Example: "  strait dev logs\n  strait dev logs --app\n  strait dev logs --server --follow",
		Args:    usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return state.devLogs(cmd.Context(), follow, appOnly, serverOnly)
		},
	}
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "keep streaming new lines until Ctrl-C")
	cmd.Flags().BoolVar(&appOnly, "app", false, "show the log of the app")
	cmd.Flags().BoolVar(&serverOnly, "server", false, "show the log of the server")
	return cmd
}

func (s *appState) devLogs(ctx context.Context, follow, appFlag, serverFlag bool) error {
	stack, err := s.loadStack(ctx)
	if err != nil {
		return err
	}
	files := devAppFiles{dir: stack.StateDir()}
	rec, err := files.read()
	if err != nil {
		return err
	}
	plan, err := planLogs(rec != nil, appFlag, serverFlag)
	if err != nil {
		return err
	}

	redacted := newRedactWriter(s.out(), stack.Key.Reveal(), stack.SigningSecret.Reveal())
	defer redacted.Flush()
	appW, serverW, flush := plan.writers(redacted)
	defer flush()
	readApp := func() error {
		return copyLog(ctx, files.log(), appW, follow, func() bool { return app.GroupAlive(ctx, rec.PID) })
	}
	readServer := func() error { return stack.Logs(ctx, serverW, follow) }

	switch {
	case plan.app && plan.server && follow:
		return followBoth(readApp, readServer)
	case plan.app && plan.server:
		return errors.Join(devError(readServer()), readApp())
	case plan.app:
		return readApp()
	default:
		return devError(readServer())
	}
}

// logPlan says which logs `strait dev logs` shows.
type logPlan struct {
	app    bool
	server bool
}

// planLogs picks the logs to show. Both by default; --app or --server pick one. A stack with no app
// shows the server log, and --app alone is the error dev_no_app.
func planLogs(hasApp, appFlag, serverFlag bool) (logPlan, error) {
	plan := logPlan{app: appFlag || !serverFlag, server: serverFlag || !appFlag}
	if hasApp {
		return plan, nil
	}
	if appFlag && !serverFlag {
		return logPlan{}, &api.ExitError{Code: ExitNotFound, Err: &api.Error{
			Code:    codeDevNoApp,
			Message: "no app was started with this stack",
			Hint:    "start one with `strait dev stop` and `strait dev --detach`, or run your own with `strait dev exec -- <command>`",
		}}
	}
	plan.app = false
	return plan, nil
}

// writers returns where the app log and the server log go: both to out, or, when both are shown,
// each behind its own prefix. flush writes what the prefixes still hold.
func (p logPlan) writers(out io.Writer) (appW, serverW io.Writer, flush func()) {
	if !p.app || !p.server {
		return out, out, func() {}
	}
	a, sv := newPrefixWriter(out, "[app] "), newPrefixWriter(out, "[server] ")
	return a, sv, func() {
		a.Flush()
		sv.Flush()
	}
}

// followBoth reads both logs at once. The server log ends only with Ctrl-C.
func followBoth(readApp, readServer func() error) error {
	var wg sync.WaitGroup
	var appErr error
	wg.Go(func() { appErr = readApp() })
	serverErr := readServer()
	wg.Wait()
	return errors.Join(appErr, devError(serverErr))
}

func newDevStopCommand(state *appState) *cobra.Command {
	return &cobra.Command{
		Use:   "stop",
		Short: "Stop the app, then stop and remove the local stack",
		Long: `Stops the app that "strait dev --detach" started (SIGTERM to its process group, then a kill after a few
seconds), then the local server (it drains the runs in flight first), then removes the containers, the network,
the volume, the stored key and the state files. Exits 5 with the code dev_not_running when there is no stack.`,
		Example: "  strait dev stop",
		Args:    usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			dir, err := localstack.ResolveStateDir(state.dev.Stack.StateDir, state.env.Getenv)
			if err != nil {
				return err
			}
			// The app first: it talks to the server, which must outlive it.
			appStopped, err := devAppFiles{dir: dir}.stop(cmd.Context(), cmp.Or(state.dev.AppGrace, app.DefaultStopGrace))
			if err != nil {
				return err
			}
			stack, err := state.loadStack(cmd.Context())
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(context.WithoutCancel(cmd.Context()), devStopTimeout)
			defer cancel()
			if err := stack.Stop(ctx); err != nil {
				return devError(err)
			}
			return printData(state, map[string]any{"stopped": true, fieldName: stack.Name, "app_stopped": appStopped})
		},
	}
}

func newDevExecCommand(state *appState) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "exec -- <command> [args...]",
		Short: "Run a command with the local stack's environment",
		Long: `Runs any command, in the current folder, with the settings of the stack that "strait dev --detach" started
added to its environment: STRAIT_API_URL, STRAIT_API_KEY, STRAIT_WORKER_ADDR and STRAIT_SIGNING_SECRET. Use it
for one-off scripts, and to run your own app against a stack started with --no-app. The key you signed in with is
never passed on: any STRAIT_* connection variable of your shell is replaced by the stack's.

The secrets reach only the command's environment. Its output is passed through with keys and secrets removed,
so a command cannot print them through this one. The exit code is the command's. Ctrl-C is forwarded to it.
Exits 5 with the code dev_not_running when there is no stack.`,
		Example: "  strait dev --detach --no-app\n  strait dev exec -- npm run dev\n  strait dev exec -- node scripts/seed.js",
		Args:    usageArgs(cobra.MinimumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return state.devExec(cmd.Context(), args)
		},
	}
	// Everything after the command name belongs to the command, so `exec npm run dev -p 1` needs no `--`.
	cmd.Flags().SetInterspersed(false)
	return cmd
}

func (s *appState) devExec(ctx context.Context, argv []string) error {
	stack, err := s.loadStack(ctx)
	if err != nil {
		return err
	}
	dir, err := s.dev.projectDir()
	if err != nil {
		return err
	}
	secrets := []string{stack.Key.Reveal(), stack.SigningSecret.Reveal()}
	out, errw := newRedactWriter(s.out(), secrets...), newRedactWriter(s.errOut(), secrets...)
	project := app.App{Dir: dir, DropEnv: connectionEnv}
	runErr := project.Exec(ctx, argv, stack.AppEnv(), out, errw)
	out.Flush()
	errw.Flush()
	if runErr == nil {
		return nil
	}
	if ee, ok := errors.AsType[*app.ExitError](runErr); ok {
		code := ee.Code
		if ctx.Err() != nil && code == 0 {
			code = exitInterrupted
		}
		// The command's own output said what failed: print no error of ours.
		return &api.ExitError{Code: code}
	}
	return &api.Error{
		Code:    "dev_exec_not_run",
		Message: "the command could not run: " + runErr.Error(),
		Hint:    "check that " + argv[0] + " is installed and on PATH, then run `strait dev exec` again",
	}
}
