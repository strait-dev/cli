package localstack_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/strait-dev/cli/internal/localstack"
)

// fakeRunner records every docker call and answers from a function.
type fakeRunner struct {
	mu     sync.Mutex
	calls  []localstack.Command
	answer func(c localstack.Command) ([]byte, error)
}

func (f *fakeRunner) Run(_ context.Context, c localstack.Command) ([]byte, error) {
	f.mu.Lock()
	f.calls = append(f.calls, c)
	f.mu.Unlock()
	if f.answer != nil {
		return f.answer(c)
	}
	return defaultAnswer(c)
}

func defaultAnswer(c localstack.Command) ([]byte, error) {
	switch c.Args[0] {
	case "version":
		return []byte("29.0.0\n"), nil
	case "exec":
		if len(c.Args) > 3 && c.Args[3] == "ping" {
			return []byte("PONG\n"), nil
		}
	case "inspect":
		return []byte("running\n"), nil
	}
	return nil, nil
}

func (f *fakeRunner) subcommands() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.calls))
	for _, c := range f.calls {
		out = append(out, strings.Join(c.Args[:min(len(c.Args), 3)], " "))
	}
	return out
}

func (f *fakeRunner) find(sub, contains string) (localstack.Command, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c.Args[0] == sub && strings.Contains(strings.Join(c.Args, " "), contains) {
			return c, true
		}
	}
	return localstack.Command{}, false
}

type roundTrip func(*http.Request) (*http.Response, error)

func (r roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return r(req) }

func okClient() *http.Client {
	return &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: r, Header: http.Header{}}, nil
	})}
}

type fakeSeeder struct {
	seed localstack.Seed
	err  error
	got  localstack.SeedTarget
}

func (f *fakeSeeder) Seed(_ context.Context, t localstack.SeedTarget) (localstack.Seed, error) {
	f.got = t
	return f.seed, f.err
}

func freePort(t *testing.T) int {
	t.Helper()
	var lc net.ListenConfig
	l, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	addr, ok := l.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("unexpected address %v", l.Addr())
	}
	return addr.Port
}

func baseOptions(t *testing.T, r localstack.Runner) localstack.Options {
	t.Helper()
	return localstack.Options{
		Image:        "strait:test",
		Name:         "t1",
		StateDir:     filepath.Join(t.TempDir(), "state"),
		Runner:       r,
		HTTPClient:   okClient(),
		Seeder:       &fakeSeeder{seed: localstack.Seed{ProjectID: "proj_1", Key: localstack.NewSecret("strait_secretkeyvalue1234567890")}},
		APIPort:      freePort(t),
		WorkerPort:   freePort(t),
		PollInterval: time.Millisecond,
		ReadyTimeout: 5 * time.Second,
	}
}

