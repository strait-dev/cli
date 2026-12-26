package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	gosync "sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/strait-dev/cli/internal/api"
	"github.com/strait-dev/cli/internal/app"
	"github.com/strait-dev/cli/internal/localstack"
	"github.com/strait-dev/cli/internal/styles"
	"github.com/strait-dev/cli/internal/sync"
)

// The local loop registers the app with the local server the way CI does in production: a sync of the app's
// serve URL. `strait dev` does it once the app answers, the foreground `strait dev` again whenever what the
// app serves changes, and `strait dev sync` by hand.

const (
	// devServePath is where every `strait init` template mounts serve().
	devServePath = "/api/strait"
	// devSyncEnvironment is the environment of the local project the app is registered in.
	devSyncEnvironment = "development"
	// dockerHostAlias is the name the server container reaches this machine by.
	dockerHostAlias = "host.docker.internal"
	// devAppReadyWait bounds the wait for the app to answer before its first sync.
	devAppReadyWait = 2 * time.Minute
	// devSyncAgainWait bounds the wait of `strait dev sync`, for an app that is restarting.
	devSyncAgainWait = 30 * time.Second
	// devResyncEvery is how often the foreground `strait dev` syncs the app again.
	devResyncEvery = 3 * time.Second
	envPort        = "PORT"
	// Ports of the dev servers that do not read PORT.
	wranglerDevPort = 8787
	netlifyDevPort  = 8888
)

// devAppURL is where the app's serve() answers.
type devAppURL struct {
	// Local is the URL from this machine: the CLI waits on it.
	Local string `json:"local_url"`
	// Server is the URL from the server container: the sync sends it.
	Server string `json:"server_url"`
}

// localHosts are the host names that mean this machine.
var localHosts = map[string]bool{"localhost": true, "127.0.0.1": true, "::1": true, "0.0.0.0": true}

// appURLFrom builds a devAppURL from a URL on this machine.
func appURLFrom(raw string) (devAppURL, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return devAppURL{}, api.Usagef("pass the URL where the app's serve() answers, such as http://localhost:3000/api/strait",
			"--app-url %q is not an http(s) URL", raw)
	}
	server := *u
	if localHosts[u.Hostname()] {
		server.Host = dockerHostAlias
		if port := u.Port(); port != "" {
			server.Host = net.JoinHostPort(dockerHostAlias, port)
		}
	}
	return devAppURL{Local: u.String(), Server: server.String()}, nil
}

// resolveAppURL is where the app in dir will answer, and the environment the app needs for it. --app-url
// wins. A Cloudflare (wrangler) or Netlify project answers on its dev server's own port. Any other reads
// PORT: the one already set, else a free port the app is given.
func resolveAppURL(dir, flag string, getenv func(string) string, freePort func() (int, error)) (devAppURL, []string, error) {
	if flag != "" {
		u, err := appURLFrom(flag)
		return u, nil, err
	}
	var (
		port int
		env  []string
	)
	switch {
	case anyFile(dir, "wrangler.jsonc", "wrangler.json", "wrangler.toml"):
		port = wranglerDevPort
	case anyFile(dir, "netlify.toml"):
		port = netlifyDevPort
	default:
		if p, err := strconv.Atoi(getenv(envPort)); err == nil && p > 0 {
			port = p
			break
		}
		p, err := freePort()
		if err != nil {
			return devAppURL{}, nil, fmt.Errorf("find a free port for the app: %w", err)
		}
		port, env = p, []string{envPort + "=" + strconv.Itoa(p)}
	}
	u, err := appURLFrom("http://localhost:" + strconv.Itoa(port) + devServePath)
	return u, env, err
}

func anyFile(dir string, names ...string) bool {
	for _, name := range names {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			return true
		}
	}
	return false
}

// pickFreePort is a TCP port free on this machine now.
func pickFreePort() (int, error) {
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		return 0, fmt.Errorf("listen: %w", err)
	}
	defer func() { _ = ln.Close() }()
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		return 0, errors.New("listen gave no TCP address")
	}
	return addr.Port, nil
}

