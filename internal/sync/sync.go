// Package sync tells Strait which code is live at an HTTP endpoint, after the
// customer's host deployed it. Strait makes a signed describe call to the
// endpoint and registers what the endpoint answers with: its code version, its
// per-build URL, and its workflows and jobs. The CLI never builds or ships code.
//
// The one entry point is Sync. It hides the idempotency key, the retry of a
// dropped connection, the meaning of the server's answer, and the way an old
// server (one with no sync route yet) is told apart from a wrong request. The
// server is reached through the Server seam, so tests need no network.
package sync

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/strait-dev/cli/internal/api"
)

// Statuses of a code version, a workflow or a job in an answer.
const (
	StatusCreated   = "created"
	StatusUpdated   = "updated"
	StatusUnchanged = "unchanged"
)

// Codes the sync route sends, and the one the CLI gives an old server.
const (
	// CodeNotSupported is a server with no sync route.
	CodeNotSupported = "sync_not_supported"
	// CodeEndpointUnreachable is an endpoint the server could not call.
	CodeEndpointUnreachable = "endpoint_unreachable"
	// CodeDescribeSignatureInvalid is an endpoint that refused Strait's signed describe call (401 or 403),
	// usually because Strait and the app hold different signing secrets.
	CodeDescribeSignatureInvalid = "describe_signature_invalid"
	// CodeSigningSecretRequired is an endpoint new to Strait, synced without its signing secret.
	CodeSigningSecretRequired = "signing_secret_required"
	// CodeEnvironmentNotFound is an environment the project does not have.
	CodeEnvironmentNotFound = "environment_not_found"
)

const (
	defaultAttempts  = 3
	defaultRetryWait = time.Second
	nonceBytes       = 16
	keyHexLen        = 32
	keyPrefix        = "sync_"
	// minSecretLen and maxSecretLen bound the signing secret, as the server does.
	minSecretLen = 32
	maxSecretLen = 4096
)

// Target is what to sync.
type Target struct {
	// URL is where the app's serve() answers, such as https://app.example.com/api/strait.
	URL string
	// Environment is the slug of the Strait environment that receives the code.
	Environment string
	// Nonce makes the idempotency key. Empty means a fresh random one: it is kept
	// for every retry inside this Sync call, so a repeat after a network error is
	// the same request to the server.
	Nonce string
	// Attempts is how many times the call is made when the network fails: 0 means 3.
	Attempts int
	// RetryWait is the pause between attempts: 0 means one second, doubled each time.
	RetryWait time.Duration
	// SigningSecret, when set, is sent so Strait stores it for the endpoint: needed when the endpoint is
	// new to Strait or its secret changed, and the key then needs secrets:write. Empty sends none.
	SigningSecret string
}

// Request is the body of the sync call, and the key that makes it safe to repeat.
type Request struct {
	URL         string `json:"url"`
	Environment string `json:"environment"`
	// SigningSecret is the endpoint's signing secret, sent only when the caller asked for it.
	SigningSecret string `json:"signing_secret,omitempty"`
	// IdempotencyKey travels as the Idempotency-Key header, never in the body.
	IdempotencyKey string `json:"-"`
}

// Change is what the sync did to one workflow or job.
type Change struct {
	Slug   string `json:"slug"`
	Status string `json:"status"`
}

// Response is the answer of the sync route.
type Response struct {
	CodeVersion      string   `json:"code_version"`
	URL              string   `json:"url"`
	PerBuildURL      string   `json:"per_build_url,omitempty"`
	Status           string   `json:"status"`
	Workflows        []Change `json:"workflows"`
	Jobs             []Change `json:"jobs"`
	MissingWorkflows []string `json:"missing_workflows"`
}

// Server is the seam to the sync route of the Strait server.
type Server interface {
	// Sync makes the call. It returns an *api.Error for a refusal or a network failure.
	Sync(ctx context.Context, req Request) (Response, error)
}

