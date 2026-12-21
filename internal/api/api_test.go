package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/strait-dev/cli/internal/api"
	"github.com/strait-dev/cli/internal/api/gen"
	"github.com/strait-dev/cli/internal/spec"
)

const testKey = "strait_0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// recorder collects the waits the client asks for instead of sleeping.
type recorder struct {
	mu    sync.Mutex
	waits []time.Duration
}

func (r *recorder) sleep(_ context.Context, d time.Duration) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.waits = append(r.waits, d)
	return nil
}

func newClient(t *testing.T, h http.Handler, opts api.Options) (*api.Client, *recorder) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	rec := &recorder{}
	opts.BaseURL = srv.URL
	opts.HTTPClient = srv.Client()
	opts.Sleep = rec.sleep
	c, err := api.New(opts)
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	return c, rec
}

func writeError(w http.ResponseWriter, status int, code, message string, extra map[string]any) {
	body := map[string]any{"code": code, "message": message}
	for k, v := range extra {
		body[k] = v
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": body, "request_id": "req_abc"})
}

func TestNewValidatesBaseURL(t *testing.T) {
	t.Parallel()
	for _, base := range []string{"", "not a url", "ftp://x", "https://user:pw@host", "http://"} {
		_, err := api.New(api.Options{BaseURL: base})
		var usage *api.UsageError
		if !errors.As(err, &usage) || api.ExitCode(err) != api.ExitConfigError {
			t.Errorf("New(%q) = %v, want a usage error", base, err)
		}
	}
}

func TestTypedCallSendsKeyProjectAndAgent(t *testing.T) {
	t.Parallel()
	var got http.Header
	c, _ := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		if r.URL.Path != "/v2/me" {
			t.Errorf("path = %s, want /v2/me", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"id":"usr_1","kind":"api_key"}`))
	}), api.Options{Key: testKey, ProjectID: "proj_01", UserAgent: "strait/9.9"})
	res, err := c.GetMeWithResponse(context.Background())
	if err != nil {
		t.Fatalf("GetMeWithResponse: %v", err)
	}
	if res.JSON200 == nil || res.JSON200.Id == nil || *res.JSON200.Id != "usr_1" {
		t.Errorf("JSON200 = %+v, want id usr_1", res.JSON200)
	}
	if got.Get("Authorization") != "Bearer "+testKey || got.Get("X-Project-Id") != "proj_01" || got.Get("User-Agent") != "strait/9.9" {
		t.Errorf("headers = %v", got)
	}
}

func TestNoKeyNoAuthorizationHeader(t *testing.T) {
	t.Parallel()
	c, _ := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := r.Header["Authorization"]; ok {
			t.Errorf("Authorization sent without a key: %v", r.Header)
		}
		if _, ok := r.Header["X-Project-Id"]; ok {
			t.Errorf("X-Project-Id sent without a project")
		}
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}), api.Options{})
	if _, err := c.Health(context.Background()); err != nil {
		t.Fatalf("Health: %v", err)
	}
}

// TestJSONErrorShapeAndExitCodes covers CLI-009: every status and code maps to one Error and one exit code.
func TestJSONErrorShapeAndExitCodes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		status     int
		code       string
		extra      map[string]any
		wantExit   int
		hintHas    string
		wantFieldx string
	}{
		{"unauthorized", 401, "authentication_required", nil, api.ExitAuthError, "strait login", ""},
		{"unauthorized env", 401, "authentication_required", nil, api.ExitAuthError, "STRAIT_API_KEY", ""},
		{"forbidden", 403, "forbidden", nil, api.ExitAuthError, "permission", ""},
		{"not found", 404, "not_found", nil, api.ExitNotFound, "strait api list", ""},
		{"gone", 410, "gone", nil, api.ExitNotFound, "", ""},
		{"conflict", 409, "conflict", nil, api.ExitConflict, "", ""},
		{"run status", 409, "invalid_run_status", map[string]any{"run_status": "completed"}, api.ExitConflict, "strait runs get", ""},
		{"bad request", 400, "bad_request", nil, api.ExitValidation, "strait api describe", ""},
		{"validation detail", 422, "validation_failed", map[string]any{"details": []string{"expected string (body.retry_policy.name)"}}, api.ExitValidation, `"retry_policy.name"`, "retry_policy.name"},
		{"validation field", 422, "validation_failed", map[string]any{"field": "slug"}, api.ExitValidation, `"slug"`, "slug"},
		{"too large", 413, "payload_too_large", nil, api.ExitValidation, "--input", ""},
		{"limit", 409, "limit_exceeded", map[string]any{"kind": "jobs"}, api.ExitConflict, "jobs", ""},
		{"server", 500, "internal_error", nil, api.ExitServerError, "req_abc", ""},
		{"gateway", 504, "gateway_timeout", nil, api.ExitServerError, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, _ := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				writeError(w, tc.status, tc.code, "the message", tc.extra)
			}), api.Options{Key: testKey, MaxRetries: -1})
			_, err := c.GetRunWithResponse(context.Background(), "run_1")
			var apiErr *api.Error
			if !errors.As(err, &apiErr) {
				t.Fatalf("err = %v, want *api.Error", err)
			}
			if apiErr.Status != tc.status || apiErr.Code != tc.code || apiErr.Message != "the message" || apiErr.RequestID != "req_abc" {
				t.Errorf("error = %+v", apiErr)
			}
			if apiErr.Field != tc.wantFieldx {
				t.Errorf("field = %q, want %q", apiErr.Field, tc.wantFieldx)
			}
			if !strings.Contains(apiErr.Hint, tc.hintHas) || (tc.hintHas != "" && apiErr.Hint == "") {
				t.Errorf("hint = %q, want it to hold %q", apiErr.Hint, tc.hintHas)
			}
			if got := api.ExitCode(err); got != tc.wantExit {
				t.Errorf("ExitCode = %d, want %d", got, tc.wantExit)
			}
		})
	}
}

func TestExitCodeOfOtherErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"nil", nil, api.ExitOK},
		{"plain", errors.New("boom"), api.ExitGeneralError},
		{"wrapped api error", fmt.Errorf("get run: %w", &api.Error{Status: 404, Code: "not_found"}), api.ExitNotFound},
		{"usage", api.Usagef("", "bad flag"), api.ExitConfigError},
		{"missing key", api.MissingKey(), api.ExitAuthError},
		{"validation", &spec.ValidationError{Operation: "x", Field: "a"}, api.ExitValidation},
		{"deadline", context.DeadlineExceeded, api.ExitServerError},
		{"rate limited", &api.Error{Status: 429, Code: "rate_limited"}, api.ExitServerError},
		{"unexpected 418", &api.Error{Status: 418}, api.ExitGeneralError},
	}
	for _, tc := range cases {
		if got := api.ExitCode(tc.err); got != tc.want {
			t.Errorf("%s: ExitCode = %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestAsNormalizesEveryError(t *testing.T) {
	t.Parallel()
	if api.As(nil) != nil {
		t.Error("As(nil) should be nil")
	}
	got := api.As(&spec.ValidationError{Operation: "create-job", Field: "slug", Message: "required field is missing"})
	if got.Code != "validation_failed" || got.Field != "slug" || !strings.Contains(got.Hint, "strait api describe create-job") {
		t.Errorf("validation = %+v", got)
	}
	got = api.As(api.Usagef("try --help", "bad %s", "flag"))
	if got.Code != "usage" || got.Message != "bad flag" || got.Hint != "try --help" {
		t.Errorf("usage = %+v", got)
	}
	got = api.As(fmt.Errorf("outer: %w", errors.New("inner")))
	if got.Code != "error" || got.Message != "outer: inner" || got.Hint == "" {
		t.Errorf("plain = %+v", got)
	}
}

// TestNetworkDownAndServerError covers CLI-008: one line, exit 8, never a panic.
func TestNetworkDownAndServerError(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.NotFoundHandler())
	base := srv.URL
	srv.Close()
	c, err := api.New(api.Options{BaseURL: base, Key: testKey})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = c.GetMeWithResponse(context.Background())
	var apiErr *api.Error
	if !errors.As(err, &apiErr) || apiErr.Code != "network_error" {
		t.Fatalf("err = %v, want a network_error", err)
	}
	if strings.Contains(apiErr.Message, "\n") || strings.Contains(apiErr.Message, testKey) || !strings.Contains(apiErr.Hint, "strait context current") {
		t.Errorf("message = %q, hint = %q", apiErr.Message, apiErr.Hint)
	}
	if api.ExitCode(err) != api.ExitServerError {
		t.Errorf("ExitCode = %d, want 8", api.ExitCode(err))
	}

	c, _ = newClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "<html>Bad gateway</html>", http.StatusBadGateway)
	}), api.Options{MaxRetries: -1})
	_, err = c.GetMeWithResponse(context.Background())
	if !errors.As(err, &apiErr) || apiErr.Code != "unexpected_response" || apiErr.Status != 502 || api.ExitCode(err) != api.ExitServerError {
		t.Errorf("a non-JSON 502: err = %v", err)
	}
}

func TestCanceledContextIsNotAServerError(t *testing.T) {
	t.Parallel()
	c, _ := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}), api.Options{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := c.GetMeWithResponse(ctx)
	if !errors.Is(err, context.Canceled) || api.ExitCode(err) != api.ExitGeneralError {
		t.Errorf("err = %v, exit %d", err, api.ExitCode(err))
	}
}

func TestRetriesHonorRetryAfter(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	var bodies []string
	var mu sync.Mutex
	c, rec := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		mu.Unlock()
		switch calls.Add(1) {
		case 1:
			w.Header().Set("Retry-After", "2")
			writeError(w, 429, "rate_limited", "slow down", nil)
		case 2:
			writeError(w, 503, "service_unavailable", "busy", nil)
		default:
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"id":"run_01"}`))
		}
	}), api.Options{Key: testKey})
	res, err := c.TriggerJobWithResponse(context.Background(), "job_1", nil, gen.TriggerRequest{Payload: map[string]any{"a": 1}})
	if err != nil {
		t.Fatalf("TriggerJob: %v", err)
	}
	if res.StatusCode() != http.StatusAccepted || calls.Load() != 3 {
		t.Errorf("status %d after %d calls, want 202 after 3", res.StatusCode(), calls.Load())
	}
	if len(rec.waits) != 2 || rec.waits[0] != 2*time.Second || rec.waits[1] != 2*time.Second {
		t.Errorf("waits = %v, want [2s 2s]", rec.waits)
	}
	for i, b := range bodies {
		if b != bodies[0] || !strings.Contains(b, `"a":1`) {
			t.Errorf("attempt %d sent body %q, want the same body each time", i, b)
		}
	}
}