func TestStartRunsDockerWithExactArguments(t *testing.T) {
	t.Parallel()
	r := &fakeRunner{}
	opts := baseOptions(t, r)
	for opts.WorkerPort == opts.APIPort {
		opts.WorkerPort = freePort(t)
	}
	stack, err := localstack.Start(t.Context(), opts)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	wantURL := fmt.Sprintf("http://127.0.0.1:%d", opts.APIPort)
	if stack.APIURL != wantURL {
		t.Errorf("APIURL = %q, want %q", stack.APIURL, wantURL)
	}
	if want := fmt.Sprintf("127.0.0.1:%d", opts.WorkerPort); stack.WorkerAddr != want {
		t.Errorf("WorkerAddr = %q, want %q", stack.WorkerAddr, want)
	}
	if stack.ProjectID != "proj_1" || stack.Key.Reveal() != "strait_secretkeyvalue1234567890" {
		t.Errorf("seed not applied: %q", stack.ProjectID)
	}
	if !strings.HasPrefix(stack.SigningSecret.Reveal(), "esec_") || len(stack.SigningSecret.Reveal()) != len("esec_")+64 {
		t.Errorf("signing secret has the wrong shape")
	}

	got := r.subcommands()
	want := []string{
		"version --format {{.Server.Version}}",
		"network create --label",
		"volume create --label",
		"run -d --name",
		"run -d --name",
		"exec t1-postgres pg_isready",
		"exec t1-redis redis-cli",
		"run -d --name",
	}
	// The ready probe answers on the first try, so no inspect call happens.
	if len(got) != len(want) {
		t.Fatalf("docker calls = %q, want %d calls", got, len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("call %d = %q, want %q", i, got[i], want[i])
		}
	}

	server, ok := r.find("run", "--name t1-server")
	if !ok {
		t.Fatal("no server run")
	}
	wantArgs := []string{
		"run", "-d", "--name", "t1-server", "--network", "t1", "--label", "dev.strait.stack=t1",
		"--stop-timeout", "65",
		"--add-host", "host.docker.internal:host-gateway",
		"-p", fmt.Sprintf("127.0.0.1:%d:8080", opts.APIPort),
		"-p", fmt.Sprintf("127.0.0.1:%d:50051", opts.WorkerPort),
		"-e", "PORT=8080", "-e", "STRAIT_ENV=development", "-e", "MIGRATION_MODE=auto", "-e", "LOG_FORMAT=text",
		"-e", "REDIS_URL=redis://t1-redis:6379",
		"-e", "DATABASE_ALLOW_INSECURE_LOCAL=true", "-e", "ALLOW_PRIVATE_ENDPOINTS=true",
		"-e", "GRPC_BIND_ADDR=0.0.0.0", "-e", "GRPC_PORT=50051", "-e", "GRPC_ALLOW_PLAINTEXT=true",
		"-e", "WORKER_DRAIN_TIMEOUT=30s",
		"-e", "DATABASE_URL", "-e", "INTERNAL_SECRET", "-e", "JWT_SIGNING_KEY", "-e", "ENCRYPTION_KEY", "-e", "SECRET_ENCRYPTION_KEY",
		"strait:test", "serve", "--mode", "all",
	}
	if strings.Join(server.Args, "\x00") != strings.Join(wantArgs, "\x00") {
		t.Errorf("server args:\n got %q\nwant %q", server.Args, wantArgs)
	}

	pg, _ := r.find("run", "--name t1-postgres")
	wantPG := []string{
		"run", "-d", "--name", "t1-postgres", "--network", "t1", "--label", "dev.strait.stack=t1",
		"-v", "t1-pgdata:/var/lib/postgresql",
		"-e", "POSTGRES_USER=strait", "-e", "POSTGRES_DB=strait", "-e", "POSTGRES_PASSWORD", "postgres:19",
	}
	if strings.Join(pg.Args, "\x00") != strings.Join(wantPG, "\x00") {
		t.Errorf("postgres args:\n got %q\nwant %q", pg.Args, wantPG)
	}
	rd, _ := r.find("run", "--name t1-redis")
	wantRedis := []string{
		"run", "-d", "--name", "t1-redis", "--network", "t1", "--label", "dev.strait.stack=t1",
		"redis:8", "redis-server", "--save", "", "--appendonly", "no",
	}
	if strings.Join(rd.Args, "\x00") != strings.Join(wantRedis, "\x00") {
		t.Errorf("redis args:\n got %q\nwant %q", rd.Args, wantRedis)
	}
}

func TestStartKeepsSecretsOutOfDockerArguments(t *testing.T) {
	t.Parallel()
	r := &fakeRunner{}
	if _, err := localstack.Start(t.Context(), baseOptions(t, r)); err != nil {
		t.Fatalf("Start: %v", err)
	}
	var secretValues []string
	for _, c := range r.calls {
		for _, kv := range c.Env {
			_, v, _ := strings.Cut(kv, "=")
			secretValues = append(secretValues, v)
		}
	}
	if len(secretValues) < 6 {
		t.Fatalf("expected the secrets in the environment of docker, got %d values", len(secretValues))
	}
	for _, c := range r.calls {
		joined := strings.Join(c.Args, " ")
		for _, v := range secretValues {
			if strings.Contains(joined, v) {
				t.Fatalf("a secret is in the arguments of docker %s", c.Args[0])
			}
		}
	}
}

