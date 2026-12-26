package localstack

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ensureDocker fails with a clear error when the docker CLI is missing or the daemon is not running.
func ensureDocker(ctx context.Context, r Runner) error {
	_, err := r.Run(ctx, Command{Args: []string{"version", "--format", "{{.Server.Version}}"}})
	if err == nil {
		return nil
	}
	if errors.Is(err, exec.ErrNotFound) {
		return &Error{
			Code:    CodeDockerMissing,
			Message: "docker is not installed",
			Hint:    "install Docker (https://docs.docker.com/get-docker/), then run `strait dev` again",
			Err:     err,
		}
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("check docker: %w", err)
	}
	return &Error{
		Code:    CodeDockerNotRunning,
		Message: "docker is installed but not running",
		Hint:    "start Docker Desktop or the docker service, then run `strait dev` again",
		Err:     err,
	}
}

// classifyRunError turns the failure of `docker run` into an error with a code and a hint.
func classifyRunError(args []string, err error) error {
	if ce, ok := errors.AsType[*CommandError](err); ok {
		low := strings.ToLower(ce.Stderr)
		switch {
		case strings.Contains(low, "port is already allocated"), strings.Contains(low, "address already in use"):
			return &Error{Code: CodePortInUse, Message: "a port of the local stack is already in use", Hint: "stop the program that uses it, or start again to get other free ports", Err: err}
		case strings.Contains(low, "unable to find image"), strings.Contains(low, "pull access denied"), strings.Contains(low, "manifest unknown"),
			strings.Contains(low, "not found: manifest"), strings.Contains(low, "failed to resolve reference"):
			return imageNotFound(ce.Stderr, err)
		}
	}
	return startFailed("docker "+subcommand(args), err)
}

// missingImage finds the image docker names in its pull failure: 'x' in "Unable to find image 'x' locally", or "x"
// in `failed to resolve reference "x"`.
var missingImage = regexp.MustCompile(`(?:find image|resolve reference) ['"]([^'"]+)['"]`)

// imageNotFound is a pull that failed: it names the image, and the two ways to run another one.
func imageNotFound(stderr string, err error) error {
	what := "an image of the local stack"
	if m := missingImage.FindStringSubmatch(stderr); m != nil {
		what = "the image " + m[1]
	}
	return &Error{
		Code:    CodeImageNotFound,
		Message: "docker could not pull " + what + ": the registry does not have it, or the network is down",
		Hint: "run another server image with `strait dev --image <ref>` or by setting STRAIT_DEV_IMAGE, " +
			"such as one built from a strait checkout (`docker build -t strait:local .`, then `--image strait:local`)",
		Err: err,
	}
}

// ContainerStatus is one container of the stack.
type ContainerStatus struct {
	Name  string `json:"name"`
	Role  string `json:"role"`
	State string `json:"state"`
}

// Status is the state of a stack.
type Status struct {
	Name       string            `json:"name"`
	APIURL     string            `json:"api_url"`
	WorkerAddr string            `json:"worker_addr"`
	ProjectID  string            `json:"project_id,omitempty"`
	Image      string            `json:"image"`
	Containers []ContainerStatus `json:"containers"`
	// Running is true when the server, Postgres and Redis all run.
	Running bool `json:"running"`
	// Ready is true when Running and /health/ready answers 200.
	Ready bool `json:"ready"`
}

// Status asks Docker which containers of the stack exist and runs, and probes /health/ready.
func (s *Stack) Status(ctx context.Context) (Status, error) {
	st := Status{Name: s.Name, APIURL: s.APIURL, WorkerAddr: s.WorkerAddr, ProjectID: s.ProjectID, Image: s.Image}
	out, err := s.run(ctx, "ps", "-a", "--filter", "label="+s.label(), "--format", "{{.Names}}\t{{.State}}")
	if err != nil {
		return st, fmt.Errorf("list the containers of %s: %w", s.Name, err)
	}
	roles := map[string]string{s.server(): "server", s.postgres(): "postgres", s.redis(): "redis"}
	running := 0
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		name, state, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if !ok {
			continue
		}
		role, known := roles[name]
		if !known {
			continue
		}
		st.Containers = append(st.Containers, ContainerStatus{Name: name, Role: role, State: state})
		if state == "running" {
			running++
		}
	}
	st.Running = running == len(roles)
	if st.Running {
		st.Ready = s.probeReady(ctx)
	}
	return st, nil
}

// Logs writes the server's log to w. With follow it keeps going until the context ends.
func (s *Stack) Logs(ctx context.Context, w io.Writer, follow bool) error {
	args := []string{"logs"}
	if follow {
		args = append(args, "--follow")
	}
	args = append(args, s.server())
	_, err := s.runner.Run(ctx, Command{Args: args, Stdout: w})
	if follow && ctx.Err() != nil {
		return nil //nolint:nilerr // following ends when the context does: that is not a failure
	}
	if err != nil {
		return fmt.Errorf("read the server log: %w", err)
	}
	return nil
}

