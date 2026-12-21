// Package api is the client of the Strait v2 REST API.
//
// The typed operations are generated from the OpenAPI file of the server (see
// internal/api/gen and `make generate`) and reached through Client. Around them
// this package hides what every call needs: the key and project headers, retries
// of 429 and 503 that honor Retry-After, an optional Idempotency-Key, one typed
// *Error for every non-2xx answer, the page envelope, and the version check.
// The key is sent only to the host of Options.BaseURL.
package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/strait-dev/cli/internal/api/gen"
)

const (
	defaultMaxRetries   = 3
	defaultMaxRetryWait = 30 * time.Second
	retryBaseDelay      = time.Second
	maxErrorBody        = 1 << 20
	defaultTimeout      = 30 * time.Second

	headerProject     = "X-Project-Id"
	headerIdempotency = "Idempotency-Key"
)

// Options configures a Client.
type Options struct {
	// BaseURL is the server, such as https://api.strait.dev, with no /v2.
	BaseURL string
	// Key is the API key. It may be empty for the calls that need none.
	Key string
	// ProjectID is sent as X-Project-Id when set.
	ProjectID string
	// HTTPClient carries the requests. Nil means a client with a 30 second timeout.
	// It is copied: its redirect policy is replaced so that a redirect never leaves the host.
	HTTPClient *http.Client
	// UserAgent is sent as User-Agent. Empty means "strait-cli".
	UserAgent string
	// MaxRetries is how many times a 429 or 503 is retried: 0 means 3, a negative number means never.
	MaxRetries int
	// MaxRetryWait is the longest wait for one retry: 0 means 30 seconds. A
	// Retry-After beyond it is not waited for; the call fails with the error.
	MaxRetryWait time.Duration
	// Sleep waits between retries. Nil means a timer that honors the context.
	Sleep func(ctx context.Context, d time.Duration) error
}

// Client reaches the Strait API. The embedded *gen.ClientWithResponses holds
// the typed operation methods, such as GetMeWithResponse and
// ListRunsWithResponse. A non-2xx answer is returned as the error, an *Error,
// so the response of a call that returned no error is the success one.
type Client struct {
	*gen.ClientWithResponses
	t *transport
}

// New builds a Client.
func New(opts Options) (*Client, error) {
	base, err := parseBase(opts.BaseURL)
	if err != nil {
		return nil, err
	}
	hc := &http.Client{Timeout: defaultTimeout}
	if opts.HTTPClient != nil {
		clone := *opts.HTTPClient
		hc = &clone
	}
	hc.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if !sameHost(req.URL, base) {
			return &Error{
				Code:    CodeForeignHost,
				Message: fmt.Sprintf("the server redirected to %s: the key is sent only to %s", req.URL.Host, base.Host),
				Hint:    "check the server URL of the context with `strait context current`",
			}
		}
		const maxRedirects = 5
		if len(via) >= maxRedirects {
			return errors.New("stopped after 5 redirects")
		}
		return nil
	}
	t := &transport{
		hc: hc, base: base, key: opts.Key, project: opts.ProjectID,
		userAgent: opts.UserAgent, maxRetries: opts.MaxRetries, maxWait: opts.MaxRetryWait, sleep: opts.Sleep,
	}
	if t.userAgent == "" {
		t.userAgent = "strait-cli"
	}
	switch {
	case t.maxRetries == 0:
		t.maxRetries = defaultMaxRetries
	case t.maxRetries < 0:
		t.maxRetries = 0
	}
	if t.maxWait <= 0 {
		t.maxWait = defaultMaxRetryWait
	}
	if t.sleep == nil {
		t.sleep = sleepContext
	}
	typed, err := gen.NewClientWithResponses(strings.TrimRight(base.String(), "/"), gen.WithHTTPClient(t))
	if err != nil {
		return nil, fmt.Errorf("build typed client: %w", err)
	}
	return &Client{ClientWithResponses: typed, t: t}, nil
}

// BaseURL is the server the client talks to.
func (c *Client) BaseURL() string { return strings.TrimRight(c.t.base.String(), "/") }

func parseBase(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, Usagef("set the server with `strait context create <name> --server <url>` or STRAIT_SERVER", "server URL is required")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, Usagef("use a URL such as https://api.strait.dev", "server URL %q must be an http(s) URL", raw)
	}
	if u.User != nil {
		return nil, Usagef("pass the key with STRAIT_API_KEY, never in the URL", "server URL must not hold credentials")
	}
	u.Fragment, u.RawQuery = "", ""
	return u, nil
}