func TestSecretIsMaskedEverywhere(t *testing.T) {
	t.Parallel()
	const raw = "strait_supersecretvalue"
	s := localstack.NewSecret(raw)
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	logger.Info("x", "key", s)
	js, err := json.Marshal(struct {
		K localstack.Secret `json:"k"`
	}{s})
	if err != nil {
		t.Fatal(err)
	}
	stack := &localstack.Stack{Key: s, SigningSecret: s}
	outputs := []string{
		s.String(), fmt.Sprintf("%v %+v %#v %s %q %x %d", s, s, s, s, s, s, s),
		fmt.Sprintf("%+v %#v %v", stack, stack, *stack),
		string(js), buf.String(),
	}
	for _, o := range outputs {
		if strings.Contains(o, raw) || strings.Contains(o, "supersecret") {
			t.Errorf("secret leaked in %q", o)
		}
	}
	if s.Reveal() != raw {
		t.Error("Reveal must return the value")
	}
}

func TestStateFileModeAndContent(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("file modes are not enforced on Windows")
	}
	opts := baseOptions(t, &fakeRunner{})
	if _, err := localstack.Start(t.Context(), opts); err != nil {
		t.Fatalf("Start: %v", err)
	}
	info, err := os.Stat(filepath.Join(opts.StateDir, "dev.json"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("dev.json mode = %o, want 600", info.Mode().Perm())
	}
	dir, err := os.Stat(opts.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	if dir.Mode().Perm() != 0o700 {
		t.Errorf("state dir mode = %o, want 700", dir.Mode().Perm())
	}
	raw, _ := os.ReadFile(filepath.Join(opts.StateDir, "dev.json"))
	for _, forbidden := range []string{"INTERNAL_SECRET", "postgres://", "password"} {
		if strings.Contains(string(raw), forbidden) {
			t.Errorf("dev.json mentions %q", forbidden)
		}
	}
}

type memStore struct {
	mu    sync.Mutex
	items map[string][2]localstack.Secret
}

func (m *memStore) Save(_ context.Context, name string, key, sig localstack.Secret) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.items == nil {
		m.items = map[string][2]localstack.Secret{}
	}
	m.items[name] = [2]localstack.Secret{key, sig}
	return nil
}

func (m *memStore) Load(_ context.Context, name string) (key, signingSecret localstack.Secret, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.items[name]
	if !ok {
		return localstack.Secret{}, localstack.Secret{}, errors.New("missing")
	}
	return v[0], v[1], nil
}

func (m *memStore) Delete(_ context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.items, name)
	return nil
}

