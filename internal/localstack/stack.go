// Package localstack runs the Docker stack behind `strait dev`: one network,
// the v2 server in all mode, Postgres and Redis. It drives the docker CLI
// through a Runner, so unit tests use a fake and the binary carries no Docker
// SDK.
package localstack

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Images and defaults.
const (
	// DefaultImage is the v2 server image used when Options.Image is empty. The server
	// session has not published a v2 tag yet (plan question Q6), so this is the expected
	// name; pass --image to use another.
	DefaultImage = "ghcr.io/strait-dev/strait:v2"
	// PostgresImage is the database image. The tag postgres:19 exists on Docker Hub.
	PostgresImage = "postgres:19"
	// RedisImage is the cache image.
	RedisImage = "redis:8"
	// DefaultName names the network and the containers: strait-dev, strait-dev-server, and so on.
	DefaultName = "strait-dev"
	// DefaultDrainTimeout is how long the server may drain runs after SIGTERM.
	DefaultDrainTimeout = 30 * time.Second
	// DefaultReadyTimeout is how long Start waits for /health/ready.
	DefaultReadyTimeout = 120 * time.Second
	// DefaultPollInterval paces every wait.
	DefaultPollInterval = 500 * time.Millisecond

	stackLabel      = "dev.strait.stack"
	serverAPIPort   = 8080
	serverGRPCPort  = 50051
	dbName          = "strait"
	dbUser          = "strait"
	dbPort          = 5432
	redisPort       = 6379
	stopGrace       = 35 * time.Second // above WORKER_DRAIN_TIMEOUT, as the server's compose file sets it
	dataStopTimeout = 30
	cleanupTimeout  = 3 * time.Minute
	readyProbe      = 3 * time.Second
	logTail         = "40"
	secretBytes     = 32
	passwordBytes   = 16
	stateDirName    = "strait"
	portsNeeded     = 2 // one for the API and one for the worker gateway

	flagLabel   = "--label"
	flagName    = "--name"
	flagTime    = "--time"
	flagForce   = "--force"
	flagNetwork = "--network"
	flagVolumes = "--volumes"
	cmdStop     = "stop"
	cmdRun      = "run"
)

// Options configure Start.
type Options struct {
	// Image is the server image. Empty means DefaultImage.
	Image string
	// Name names the network, the containers and the volume. Empty means DefaultName.
	Name string
	// StateDir holds dev.json. Empty means $XDG_STATE_HOME/strait, else ~/.local/state/strait.
	StateDir string
	// Logs receives progress lines. Nil discards them.
	Logs io.Writer
	// Runner runs docker. Nil means ExecRunner{}.
	Runner Runner
	// Seeder makes the first project and key. Nil means DefaultSeeder.
	Seeder Seeder
	// Secrets keeps the local key and signing secret away from dev.json. Nil puts them in
	// dev.json, which is mode 0600 in a folder of mode 0700.
	Secrets SecretStore
	// Getenv reads the environment, for the state folder. Nil means the real environment.
	Getenv func(string) string
	// HTTPClient calls the local server. Nil means a client with timeouts.
	HTTPClient *http.Client
	// APIPort and WorkerPort are the host ports of the API and the gRPC worker gateway.
	// Zero picks a free port. A port in use is a CodePortInUse error.
	APIPort    int
	WorkerPort int
	// DrainTimeout is how long the server drains runs after SIGTERM. Zero means DefaultDrainTimeout.
	DrainTimeout time.Duration
	// ReadyTimeout is how long to wait for /health/ready. Zero means DefaultReadyTimeout.
	ReadyTimeout time.Duration
	// PollInterval paces the waits. Zero means DefaultPollInterval.
	PollInterval time.Duration
}

// Stack is a running local stack.
type Stack struct {
	// Name is the name of the network and the prefix of the containers.
	Name string
	// Image is the server image.
	Image string
	// APIURL is the base URL of the API, such as http://127.0.0.1:41233.
	APIURL string
	// WorkerAddr is the host:port of the gRPC worker gateway.
	WorkerAddr string
	// ProjectID is the local project.
	ProjectID string
	// Key is the local API key. It is never printed.
	Key Secret
	// SigningSecret is the secret the app signs and verifies calls with. It is never printed.
	SigningSecret Secret

	stateDir string
	drain    time.Duration
	poll     time.Duration
	runner   Runner
	store    SecretStore
	getenv   func(string) string
	http     *http.Client
	created  time.Time
	apiPort  int
	wrkPort  int
}