// Report is what a sync did, for a person or a program.
type Report struct {
	Environment string   `json:"environment"`
	CodeVersion string   `json:"code_version"`
	URL         string   `json:"url"`
	PerBuildURL string   `json:"per_build_url,omitempty"`
	Status      string   `json:"status"`
	Workflows   []Change `json:"workflows"`
	Jobs        []Change `json:"jobs"`
	// Missing are the workflows the server has for this environment that the
	// endpoint no longer answers with. Sync removes nothing: they stay.
	Missing []string `json:"missing_workflows"`
}

// Changed reports whether the sync registered anything new: a new code version, or a
// workflow or job that is created or updated. A repeat of the same code is not a change.
func (r Report) Changed() bool {
	if r.Status != "" && r.Status != StatusUnchanged {
		return true
	}
	for _, c := range append(append([]Change{}, r.Workflows...), r.Jobs...) {
		if c.Status != StatusUnchanged {
			return true
		}
	}
	return false
}

// Lines is the report as short sentences, one per fact, for the terminal.
func (r Report) Lines() []string {
	lines := []string{}
	if r.Changed() {
		lines = append(lines, fmt.Sprintf("synced code version %s to environment %s", r.CodeVersion, r.Environment))
	} else {
		lines = append(lines, fmt.Sprintf("unchanged: code version %s is already registered for environment %s", r.CodeVersion, r.Environment))
	}
	if r.PerBuildURL != "" {
		lines = append(lines, "per-build URL: "+r.PerBuildURL)
	}
	for _, c := range r.Workflows {
		lines = append(lines, "workflow "+c.Slug+": "+c.Status)
	}
	for _, c := range r.Jobs {
		lines = append(lines, "job "+c.Slug+": "+c.Status)
	}
	if len(r.Missing) > 0 {
		lines = append(lines, fmt.Sprintf("%d workflow(s) are on the server but the endpoint no longer has them: %s; they stay on the server",
			len(r.Missing), strings.Join(r.Missing, ", ")))
	}
	return lines
}

// Sync asks the server to call the endpoint of t and register what it runs.
// The same code version with the same definitions answers "unchanged" and is
// not an error. A network failure is retried with the same idempotency key, so
// it never registers twice. Nothing is registered when the server refuses.
func Sync(ctx context.Context, srv Server, t Target) (Report, error) {
	if err := validate(t); err != nil {
		return Report{}, err
	}
	nonce := t.Nonce
	if nonce == "" {
		var err error
		if nonce, err = newNonce(); err != nil {
			return Report{}, err
		}
	}
	req := Request{
		URL: t.URL, Environment: t.Environment, SigningSecret: t.SigningSecret,
		IdempotencyKey: IdempotencyKey(t.Environment, t.URL, nonce),
	}
	resp, err := callWithRetry(ctx, srv, req, t)
	if err != nil {
		return Report{}, err
	}
	return report(t, resp), nil
}

// callWithRetry sends req, and sends it again with the same idempotency key
// while the failure is one of the network and attempts remain.
func callWithRetry(ctx context.Context, srv Server, req Request, t Target) (Response, error) {
	attempts, wait := t.Attempts, t.RetryWait
	if attempts <= 0 {
		attempts = defaultAttempts
	}
	if wait <= 0 {
		wait = defaultRetryWait
	}

	var resp Response
	var err error
	for attempt := 1; ; attempt++ {
		resp, err = srv.Sync(ctx, req)
		if err == nil || attempt >= attempts || !retryable(err) {
			break
		}
		select {
		case <-ctx.Done():
			return Response{}, fmt.Errorf("sync canceled while waiting to retry: %w", ctx.Err())
		case <-time.After(wait):
		}
		wait *= 2
	}
	if err != nil {
		return Response{}, explain(err, t)
	}
	return resp, nil
}

// IdempotencyKey derives the key of a sync from the environment, the URL and the
// nonce kept for one invocation. The same three values give the same key.
func IdempotencyKey(environment, rawURL, nonce string) string {
	sum := sha256.Sum256([]byte(environment + "\n" + rawURL + "\n" + nonce))
	return keyPrefix + hex.EncodeToString(sum[:])[:keyHexLen]
}