// registerApp waits up to wait for the app to answer, then syncs its serve URL to the local server with the
// stack's key and signing secret.
func (s *appState) registerApp(ctx context.Context, stack *localstack.Stack, u devAppURL, wait time.Duration) (sync.Report, error) {
	if s.dev.RegisterApp != nil {
		return s.dev.RegisterApp(ctx, stack, u, wait)
	}
	if wait > 0 {
		if err := sync.WaitReady(ctx, u.Local, wait, sync.WaitOptions{}); err != nil {
			return sync.Report{}, fmt.Errorf("wait for the app: %w", err)
		}
	}
	client, err := s.stackClient(stack)
	if err != nil {
		return sync.Report{}, err
	}
	rep, err := sync.Sync(ctx, sync.HTTPServer{Client: client}, sync.Target{
		URL: u.Server, Environment: devSyncEnvironment, SigningSecret: stack.SigningSecret.Reveal(),
	})
	if err != nil {
		return sync.Report{}, fmt.Errorf("register the app with the local server: %w", err)
	}
	return rep, nil
}

// keepAppRegistered registers the app once it answers, then syncs again every devResyncEvery until ctx
// ends, so a workflow the app adds or renames while it reloads is registered too. It prints a line when
// the registration changes or starts or stops failing.
func (s *appState) keepAppRegistered(ctx context.Context, stack *localstack.Stack, u devAppURL, out io.Writer) {
	rep, err := s.registerApp(ctx, stack, u, devAppReadyWait)
	failing := reportRegistration(ctx, out, rep, err, false)
	ticker := time.NewTicker(cmpDuration(s.dev.ResyncEvery, devResyncEvery))
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			rep, err := s.registerApp(ctx, stack, u, 0)
			failing = reportRegistration(ctx, out, rep, err, failing)
		}
	}
}

// reportRegistration prints the outcome of one sync of the app and returns whether it failed. A sync that
// changed nothing, or a failure that was already reported, prints nothing.
func reportRegistration(ctx context.Context, out io.Writer, rep sync.Report, err error, wasFailing bool) bool {
	switch {
	case ctx.Err() != nil:
		return wasFailing
	case err != nil:
		if !wasFailing {
			styles.Fprintln(out, styles.Warn("the app is not registered with the local server: "+err.Error()+
				"; `strait dev` tries again every few seconds"))
		}
		return true
	case rep.Changed() || wasFailing:
		styles.Fprintln(out, styles.Success(fmt.Sprintf("registered code version %s of the app (%d workflow(s), %d job(s))",
			rep.CodeVersion, len(rep.Workflows), len(rep.Jobs))))
	}
	return false
}

func cmpDuration(d, fallback time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return fallback
}

// sharedWriter lets the app's output and the registration lines share one writer.
type sharedWriter struct {
	mu gosync.Mutex
	w  io.Writer
}

func (l *sharedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n, err := l.w.Write(p)
	if err != nil {
		return n, fmt.Errorf("write: %w", err)
	}
	return n, nil
}

// devAppPlan is where the app will answer and the environment it needs for that. A worker app answers
// nowhere: its worker connects to the stack, so nothing is synced.
type devAppPlan struct {
	url    devAppURL
	env    []string
	worker bool
}

// What `strait dev` says of an app that runs on a worker.
const (
	devWorkerNoSync = "the app runs on a worker (it imports @strait/ts/worker and no serve entry), " +
		"which connects to the stack itself: there is no URL to sync"
	devWorkerNext = "trigger a job with `strait trigger <slug> --wait`, read the worker with `strait dev logs --app`, " +
		"and stop the app and the stack with `strait dev stop`. The worker registers its workflows when it connects; " +
		"the app registers its jobs with `register(createClient(), app, { worker: true, signingSecret: " +
		"process.env.STRAIT_SIGNING_SECRET })` before `createWorker(...).run()`"
	devWorkerMissing = "no worker connected: read why with `strait dev logs --app`, fix the app, then `strait dev stop` " +
		"and `strait dev --detach` again. A worker app registers its jobs with `register(createClient(), app, { worker: " +
		"true, signingSecret: process.env.STRAIT_SIGNING_SECRET })`, then runs `createWorker(...).run()`"
)