// Start brings the stack up and returns when the server is ready and seeded.
// If anything fails it removes what it made and returns the error.
// The context bounds the start; Stop wants a context of its own.
func Start(ctx context.Context, opts Options) (*Stack, error) {
	s, err := newStack(opts)
	if err != nil {
		return nil, err
	}
	logs := opts.Logs
	if logs == nil {
		logs = io.Discard
	}
	if err := ensureDocker(ctx, s.runner); err != nil {
		return nil, err
	}
	if err := s.refuseExisting(ctx); err != nil {
		return nil, err
	}
	if err := s.assignPorts(ctx, opts.APIPort, opts.WorkerPort); err != nil {
		return nil, err
	}
	sec, err := newSecrets()
	if err != nil {
		return nil, err
	}
	s.SigningSecret = sec.signing
	s.created = time.Now().UTC()
	if err := s.saveState(); err != nil {
		return nil, err
	}
	seeder := opts.Seeder
	if seeder == nil {
		seeder = DefaultSeeder()
	}
	if err := s.bringUp(ctx, logs, sec, seeder, cmp.Or(opts.ReadyTimeout, DefaultReadyTimeout)); err != nil {
		cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		defer cancel()
		if stopErr := s.Stop(cleanCtx); stopErr != nil {
			err = errors.Join(err, fmt.Errorf("remove the partial stack: %w", stopErr))
		}
		return nil, err
	}
	return s, nil
}

func newStack(opts Options) (*Stack, error) {
	dir := opts.StateDir
	if dir == "" {
		var err error
		getenv := opts.Getenv
		if getenv == nil {
			getenv = osGetenv
		}
		if dir, err = defaultStateDir(getenv); err != nil {
			return nil, err
		}
	}
	runner := opts.Runner
	if runner == nil {
		runner = ExecRunner{}
	}
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: seedHTTPTimeout}
	}
	return &Stack{
		Name:     cmp.Or(opts.Name, DefaultName),
		Image:    cmp.Or(opts.Image, DefaultImage),
		stateDir: dir,
		drain:    cmp.Or(opts.DrainTimeout, DefaultDrainTimeout),
		poll:     cmp.Or(opts.PollInterval, DefaultPollInterval),
		runner:   runner,
		store:    opts.Secrets,
		http:     client,
	}, nil
}

// ResolveStateDir returns dir, or the default state folder when dir is empty: the folder of dev.json. getenv reads
// XDG_STATE_HOME; nil means the real environment.
func ResolveStateDir(dir string, getenv func(string) string) (string, error) {
	if dir != "" {
		return dir, nil
	}
	if getenv == nil {
		getenv = osGetenv
	}
	return defaultStateDir(getenv)
}

// osGetenv reads the real environment. It is the one place this package does, so every other read goes
// through an injected function and tests never see the developer's machine.
func osGetenv(name string) string {
	return os.Getenv(name) //nolint:forbidigo // the boundary: callers inject Options.Getenv in tests
}

func defaultStateDir(getenv func(string) string) (string, error) {
	if x := getenv("XDG_STATE_HOME"); x != "" {
		return filepath.Join(x, stateDirName), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("find the state folder: %w", err)
	}
	return filepath.Join(home, ".local", "state", stateDirName), nil
}

// StateDir is the folder of dev.json. The CLI keeps the files of the app it started there too.
func (s *Stack) StateDir() string { return s.stateDir }

// AppEnv is the environment the app of the project needs to reach this stack.
// It holds secrets: pass it to the app and nowhere else.
func (s *Stack) AppEnv() []string {
	return []string{
		"STRAIT_API_URL=" + s.APIURL,
		"STRAIT_API_KEY=" + s.Key.Reveal(),
		"STRAIT_WORKER_ADDR=" + s.WorkerAddr,
		"STRAIT_SIGNING_SECRET=" + s.SigningSecret.Reveal(),
	}
}

// Names of the resources.
func (s *Stack) network() string  { return s.Name }
func (s *Stack) volume() string   { return s.Name + "-pgdata" }
func (s *Stack) postgres() string { return s.Name + "-postgres" }
func (s *Stack) redis() string    { return s.Name + "-redis" }
func (s *Stack) server() string   { return s.Name + "-server" }
func (s *Stack) label() string    { return stackLabel + "=" + s.Name }
func (s *Stack) readyURL() string { return s.APIURL + "/health/ready" }
func (s *Stack) stopSeconds() string {
	return strconv.Itoa(int((s.drain + stopGrace) / time.Second))
}