func sameHost(u, base *url.URL) bool {
	return strings.EqualFold(u.Scheme, base.Scheme) && strings.EqualFold(u.Host, base.Host)
}

type ctxKey int

const idempotencyKey ctxKey = iota

// WithIdempotencyKey makes every call made with the returned context send
// key as Idempotency-Key, so the server answers a repeated call with the first
// answer instead of doing it twice.
func WithIdempotencyKey(ctx context.Context, key string) context.Context {
	return context.WithValue(ctx, idempotencyKey, key)
}

// transport is the http.RoundTripper-like doer under the generated client.
type transport struct {
	hc         *http.Client
	base       *url.URL
	key        string
	project    string
	userAgent  string
	maxRetries int
	maxWait    time.Duration
	sleep      func(ctx context.Context, d time.Duration) error
}

// Do sends req to the server of the client and returns its 2xx answer; any
// other answer is an *Error. It refuses a request for another host.
func (t *transport) Do(req *http.Request) (*http.Response, error) {
	if !sameHost(req.URL, t.base) {
		return nil, &Error{
			Code:    CodeForeignHost,
			Message: fmt.Sprintf("refusing to send the request to %s: the key is sent only to %s", req.URL.Host, t.base.Host),
			Hint:    "the server comes from the context: see `strait context current`",
		}
	}
	t.decorate(req)
	for attempt := 0; ; attempt++ {
		resp, err := t.hc.Do(req)
		if err != nil {
			return nil, t.networkError(req.Context(), err)
		}
		if resp.StatusCode < http.StatusBadRequest {
			return resp, nil
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		_ = resp.Body.Close()
		apiErr := fromAnswer(req, resp.StatusCode, resp.Header, body)
		if readErr != nil {
			apiErr.cause = readErr
		}
		if wait, ok := t.retryWait(attempt, resp.StatusCode, apiErr.RetryAfter); ok && rewind(req) {
			if err := t.sleep(req.Context(), wait); err != nil {
				return nil, t.networkError(req.Context(), err)
			}
			continue
		}
		return nil, apiErr
	}
}

func (t *transport) decorate(req *http.Request) {
	if t.key != "" {
		req.Header.Set("Authorization", "Bearer "+t.key)
	}
	if t.project != "" {
		req.Header.Set(headerProject, t.project)
	}
	req.Header.Set("User-Agent", t.userAgent)
	if req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "application/json")
	}
	if key, ok := req.Context().Value(idempotencyKey).(string); ok && key != "" {
		req.Header.Set(headerIdempotency, key)
	}
}

// retryWait says whether a 429 or 503 is retried, and after how long.
func (t *transport) retryWait(attempt, status int, retryAfter time.Duration) (time.Duration, bool) {
	if status != http.StatusTooManyRequests && status != http.StatusServiceUnavailable {
		return 0, false
	}
	if attempt >= t.maxRetries {
		return 0, false
	}
	wait := retryAfter
	if wait == 0 {
		wait = retryBaseDelay << attempt
	}
	if wait > t.maxWait {
		return 0, false
	}
	return wait, true
}

// rewind makes the body of req readable again for another send.
func rewind(req *http.Request) bool {
	if req.Body == nil || req.Body == http.NoBody {
		return true
	}
	if req.GetBody == nil {
		return false
	}
	body, err := req.GetBody()
	if err != nil {
		return false
	}
	req.Body = body
	return true
}

func (t *transport) networkError(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, context.Canceled) {
		return fmt.Errorf("canceled: %w", context.Canceled)
	}
	var urlErr *url.Error
	cause := err
	if errors.As(err, &urlErr) {
		cause = urlErr.Err
	}
	var apiErr *Error
	if errors.As(cause, &apiErr) {
		return apiErr
	}
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return &Error{
			Code: CodeTimeout, Message: fmt.Sprintf("%s did not answer in time", t.base.Host),
			Hint: "run the command again, or raise the limit with --timeout", cause: err,
		}
	}
	return &Error{
		Code: CodeNetwork, Message: fmt.Sprintf("cannot reach %s: %v", t.base.Host, cause),
		Hint: hintServerDown, cause: err,
	}
}

func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return fmt.Errorf("wait for retry: %w", ctx.Err())
	case <-timer.C:
		return nil
	}
}