func newNonce() (string, error) {
	b := make([]byte, nonceBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("make the sync nonce: %w", err)
	}
	return hex.EncodeToString(b), nil
}

func validate(t Target) error {
	if strings.TrimSpace(t.Environment) == "" {
		return api.Usagef("pass the environment: `strait sync --url <serve URL> --env production`", "the environment is required")
	}
	u, err := url.Parse(t.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return api.Usagef("pass the URL where your app's serve() answers, such as https://app.example.com/api/strait", "the sync URL %q must be an http(s) URL", t.URL)
	}
	if u.User != nil {
		return api.Usagef("remove the credentials from the URL", "the sync URL must not hold credentials")
	}
	if n := len(t.SigningSecret); n > 0 && (n < minSecretLen || n > maxSecretLen) {
		return api.Usagef("set STRAIT_SIGNING_SECRET to the signing secret your app uses",
			"the signing secret must be %d to %d bytes, it is %d", minSecretLen, maxSecretLen, n)
	}
	return nil
}

func retryable(err error) bool {
	apiErr, ok := errors.AsType[*api.Error](err)
	if !ok {
		return false
	}
	return apiErr.Code == api.CodeNetwork || apiErr.Code == api.CodeTimeout
}

// explain gives a refusal of the server its stable code and the next command to run.
func explain(err error, t Target) error {
	apiErr, ok := errors.AsType[*api.Error](err)
	if !ok {
		return fmt.Errorf("sync %s: %w", t.URL, err)
	}
	out := *apiErr
	switch {
	case (apiErr.Status == http.StatusNotFound || apiErr.Status == http.StatusMethodNotAllowed) && !knownRefusal(apiErr.Code):
		// A server with no route answers 404 or 405 with no sync code. 501 marks "this server cannot do it".
		return &api.Error{
			Status: http.StatusNotImplemented, Code: CodeNotSupported,
			Message:   "this server has no sync route (POST /v2/endpoints/sync)",
			Hint:      "the server needs the sync route: upgrade the server, or register the code meanwhile with `strait api call register-workflows --input workflows.json`",
			RequestID: apiErr.RequestID,
		}
	case apiErr.Code == CodeEnvironmentNotFound:
		out.Hint = "list the environments with `strait api call list-environments`, then pass one with --env"
	case apiErr.Code == CodeEndpointUnreachable:
		out.Hint = "check that " + t.URL + " answers from the internet (the host may still be deploying: add `--wait-ready 2m`), and that it is the serve() URL"
	case apiErr.Code == CodeDescribeSignatureInvalid:
		out.Hint = "the endpoint refused Strait's signature, so Strait and the app hold different signing secrets: " +
			"if you changed the app's secret, set STRAIT_SIGNING_SECRET to it and run sync again with --with-signing-secret"
	case apiErr.Code == CodeSigningSecretRequired:
		out.Hint = "this endpoint is new to Strait: set STRAIT_SIGNING_SECRET to the app's signing secret and run sync again " +
			"with --with-signing-secret (the key needs secrets:write)"
	}
	return &out
}

func knownRefusal(code string) bool {
	switch code {
	case CodeEnvironmentNotFound, CodeEndpointUnreachable, CodeDescribeSignatureInvalid:
		return true
	}
	return false
}

func report(t Target, r Response) Report {
	rep := Report{
		Environment: t.Environment, CodeVersion: r.CodeVersion, URL: r.URL, PerBuildURL: r.PerBuildURL, Status: r.Status,
		Workflows: r.Workflows, Jobs: r.Jobs, Missing: r.MissingWorkflows,
	}
	if rep.URL == "" {
		rep.URL = t.URL
	}
	if rep.Workflows == nil {
		rep.Workflows = []Change{}
	}
	if rep.Jobs == nil {
		rep.Jobs = []Change{}
	}
	if rep.Missing == nil {
		rep.Missing = []string{}
	}
	return rep
}