func (s *Stack) assignPorts(ctx context.Context, api, worker int) error {
	if api != 0 {
		if err := checkPortFree(ctx, api, "API"); err != nil {
			return err
		}
	}
	if worker != 0 {
		if err := checkPortFree(ctx, worker, "worker gateway"); err != nil {
			return err
		}
	}
	if api == 0 || worker == 0 {
		free, err := freePorts(ctx, portsNeeded)
		if err != nil {
			return err
		}
		api = cmp.Or(api, free[0])
		worker = cmp.Or(worker, free[1])
		if api == worker {
			worker = free[1]
		}
	}
	s.apiPort, s.wrkPort = api, worker
	s.APIURL = "http://" + loopback + ":" + strconv.Itoa(api)
	s.WorkerAddr = loopback + ":" + strconv.Itoa(worker)
	return nil
}

func (s *Stack) refuseExisting(ctx context.Context) error {
	old, err := Load(ctx, s.stateDir, WithRunner(s.runner), WithHTTPClient(s.http), WithSecretStore(s.store))
	if err != nil {
		// No file, or a damaged one: either way no stack to protect. The next write replaces it.
		return nil
	}
	status, err := old.Status(ctx)
	if err == nil && status.Running {
		return &Error{
			Code:    CodeAlreadyRunning,
			Message: fmt.Sprintf("a local stack named %s is already running", old.Name),
			Hint:    "run `strait dev status`, or `strait dev stop` to remove it",
		}
	}
	// Left over from a crash: remove what remains, then start fresh.
	cleanCtx, cancel := context.WithTimeout(ctx, cleanupTimeout)
	defer cancel()
	if err := old.Stop(cleanCtx); err != nil {
		return fmt.Errorf("remove the stack left by an earlier run: %w", err)
	}
	return nil
}

func (s *Stack) saveState() error {
	st := state{
		Name: s.Name, Image: s.Image, APIPort: s.apiPort, WorkerPort: s.wrkPort,
		ProjectID: s.ProjectID, DrainSeconds: int(s.drain / time.Second), CreatedAt: s.created,
	}
	if s.store == nil {
		st.Key = s.Key.Reveal()
		st.SigningSecret = s.SigningSecret.Reveal()
	}
	return writeState(s.stateDir, st)
}

func (s *Stack) persistSecrets(ctx context.Context) error {
	if s.store != nil {
		if err := s.store.Save(ctx, s.Name, s.Key, s.SigningSecret); err != nil {
			return fmt.Errorf("store the local key: %w", err)
		}
	}
	return s.saveState()
}

type secrets struct {
	internal   Secret
	jwt        Secret
	encryption Secret
	sealing    Secret
	dbPassword Secret
	signing    Secret
}

func newSecrets() (secrets, error) {
	var out secrets
	hexOf := func(n int) (Secret, error) {
		b := make([]byte, n)
		if _, err := rand.Read(b); err != nil {
			return Secret{}, fmt.Errorf("generate a secret: %w", err)
		}
		return NewSecret(hex.EncodeToString(b)), nil
	}
	b64Of := func(n int) (Secret, error) {
		b := make([]byte, n)
		if _, err := rand.Read(b); err != nil {
			return Secret{}, fmt.Errorf("generate a secret: %w", err)
		}
		return NewSecret(base64.StdEncoding.EncodeToString(b)), nil
	}
	var err error
	if out.internal, err = hexOf(secretBytes); err != nil {
		return out, err
	}
	if out.jwt, err = hexOf(secretBytes); err != nil {
		return out, err
	}
	if out.encryption, err = b64Of(secretBytes); err != nil {
		return out, err
	}
	if out.sealing, err = b64Of(secretBytes); err != nil {
		return out, err
	}
	if out.dbPassword, err = hexOf(passwordBytes); err != nil {
		return out, err
	}
	raw, err := hexOf(secretBytes)
	if err != nil {
		return out, err
	}
	// The shape of an endpoint signing secret of the server: esec_ and 64 hex digits.
	out.signing = NewSecret("esec_" + raw.Reveal())
	return out, nil
}

func (s *Stack) run(ctx context.Context, args ...string) ([]byte, error) {
	return s.runner.Run(ctx, Command{Args: args})
}