func TestSecretStoreKeepsTheKeyOutOfTheStateFile(t *testing.T) {
	t.Parallel()
	opts := baseOptions(t, &fakeRunner{})
	store := &memStore{}
	opts.Secrets = store
	stack, err := localstack.Start(t.Context(), opts)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	raw, _ := os.ReadFile(filepath.Join(opts.StateDir, "dev.json"))
	if strings.Contains(string(raw), stack.Key.Reveal()) || strings.Contains(string(raw), stack.SigningSecret.Reveal()) {
		t.Fatal("dev.json holds a secret although a store was given")
	}
	loaded, err := localstack.Load(t.Context(), opts.StateDir, localstack.WithRunner(&fakeRunner{}), localstack.WithSecretStore(store))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.Key.Reveal() != stack.Key.Reveal() {
		t.Error("Load did not read the key from the store")
	}
	if err := loaded.Stop(t.Context()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if _, _, err := store.Load(t.Context(), "t1"); err == nil {
		t.Error("Stop must delete the stored key")
	}
}

func TestLoadRoundTripAndStopOrder(t *testing.T) {
	t.Parallel()
	opts := baseOptions(t, &fakeRunner{})
	started, err := localstack.Start(t.Context(), opts)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	r := &fakeRunner{}
	loaded, err := localstack.Load(t.Context(), opts.StateDir, localstack.WithRunner(r))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.APIURL != started.APIURL || loaded.WorkerAddr != started.WorkerAddr || loaded.ProjectID != "proj_1" ||
		loaded.Key.Reveal() != started.Key.Reveal() {
		t.Errorf("Load differs from Start")
	}
	if err := loaded.Stop(t.Context()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	want := []string{
		"stop --time 65", "rm --force --volumes",
		"stop --time 30", "rm --force --volumes",
		"stop --time 30", "rm --force --volumes",
		"network rm t1", "volume rm t1-pgdata",
	}
	wantNames := []string{"t1-server", "t1-server", "t1-redis", "t1-redis", "t1-postgres", "t1-postgres", "", ""}
	if len(r.calls) != len(want) {
		t.Fatalf("stop made %d calls: %q", len(r.calls), r.subcommands())
	}
	for i, c := range r.calls {
		if !strings.HasPrefix(strings.Join(c.Args, " "), want[i]) {
			t.Errorf("stop step %d = %q, want prefix %q", i, c.Args, want[i])
		}
		if wantNames[i] != "" && c.Args[len(c.Args)-1] != wantNames[i] {
			t.Errorf("stop step %d targets %q, want %q", i, c.Args[len(c.Args)-1], wantNames[i])
		}
	}
	if _, err := os.Stat(filepath.Join(opts.StateDir, "dev.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("dev.json must be removed after Stop, got %v", err)
	}
	if _, err := localstack.Load(t.Context(), opts.StateDir); localstack.CodeOf(err) != localstack.CodeNoStack {
		t.Errorf("Load after Stop = %v, want %s", err, localstack.CodeNoStack)
	}
}

func TestStopKeepsStateWhenSomethingCannotBeRemoved(t *testing.T) {
	t.Parallel()
	opts := baseOptions(t, &fakeRunner{})
	if _, err := localstack.Start(t.Context(), opts); err != nil {
		t.Fatal(err)
	}
	r := &fakeRunner{answer: func(c localstack.Command) ([]byte, error) {
		switch {
		case c.Args[0] == "rm" && c.Args[len(c.Args)-1] == "t1-redis":
			return nil, &localstack.CommandError{Subcommand: "rm", ExitCode: 1, Stderr: "removal in progress"}
		case c.Args[0] == "stop" && c.Args[len(c.Args)-1] == "t1-postgres":
			return nil, &localstack.CommandError{Subcommand: "stop", ExitCode: 1, Stderr: "Error response from daemon: No such container: t1-postgres"}
		}
		return nil, nil
	}}
	loaded, err := localstack.Load(t.Context(), opts.StateDir, localstack.WithRunner(r))
	if err != nil {
		t.Fatal(err)
	}
	err = loaded.Stop(t.Context())
	if localstack.CodeOf(err) != localstack.CodeStopFailed {
		t.Fatalf("Stop = %v, want %s", err, localstack.CodeStopFailed)
	}
	if len(r.calls) != 8 {
		t.Errorf("Stop must go on after a failure, made %d calls", len(r.calls))
	}
	if _, err := os.Stat(filepath.Join(opts.StateDir, "dev.json")); err != nil {
		t.Error("dev.json must stay so the stop can be tried again")
	}
}

func TestDockerMissing(t *testing.T) {
	t.Parallel()
	r := &fakeRunner{answer: func(localstack.Command) ([]byte, error) {
		return nil, fmt.Errorf("run docker version: %w", exec.ErrNotFound)
	}}
	_, err := localstack.Start(t.Context(), baseOptions(t, r))
	if localstack.CodeOf(err) != localstack.CodeDockerMissing {
		t.Fatalf("code = %q, want %q (err %v)", localstack.CodeOf(err), localstack.CodeDockerMissing, err)
	}
	if !strings.Contains(localstack.HintOf(err), "strait dev") {
		t.Errorf("hint %q must name the next command", localstack.HintOf(err))
	}
}

func TestDockerNotRunning(t *testing.T) {
	t.Parallel()
	r := &fakeRunner{answer: func(localstack.Command) ([]byte, error) {
		return nil, &localstack.CommandError{Subcommand: "version", ExitCode: 1, Stderr: "Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?"}
	}}
	_, err := localstack.Start(t.Context(), baseOptions(t, r))
	if localstack.CodeOf(err) != localstack.CodeDockerNotRunning {
		t.Fatalf("code = %q, want %q (err %v)", localstack.CodeOf(err), localstack.CodeDockerNotRunning, err)
	}
}

func TestPortInUseIsRefusedBeforeDockerRuns(t *testing.T) {
	t.Parallel()
	var lc net.ListenConfig
	l, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	port := l.Addr().(*net.TCPAddr).Port
	r := &fakeRunner{}
	opts := baseOptions(t, r)
	opts.APIPort = port
	_, err = localstack.Start(t.Context(), opts)
	if localstack.CodeOf(err) != localstack.CodePortInUse {
		t.Fatalf("code = %q, want %q (err %v)", localstack.CodeOf(err), localstack.CodePortInUse, err)
	}
	if !strings.Contains(err.Error(), strconv.Itoa(port)) {
		t.Errorf("the error must name port %d: %v", port, err)
	}
	for _, c := range r.calls {
		if c.Args[0] == "run" || c.Args[0] == "network" {
			t.Errorf("docker %s ran although the port is taken", c.Args[0])
		}
	}
}

func TestFailedStartRemovesWhatItMade(t *testing.T) {
	t.Parallel()
	r := &fakeRunner{answer: func(c localstack.Command) ([]byte, error) {
		if c.Args[0] == "run" && strings.Contains(strings.Join(c.Args, " "), "--name t1-server") {
			return nil, &localstack.CommandError{Subcommand: "run", ExitCode: 125, Stderr: "Bind for 127.0.0.1:8123 failed: port is already allocated"}
		}
		return defaultAnswer(c)
	}}
	opts := baseOptions(t, r)
	_, err := localstack.Start(t.Context(), opts)
	if localstack.CodeOf(err) != localstack.CodePortInUse {
		t.Fatalf("code = %q, want %q (err %v)", localstack.CodeOf(err), localstack.CodePortInUse, err)
	}
	if _, ok := r.find("network", "network rm t1"); !ok {
		t.Error("the network must be removed after a failed start")
	}
	if _, ok := r.find("volume", "volume rm t1-pgdata"); !ok {
		t.Error("the volume must be removed after a failed start")
	}
	if _, err := os.Stat(filepath.Join(opts.StateDir, "dev.json")); !errors.Is(err, os.ErrNotExist) {
		t.Error("dev.json must be removed after a failed start")
	}
}

// TestImageNotFound proves a pull that fails names the image, and the hint names --image and STRAIT_DEV_IMAGE.
func TestImageNotFound(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, stderr, image string
	}{
		{"pull access denied", "Unable to find image 'strait:test' locally\ndocker: Error response from daemon: pull access denied", "strait:test"},
		{
			"tag not on the registry",
			"docker: Error response from daemon: failed to resolve reference \"ghcr.io/strait-dev/strait:v2\": ghcr.io/strait-dev/strait:v2: not found",
			"ghcr.io/strait-dev/strait:v2",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := &fakeRunner{answer: func(c localstack.Command) ([]byte, error) {
				if c.Args[0] == "run" && strings.Contains(strings.Join(c.Args, " "), "--name t1-server") {
					return nil, &localstack.CommandError{Subcommand: "run", ExitCode: 125, Stderr: tt.stderr}
				}
				return defaultAnswer(c)
			}}
			_, err := localstack.Start(t.Context(), baseOptions(t, r))
			if localstack.CodeOf(err) != localstack.CodeImageNotFound {
				t.Fatalf("code = %q (err %v)", localstack.CodeOf(err), err)
			}
			lsErr, ok := errors.AsType[*localstack.Error](err)
			if !ok {
				t.Fatalf("err %T is not a *localstack.Error", err)
			}
			if !strings.Contains(lsErr.Message, "the image "+tt.image) {
				t.Errorf("message %q does not name %s", lsErr.Message, tt.image)
			}
			for _, want := range []string{"--image", "STRAIT_DEV_IMAGE"} {
				if !strings.Contains(lsErr.Hint, want) {
					t.Errorf("hint %q lacks %s", lsErr.Hint, want)
				}
			}
		})
	}
}

func TestServerExitedBeforeReadyReportsItsLog(t *testing.T) {
	t.Parallel()
	r := &fakeRunner{answer: func(c localstack.Command) ([]byte, error) {
		switch c.Args[0] {
		case "inspect":
			return []byte("exited\n"), nil
		case "logs":
			return []byte("config: ENCRYPTION_KEY is required\n"), nil
		}
		return defaultAnswer(c)
	}}
	opts := baseOptions(t, r)
	opts.HTTPClient = &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("connection refused")
	})}
	_, err := localstack.Start(t.Context(), opts)
	if localstack.CodeOf(err) != localstack.CodeNotReady {
		t.Fatalf("code = %q (err %v)", localstack.CodeOf(err), err)
	}
	if !strings.Contains(localstack.HintOf(err), "ENCRYPTION_KEY is required") {
		t.Errorf("the hint must carry the server log, got %q", localstack.HintOf(err))
	}
}