// Stop ends the stack in order: SIGTERM to the server through `docker stop`, with the
// drain timeout and a margin so it finishes the runs in flight, then the server is
// removed, then Redis and Postgres, the network and the volume. A resource already
// gone is not an error. The state file is removed only when everything is gone, so a
// failed stop can be tried again.
//
// Pass a context that outlives Ctrl-C: a cancelled one stops the docker calls.
func (s *Stack) Stop(ctx context.Context) error {
	data := strconv.Itoa(dataStopTimeout)
	steps := [][]string{
		{cmdStop, flagTime, s.stopSeconds(), s.server()},
		{"rm", flagForce, flagVolumes, s.server()},
		{cmdStop, flagTime, data, s.redis()},
		{"rm", flagForce, flagVolumes, s.redis()},
		{cmdStop, flagTime, data, s.postgres()},
		{"rm", flagForce, flagVolumes, s.postgres()},
		{"network", "rm", s.network()},
		{"volume", "rm", s.volume()},
	}
	var errs []error
	for _, args := range steps {
		if _, err := s.run(ctx, args...); err != nil && !alreadyGone(err) {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return &Error{
			Code:    CodeStopFailed,
			Message: "some resources of the local stack could not be removed",
			Hint:    "run `strait dev stop` again, or remove the containers named " + s.Name + "-* with docker",
			Err:     errors.Join(errs...),
		}
	}
	if s.store != nil {
		if err := s.store.Delete(ctx, s.Name); err != nil {
			return fmt.Errorf("delete the stored local key: %w", err)
		}
	}
	return removeState(s.stateDir)
}

func alreadyGone(err error) bool {
	ce, ok := errors.AsType[*CommandError](err)
	if !ok {
		return false
	}
	low := strings.ToLower(ce.Stderr)
	return strings.Contains(low, "no such") || strings.Contains(low, "not found")
}

// LoadOption changes how Load builds the stack.
type LoadOption func(*Stack)

// WithRunner sets the docker runner of a loaded stack.
func WithRunner(r Runner) LoadOption { return func(s *Stack) { s.runner = r } }

// WithSecretStore sets where the key and signing secret are read from.
func WithSecretStore(store SecretStore) LoadOption { return func(s *Stack) { s.store = store } }

// WithGetenv sets the function that reads XDG_STATE_HOME when Load has no state folder. Nil means the
// real environment.
func WithGetenv(getenv func(string) string) LoadOption { return func(s *Stack) { s.getenv = getenv } }

// WithHTTPClient sets the client that probes /health/ready.
func WithHTTPClient(c *http.Client) LoadOption { return func(s *Stack) { s.http = c } }

// Load reads the stack that an earlier process started, for `dev status`, `dev logs`
// and `dev stop`. It returns an *Error with CodeNoStack when there is none. The
// key and signing secret come from the secret store when one is given, else from the
// state file. The context bounds the reads of the secret store.
func Load(ctx context.Context, stateDir string, opts ...LoadOption) (*Stack, error) {
	s := &Stack{poll: DefaultPollInterval, runner: ExecRunner{}, http: &http.Client{Timeout: seedHTTPTimeout}}
	for _, o := range opts {
		o(s)
	}
	if stateDir == "" {
		getenv := s.getenv
		if getenv == nil {
			getenv = osGetenv
		}
		dir, err := defaultStateDir(getenv)
		if err != nil {
			return nil, err
		}
		stateDir = dir
	}
	st, err := readState(stateDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, &Error{Code: CodeNoStack, Message: "no local stack is running", Hint: "run `strait dev` to start one"}
	}
	if err != nil {
		return nil, err
	}
	s.Name, s.Image, s.ProjectID = st.Name, st.Image, st.ProjectID
	s.APIURL = "http://" + loopback + ":" + strconv.Itoa(st.APIPort)
	s.WorkerAddr = loopback + ":" + strconv.Itoa(st.WorkerPort)
	s.stateDir, s.drain = stateDir, time.Duration(st.DrainSeconds)*time.Second
	s.created, s.apiPort, s.wrkPort = st.CreatedAt, st.APIPort, st.WorkerPort
	if s.store != nil {
		key, signing, err := s.store.Load(ctx, s.Name)
		if err != nil {
			return nil, fmt.Errorf("read the stored local key: %w", err)
		}
		s.Key, s.SigningSecret = key, signing
	} else {
		s.Key, s.SigningSecret = NewSecret(st.Key), NewSecret(st.SigningSecret)
	}
	return s, nil
}