func TestRetriesAreBounded(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	c, rec := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "1")
		writeError(w, 429, "rate_limited", "slow down", nil)
	}), api.Options{MaxRetries: 2})
	_, err := c.GetMeWithResponse(context.Background())
	var apiErr *api.Error
	if !errors.As(err, &apiErr) || apiErr.Status != 429 || calls.Load() != 3 || len(rec.waits) != 2 {
		t.Fatalf("err = %v after %d calls and %d waits, want 429 after 3 calls and 2 waits", err, calls.Load(), len(rec.waits))
	}
	if apiErr.RetryAfter != time.Second || !strings.Contains(apiErr.Hint, "wait 1 seconds") {
		t.Errorf("RetryAfter = %v, hint = %q", apiErr.RetryAfter, apiErr.Hint)
	}
}

func TestRetryAfterBeyondTheLimitIsNotWaitedFor(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	c, rec := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "3600")
		writeError(w, 503, "service_unavailable", "later", nil)
	}), api.Options{MaxRetryWait: 10 * time.Second})
	_, err := c.GetMeWithResponse(context.Background())
	var apiErr *api.Error
	if !errors.As(err, &apiErr) || calls.Load() != 1 || len(rec.waits) != 0 {
		t.Fatalf("err = %v, %d calls, %d waits; want 1 call and no wait", err, calls.Load(), len(rec.waits))
	}
	if apiErr.RetryAfter != time.Hour || !strings.Contains(apiErr.Hint, "3600 seconds") {
		t.Errorf("RetryAfter = %v, hint = %q", apiErr.RetryAfter, apiErr.Hint)
	}
}