func TestNotReadyBeforeTheDeadline(t *testing.T) {
	t.Parallel()
	opts := baseOptions(t, &fakeRunner{})
	opts.ReadyTimeout = 30 * time.Millisecond
	opts.HTTPClient = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: http.NoBody, Request: r}, nil
	})}
	_, err := localstack.Start(t.Context(), opts)
	if localstack.CodeOf(err) != localstack.CodeNotReady {
		t.Fatalf("code = %q (err %v)", localstack.CodeOf(err), err)
	}
}

func TestStartRefusesARunningStack(t *testing.T) {
	t.Parallel()
	opts := baseOptions(t, &fakeRunner{})
	if _, err := localstack.Start(t.Context(), opts); err != nil {
		t.Fatal(err)
	}
	r := &fakeRunner{answer: func(c localstack.Command) ([]byte, error) {
		if c.Args[0] == "ps" {
			return []byte("t1-server\trunning\nt1-postgres\trunning\nt1-redis\trunning\n"), nil
		}
		return defaultAnswer(c)
	}}
	opts.Runner = r
	_, err := localstack.Start(t.Context(), opts)
	if localstack.CodeOf(err) != localstack.CodeAlreadyRunning {
		t.Fatalf("code = %q (err %v)", localstack.CodeOf(err), err)
	}
}