func (s *Stack) bringUp(ctx context.Context, logs io.Writer, sec secrets, seeder Seeder, readyTimeout time.Duration) error {
	if err := s.createResources(ctx, logs); err != nil {
		return err
	}
	if err := s.startData(ctx, logs, sec, readyTimeout); err != nil {
		return err
	}
	fmt.Fprintf(logs, "starting the strait server (%s)\n", s.Image)
	if err := s.runContainer(ctx, s.serverCommand(sec)); err != nil {
		return err
	}
	fmt.Fprintf(logs, "waiting for %s\n", s.readyURL())
	if err := s.waitReady(ctx, readyTimeout); err != nil {
		return err
	}
	return s.seedProject(ctx, logs, sec, seeder)
}

// createResources makes the network and the database volume.
func (s *Stack) createResources(ctx context.Context, logs io.Writer) error {
	steps := []struct {
		say  string
		args []string
	}{
		{"creating the network", []string{"network", "create", flagLabel, s.label(), s.network()}},
		{"creating the database volume", []string{"volume", "create", flagLabel, s.label(), s.volume()}},
	}
	for _, st := range steps {
		fmt.Fprintf(logs, "%s\n", st.say)
		if _, err := s.run(ctx, st.args...); err != nil {
			return startFailed(st.say, err)
		}
	}
	return nil
}

// startData starts Postgres and Redis and waits until both answer.
func (s *Stack) startData(ctx context.Context, logs io.Writer, sec secrets, readyTimeout time.Duration) error {
	fmt.Fprintf(logs, "starting postgres\n")
	if err := s.runContainer(ctx, s.postgresCommand(sec)); err != nil {
		return err
	}
	fmt.Fprintf(logs, "starting redis\n")
	if err := s.runContainer(ctx, s.redisCommand()); err != nil {
		return err
	}
	if err := s.waitFor(ctx, "postgres", readyTimeout, func(ctx context.Context) bool {
		_, err := s.run(ctx, "exec", s.postgres(), "pg_isready", "-h", loopback, "-U", dbUser, "-d", dbName)
		return err == nil
	}); err != nil {
		return err
	}
	return s.waitFor(ctx, "redis", readyTimeout, func(ctx context.Context) bool {
		out, err := s.run(ctx, "exec", s.redis(), "redis-cli", "ping")
		return err == nil && strings.TrimSpace(string(out)) == "PONG"
	})
}

// seedProject makes the local project and key and stores them.
func (s *Stack) seedProject(ctx context.Context, logs io.Writer, sec secrets, seeder Seeder) error {
	fmt.Fprintf(logs, "making the local project and key\n")
	seed, err := seeder.Seed(ctx, SeedTarget{
		APIURL: s.APIURL, InternalSecret: sec.internal, Server: s.server(), Runner: s.runner, HTTP: s.http,
	})
	if err != nil {
		if _, ok := errors.AsType[*Error](err); ok {
			return err
		}
		return &Error{Code: CodeSeedFailed, Message: "make the local project and key failed", Hint: hintLogsThenRestart, Err: err}
	}
	s.ProjectID, s.Key = seed.ProjectID, seed.Key
	return s.persistSecrets(ctx)
}

func (s *Stack) runContainer(ctx context.Context, c Command) error {
	if _, err := s.runner.Run(ctx, c); err != nil {
		return classifyRunError(c.Args, err)
	}
	return nil
}

func startFailed(what string, err error) error {
	return &Error{Code: CodeStartFailed, Message: what + " failed", Hint: "run `strait dev stop` to clean up, then try again", Err: err}
}

func (s *Stack) waitFor(ctx context.Context, what string, timeout time.Duration, ok func(context.Context) bool) error {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	tick := time.NewTicker(s.poll)
	defer tick.Stop()
	for {
		if ok(ctx) {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for %s: %w", what, ctx.Err())
		case <-deadline.C:
			return &Error{Code: CodeNotReady, Message: what + " did not become ready in " + timeout.String(), Hint: "run `strait dev logs`, then `strait dev stop` and try again"}
		case <-tick.C:
		}
	}
}