func TestOnlyRateLimitAndUnavailableAreRetried(t *testing.T) {
	t.Parallel()
	for _, status := range []int{400, 401, 404, 409, 500, 502} {
		var calls atomic.Int32
		c, _ := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			writeError(w, status, "x", "no", nil)
		}), api.Options{})
		_, _ = c.GetMeWithResponse(context.Background())
		if calls.Load() != 1 {
			t.Errorf("status %d was retried: %d calls", status, calls.Load())
		}
	}
}

func TestIdempotencyKeyOption(t *testing.T) {
	t.Parallel()
	var got []string
	c, _ := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header.Get("Idempotency-Key"))
		_, _ = w.Write([]byte(`{}`))
	}), api.Options{})
	if _, err := c.GetMeWithResponse(api.WithIdempotencyKey(context.Background(), "ik_1")); err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetMeWithResponse(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != "ik_1" || got[1] != "" {
		t.Errorf("Idempotency-Key headers = %q, want [ik_1 \"\"]", got)
	}
}

// TestAPIRefusesOtherHost covers SEC-045 and CLI-D9: a redirect never takes the key to another host.
func TestAPIRefusesOtherHost(t *testing.T) {
	t.Parallel()
	var leaked atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked.Store(true)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer other.Close()
	c, _ := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/v2/me", http.StatusTemporaryRedirect)
	}), api.Options{Key: testKey})
	_, err := c.GetMeWithResponse(context.Background())
	var apiErr *api.Error
	if !errors.As(err, &apiErr) || apiErr.Code != "foreign_host" || api.ExitCode(err) != api.ExitConfigError {
		t.Fatalf("err = %v, want foreign_host", err)
	}
	if leaked.Load() {
		t.Error("the other host received a request")
	}
}