func TestStatus(t *testing.T) {
	t.Parallel()
	opts := baseOptions(t, &fakeRunner{})
	if _, err := localstack.Start(t.Context(), opts); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name        string
		ps          string
		running     bool
		ready       bool
		containers  int
		healthClose bool
	}{
		{"all running", "t1-server\trunning\nt1-postgres\trunning\nt1-redis\trunning\n", true, true, 3, false},
		{"one exited", "t1-server\texited\nt1-postgres\trunning\nt1-redis\trunning\n", false, false, 3, false},
		{"none", "", false, false, 0, false},
		{"other stack ignored", "other-server\trunning\n", false, false, 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := &fakeRunner{answer: func(c localstack.Command) ([]byte, error) {
				if c.Args[0] == "ps" {
					return []byte(tt.ps), nil
				}
				return nil, nil
			}}
			s, err := localstack.Load(t.Context(), opts.StateDir, localstack.WithRunner(r), localstack.WithHTTPClient(okClient()))
			if err != nil {
				t.Fatal(err)
			}
			st, err := s.Status(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if st.Running != tt.running || st.Ready != tt.ready || len(st.Containers) != tt.containers {
				t.Errorf("status = %+v", st)
			}
		})
	}
}

func TestLogsPassesFollowAndWriter(t *testing.T) {
	t.Parallel()
	opts := baseOptions(t, &fakeRunner{})
	if _, err := localstack.Start(t.Context(), opts); err != nil {
		t.Fatal(err)
	}
	r := &fakeRunner{answer: func(c localstack.Command) ([]byte, error) {
		if c.Stdout != nil {
			_, _ = c.Stdout.Write([]byte("hello\n"))
		}
		return nil, nil
	}}
	s, err := localstack.Load(t.Context(), opts.StateDir, localstack.WithRunner(r))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := s.Logs(t.Context(), &buf, true); err != nil {
		t.Fatal(err)
	}
	if buf.String() != "hello\n" {
		t.Errorf("logs = %q", buf.String())
	}
	if got := strings.Join(r.calls[0].Args, " "); got != "logs --follow t1-server" {
		t.Errorf("args = %q", got)
	}
}