// planApp is how `strait dev` reaches the app in dir: a worker app needs no URL, unless --app-url names one.
func (s *appState) planApp(dir, flag string) (devAppPlan, error) {
	if flag == "" {
		worker, err := app.RunsOnWorker(dir)
		if err != nil {
			return devAppPlan{}, fmt.Errorf("read the project: %w", err)
		}
		if worker {
			return devAppPlan{worker: true}, nil
		}
	}
	u, env, err := s.resolveAppURL(dir, flag)
	if err != nil {
		return devAppPlan{}, err
	}
	return devAppPlan{url: u, env: env}, nil
}

// resolveAppURL is resolveAppURL with the environment and the free-port finder of the command.
func (s *appState) resolveAppURL(dir, flag string) (devAppURL, []string, error) {
	return resolveAppURL(dir, flag, s.env.Getenv, cmpFreePort(s.dev.FreePort))
}

func cmpFreePort(f func() (int, error)) func() (int, error) {
	if f != nil {
		return f
	}
	return pickFreePort
}

// printRegisteredApp registers the app started by `dev --detach` and prints the status with the outcome.
// A failed registration leaves the stack and the app running, and says how to try again.
func (s *appState) printRegisteredApp(ctx context.Context, data map[string]any, stack *localstack.Stack, u devAppURL) error {
	data["app_url"] = u
	rep, err := s.registerApp(ctx, stack, u, devAppReadyWait)
	if err != nil {
		data["sync"] = map[string]any{"failed": true, fieldMessage: err.Error()}
		data["next"] = "the app is running but not registered with the local server: read why with `strait dev logs --app`, " +
			"fix it, then run `strait dev sync`"
		return printData(s, data)
	}
	data["sync"] = syncOutput{Report: rep, Changed: rep.Changed()}
	data["next"] = "trigger a workflow with `strait trigger <name> --wait`, read its steps with `strait runs steps <run-id>`, " +
		"read the app with `strait dev logs --app`, run `strait dev sync` after you add or rename a workflow, " +
		"and stop the app and the stack with `strait dev stop`"
	return printData(s, data)
}

func newDevSyncCommand(state *appState) *cobra.Command {
	var appURL string
	return withAppURLFlag(&cobra.Command{
		Use:   "sync",
		Short: "Register the app with the local server again, after you add or rename a workflow",
		Long: `Syncs the app's serve URL to the development environment of the local stack, as "strait dev" does once
the app answers: the server calls the app, and registers its code version, workflows and jobs. The URL is the
one "strait dev --detach" used; --app-url names another, such as the URL of an app run with
"strait dev exec". The foreground "strait dev" already syncs every few seconds. Exits 5 with the code
dev_not_running when there is no stack.`,
		Example: "  strait dev sync\n  strait dev sync --app-url http://localhost:4000/api/strait",
		Args:    usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return state.devSyncAgain(cmd.Context(), appURL)
		},
	}, &appURL)
}

func withAppURLFlag(cmd *cobra.Command, appURL *string) *cobra.Command {
	cmd.Flags().StringVar(appURL, "app-url", "", "where the app's serve() answers (default: the URL `strait dev --detach` used)")
	return cmd
}

func (s *appState) devSyncAgain(ctx context.Context, flag string) error {
	stack, err := s.loadStack(ctx)
	if err != nil {
		return err
	}
	var u devAppURL
	switch {
	case flag != "":
		if u, err = appURLFrom(flag); err != nil {
			return err
		}
	default:
		rec, err := devAppFiles{dir: stack.StateDir()}.read()
		if err == nil && rec != nil && rec.Worker {
			return api.Usagef("a worker registers its workflows when it connects; register its jobs with "+
				"`register(createClient(), app, { worker: true, signingSecret: process.env.STRAIT_SIGNING_SECRET })`",
				"the app runs on a worker, which has no URL to sync")
		}
		if err != nil || rec == nil || rec.AppURL == nil {
			return api.Usagef("pass the URL where the app's serve() answers, such as --app-url http://localhost:3000/api/strait",
				"no app URL is known: the stack was started without the app")
		}
		u = *rec.AppURL
	}
	rep, err := s.registerApp(ctx, stack, u, devSyncAgainWait)
	if err != nil {
		return err
	}
	return printSync(s, rep)
}