func TestPagesFollowNextCursor(t *testing.T) {
	t.Parallel()
	var cursors []string
	c, _ := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cursor := r.URL.Query().Get("cursor")
		cursors = append(cursors, cursor)
		switch cursor {
		case "":
			_, _ = w.Write([]byte(`{"data":[{"id":"run_1"},{"id":"run_2"}],"has_more":true,"next_cursor":"c2"}`))
		case "c2":
			_, _ = w.Write([]byte(`{"data":[{"id":"run_3"}],"has_more":true,"next_cursor":"c3"}`))
		default:
			_, _ = w.Write([]byte(`{"data":[{"id":"run_4"}],"has_more":false}`))
		}
	}), api.Options{})
	fetch := func(ctx context.Context, cursor string) (api.Page[string], error) {
		res, err := c.ListRunsWithResponse(ctx, &gen.ListRunsParams{Cursor: api.Ptr(cursor)})
		if err != nil {
			return api.Page[string]{}, err
		}
		page := api.Page[string]{HasMore: res.JSON200.HasMore, NextCursor: api.Deref(res.JSON200.NextCursor)}
		for _, run := range api.Deref(res.JSON200.Data) {
			page.Items = append(page.Items, run.Id)
		}
		return page, nil
	}
	got, err := api.Collect(api.Pages(context.Background(), fetch), 0)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if strings.Join(got, ",") != "run_1,run_2,run_3,run_4" || strings.Join(cursors, ",") != ",c2,c3" {
		t.Errorf("items = %v, cursors = %q", got, cursors)
	}
	limited, err := api.Collect(api.Pages(context.Background(), fetch), 3)
	if err != nil || len(limited) != 3 {
		t.Errorf("limited = %v, %v; want 3 items", limited, err)
	}
}

func TestPagesStopOnErrorAndRepeatedCursor(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	n := 0
	got, err := api.Collect(api.Pages(context.Background(), func(_ context.Context, _ string) (api.Page[int], error) {
		n++
		if n == 2 {
			return api.Page[int]{}, boom
		}
		return api.Page[int]{Items: []int{n}, HasMore: true, NextCursor: "next"}, nil
	}), 0)
	if !errors.Is(err, boom) || len(got) != 1 {
		t.Errorf("got %v, err %v; want one item then boom", got, err)
	}
	calls := 0
	_, err = api.Collect(api.Pages(context.Background(), func(_ context.Context, _ string) (api.Page[int], error) {
		calls++
		return api.Page[int]{Items: []int{1}, HasMore: true, NextCursor: "same"}, nil
	}), 0)
	if err != nil || calls != 2 {
		t.Errorf("a repeated cursor: %d calls, err %v; want 2 calls", calls, err)
	}
}