func TestAppEnv(t *testing.T) {
	t.Parallel()
	s := &localstack.Stack{
		APIURL: "http://127.0.0.1:1", WorkerAddr: "127.0.0.1:2",
		Key: localstack.NewSecret("k"), SigningSecret: localstack.NewSecret("s"),
	}
	got := strings.Join(s.AppEnv(), " ")
	want := "STRAIT_API_URL=http://127.0.0.1:1 STRAIT_API_KEY=k STRAIT_WORKER_ADDR=127.0.0.1:2 STRAIT_SIGNING_SECRET=s"
	if got != want {
		t.Errorf("AppEnv = %q", got)
	}
}

func TestEachStartMakesNewSecrets(t *testing.T) {
	t.Parallel()
	collect := func() string {
		r := &fakeRunner{}
		if _, err := localstack.Start(t.Context(), baseOptions(t, r)); err != nil {
			t.Fatal(err)
		}
		c, _ := r.find("run", "--name t1-server")
		return strings.Join(c.Env, "|")
	}
	first, second := collect(), collect()
	if first == second {
		t.Error("two stacks must not share secrets")
	}
}

func TestInjectedGetenvDecidesTheStateFolder(t *testing.T) {
	t.Parallel()
	xdg := t.TempDir()
	getenv := func(name string) string {
		if name == "XDG_STATE_HOME" {
			return xdg
		}
		return ""
	}
	want := filepath.Join(xdg, "strait")

	got, err := localstack.ResolveStateDir("", getenv)
	if err != nil || got != want {
		t.Fatalf("ResolveStateDir(\"\", getenv) = %q, %v, want %q", got, err, want)
	}
	if got, err := localstack.ResolveStateDir("explicit", getenv); err != nil || got != "explicit" {
		t.Fatalf("ResolveStateDir(explicit) = %q, %v, want explicit", got, err)
	}

	opts := baseOptions(t, &fakeRunner{})
	opts.StateDir, opts.Getenv = "", getenv
	started, err := localstack.Start(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if started.StateDir() != want {
		t.Fatalf("Start state folder = %q, want %q", started.StateDir(), want)
	}
	loaded, err := localstack.Load(t.Context(), "", localstack.WithRunner(&fakeRunner{}), localstack.WithGetenv(getenv))
	if err != nil {
		t.Fatalf("Load through the injected getenv: %v", err)
	}
	if loaded.StateDir() != want || loaded.Name != started.Name {
		t.Fatalf("Load = %q %q, want %q %q", loaded.StateDir(), loaded.Name, want, started.Name)
	}
}