// waitReady polls /health/ready. It gives up early when the server container has stopped.
func (s *Stack) waitReady(ctx context.Context, timeout time.Duration) error {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	tick := time.NewTicker(s.poll)
	defer tick.Stop()
	for {
		if s.probeReady(ctx) {
			return nil
		}
		if state, err := s.containerState(ctx, s.server()); err == nil && (state == "exited" || state == "dead") {
			return &Error{
				Code: CodeNotReady, Message: "the strait server stopped before it was ready",
				Hint: "its last log lines: " + s.logTail(ctx),
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for the server: %w", ctx.Err())
		case <-deadline.C:
			return &Error{Code: CodeNotReady, Message: "the strait server was not ready in " + timeout.String(), Hint: "its last log lines: " + s.logTail(ctx)}
		case <-tick.C:
		}
	}
}

func (s *Stack) probeReady(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, readyProbe)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.readyURL(), http.NoBody)
	if err != nil {
		return false
	}
	resp, err := s.http.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode == http.StatusOK
}

func (s *Stack) containerState(ctx context.Context, name string) (string, error) {
	out, err := s.run(ctx, "inspect", "--format", "{{.State.Status}}", name)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func (s *Stack) logTail(ctx context.Context) string {
	out, err := s.run(ctx, "logs", "--tail", logTail, s.server())
	if err != nil {
		return "(none: " + err.Error() + ")"
	}
	return strings.TrimSpace(string(out))
}

// Container commands. A secret is named with -e NAME and its value goes in the
// environment of the docker process, so it is not in the process list.

func (s *Stack) postgresCommand(sec secrets) Command {
	return Command{
		Args: []string{
			cmdRun, "-d", flagName, s.postgres(), flagNetwork, s.network(), flagLabel, s.label(),
			"-v", s.volume() + ":/var/lib/postgresql",
			"-e", "POSTGRES_USER=" + dbUser, "-e", "POSTGRES_DB=" + dbName, "-e", "POSTGRES_PASSWORD",
			PostgresImage,
		},
		Env: []string{"POSTGRES_PASSWORD=" + sec.dbPassword.Reveal()},
	}
}

func (s *Stack) redisCommand() Command {
	return Command{Args: []string{
		cmdRun, "-d", flagName, s.redis(), flagNetwork, s.network(), flagLabel, s.label(),
		RedisImage, "redis-server", "--save", "", "--appendonly", "no",
	}}
}

func (s *Stack) serverCommand(sec secrets) Command {
	dbURL := "postgres://" + dbUser + ":" + sec.dbPassword.Reveal() + "@" +
		net.JoinHostPort(s.postgres(), strconv.Itoa(dbPort)) + "/" + dbName + "?sslmode=disable"
	base := []string{
		cmdRun, "-d", flagName, s.server(), flagNetwork, s.network(), flagLabel, s.label(),
		"--stop-timeout", s.stopSeconds(),
		"--add-host", "host.docker.internal:host-gateway",
		"-p", fmt.Sprintf("%s:%d:%d", loopback, s.apiPort, serverAPIPort),
		"-p", fmt.Sprintf("%s:%d:%d", loopback, s.wrkPort, serverGRPCPort),
	}
	plain := []string{
		"PORT=" + strconv.Itoa(serverAPIPort),
		"STRAIT_ENV=development",
		"MIGRATION_MODE=auto",
		"LOG_FORMAT=text",
		"REDIS_URL=redis://" + s.redis() + ":" + strconv.Itoa(redisPort),
		"DATABASE_ALLOW_INSECURE_LOCAL=true",
		"ALLOW_PRIVATE_ENDPOINTS=true",
		"GRPC_BIND_ADDR=0.0.0.0",
		"GRPC_PORT=" + strconv.Itoa(serverGRPCPort),
		"GRPC_ALLOW_PLAINTEXT=true",
		"WORKER_DRAIN_TIMEOUT=" + s.drain.String(),
	}
	env := []string{
		"DATABASE_URL=" + dbURL,
		"INTERNAL_SECRET=" + sec.internal.Reveal(),
		"JWT_SIGNING_KEY=" + sec.jwt.Reveal(),
		"ENCRYPTION_KEY=" + sec.encryption.Reveal(),
		"SECRET_ENCRYPTION_KEY=" + sec.sealing.Reveal(),
	}
	// The secrets are named, never valued, on the command line: docker reads each value from its own environment.
	names := make([]string, 0, len(env))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		names = append(names, name)
	}
	args := slices.Concat(base, envFlags(plain), envFlags(names), []string{s.Image, "serve", "--mode", "all"})
	return Command{Args: args, Env: env}
}

// envFlags turns each entry into a "-e entry" pair of arguments.
func envFlags(entries []string) []string {
	out := make([]string, 0, 2*len(entries))
	for _, e := range entries {
		out = append(out, "-e", e)
	}
	return out
}