func healthServer(t *testing.T, body string) *api.Client {
	t.Helper()
	c, _ := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(body))
	}), api.Options{})
	return c
}

// TestUpgradeMessage covers CLI-010.
func TestUpgradeMessage(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, body, cli string
		wantUpgrade     bool
	}{
		{"older", `{"status":"ok","api_version":"2","min_cli_version":"0.3.0"}`, "0.2.0", true},
		{"older with v", `{"status":"ok","min_cli_version":"v0.3.0"}`, "v0.2.9", true},
		{"equal", `{"status":"ok","min_cli_version":"0.2.0"}`, "0.2.0", false},
		{"newer", `{"status":"ok","min_cli_version":"0.2.0"}`, "1.0.0", false},
		{"dev build counts as its release", `{"status":"ok","min_cli_version":"0.2.0"}`, "0.2.0-dev", false},
		{"absent", `{"status":"ok"}`, "0.2.0", false},
		{"unreadable minimum", `{"status":"ok","min_cli_version":"soon"}`, "0.2.0", false},
		{"unreadable cli", `{"status":"ok","min_cli_version":"0.2.0"}`, "dev", false},
		{"not JSON", `OK`, "0.2.0", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := healthServer(t, tc.body).CheckVersion(context.Background(), tc.cli)
			var apiErr *api.Error
			if !tc.wantUpgrade {
				if err != nil {
					t.Fatalf("CheckVersion = %v, want nil", err)
				}
				return
			}
			if !errors.As(err, &apiErr) || apiErr.Code != "upgrade_required" || !strings.Contains(apiErr.Message, "upgrade") ||
				!strings.Contains(apiErr.Hint, "brew upgrade") || api.ExitCode(err) != api.ExitConfigError {
				t.Errorf("CheckVersion = %v (%+v)", err, apiErr)
			}
		})
	}
}

func TestVersionCheckNeverFailsForADeadServer(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.NotFoundHandler())
	base := srv.URL
	srv.Close()
	c, _ := api.New(api.Options{BaseURL: base})
	if err := c.CheckVersion(context.Background(), "0.2.0"); err != nil {
		t.Errorf("CheckVersion on a dead server = %v, want nil", err)
	}
}

func TestV1APIVersionIsRefused(t *testing.T) {
	t.Parallel()
	err := healthServer(t, `{"status":"ok","api_version":"1"}`).CheckVersion(context.Background(), "0.2.0")
	var apiErr *api.Error
	if !errors.As(err, &apiErr) || !strings.Contains(apiErr.Hint, "CLI 0.1.x") {
		t.Errorf("err = %v, want the v1 hint", err)
	}
}

// TestV1ServerMessage covers CLI-010: a v1 server has no /v2/me.
func TestV1ServerMessage(t *testing.T) {
	t.Parallel()
	c, _ := newClient(t, http.NotFoundHandler(), api.Options{Key: testKey})
	_, err := c.GetMeWithResponse(context.Background())
	var apiErr *api.Error
	if !errors.As(err, &apiErr) || apiErr.Status != 404 {
		t.Fatalf("err = %v, want a 404", err)
	}
	if !strings.Contains(apiErr.Hint, "server is v1") || !strings.Contains(apiErr.Hint, "CLI 0.1.x") {
		t.Errorf("hint = %q", apiErr.Hint)
	}
	if api.ExitCode(err) != api.ExitNotFound {
		t.Errorf("ExitCode = %d, want 5", api.ExitCode(err))
	}
}

func TestMissingKeyError(t *testing.T) {
	t.Parallel()
	err := api.MissingKey()
	if api.ExitCode(err) != api.ExitAuthError || !strings.Contains(err.Hint, "STRAIT_API_KEY") || !strings.Contains(err.Hint, "strait login") {
		t.Errorf("MissingKey = %+v", err)
	}
}
