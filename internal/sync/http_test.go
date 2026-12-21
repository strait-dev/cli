package sync_test

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/strait-dev/cli/internal/api"
	"github.com/strait-dev/cli/internal/spec"
	"github.com/strait-dev/cli/internal/sync"
)

func newAdapter(t *testing.T, h http.Handler) sync.HTTPServer {
	t.Helper()
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	c, err := api.New(api.Options{BaseURL: ts.URL, Key: "key_test", ProjectID: "proj_1", MaxRetries: -1})
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	return sync.HTTPServer{Client: c}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func TestHTTPServerSendsTheProposedContract(t *testing.T) {
	t.Parallel()
	var gotKey, gotAuth, gotProject, gotPath string
	var body sync.Request
	srv := newAdapter(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey, gotAuth, gotProject, gotPath = r.Header.Get("Idempotency-Key"), r.Header.Get("Authorization"), r.Header.Get("X-Project-Id"), r.Method+" "+r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&body)
		writeJSON(w, http.StatusOK, created())
	}))
	rep, err := sync.Sync(context.Background(), srv, target)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if gotPath != "POST /v2/endpoints/sync" || gotAuth != "Bearer key_test" || gotProject != "proj_1" || gotKey == "" {
		t.Fatalf("path %q auth %q project %q key %q", gotPath, gotAuth, gotProject, gotKey)
	}
	if body.URL != target.URL || body.Environment != "production" {
		t.Fatalf("body = %+v", body)
	}
	if rep.Status != sync.StatusCreated || len(rep.Workflows) != 1 {
		t.Fatalf("report = %+v", rep)
	}
}

func TestHTTPServerRefusals(t *testing.T) {
	t.Parallel()
	envelope := func(code, msg string) map[string]any {
		return map[string]any{"error": map[string]any{"code": code, "message": msg}}
	}
	tests := []struct {
		name     string
		status   int
		body     any
		wantCode string
		wantExit int
	}{
		{"unauthorized", http.StatusUnauthorized, envelope("authentication_required", "bad key"), "authentication_required", api.ExitAuthError},
		{"unknown environment", http.StatusNotFound, envelope(sync.CodeEnvironmentNotFound, "no such environment"), sync.CodeEnvironmentNotFound, api.ExitNotFound},
		{"describe failed", http.StatusBadGateway, envelope(sync.CodeEndpointUnreachable, "endpoint answered 500"), sync.CodeEndpointUnreachable, api.ExitServerError},
		{"route missing 404", http.StatusNotFound, "404 page not found", sync.CodeNotSupported, api.ExitServerError},
		{"route missing envelope 404", http.StatusNotFound, envelope("not_found", "no route"), sync.CodeNotSupported, api.ExitServerError},
		{"route missing 405", http.StatusMethodNotAllowed, "method not allowed", sync.CodeNotSupported, api.ExitServerError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv := newAdapter(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, tt.status, tt.body) }))
			_, err := sync.Sync(context.Background(), srv, target)
			shaped := api.As(err)
			if err == nil || shaped.Code != tt.wantCode || api.ExitCode(err) != tt.wantExit {
				t.Fatalf("err %v code %q exit %d", err, shaped.Code, api.ExitCode(err))
			}
			if tt.wantCode == sync.CodeNotSupported && shaped.Hint == "" {
				t.Fatal("sync_not_supported needs a hint that names the missing route")
			}
		})
	}
}

// TestE2ESyncRetryAfterNetworkErrorHTTP drops the first connection after reading the request, as a
// network failure after the server may have registered the code. The retry must carry the same key.
func TestHTTPRetryAfterDroppedConnectionKeepsKey(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	keys := make(chan string, 8)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		keys <- r.Header.Get("Idempotency-Key")
		if calls.Add(1) == 1 {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				if tc, ok := conn.(*net.TCPConn); ok {
					_ = tc.SetLinger(0)
				}
				_ = conn.Close()
			}
			return
		}
		writeJSON(w, http.StatusOK, created())
	}))
	t.Cleanup(ts.Close)
	c, err := api.New(api.Options{BaseURL: ts.URL, Key: "key_test", MaxRetries: -1})
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	tgt := target
	tgt.RetryWait = time.Millisecond
	rep, err := sync.Sync(context.Background(), sync.HTTPServer{Client: c}, tgt)
	if err != nil || rep.Status != sync.StatusCreated {
		t.Fatalf("report %+v err %v", rep, err)
	}
	close(keys)
	var seen []string
	for k := range keys {
		seen = append(seen, k)
	}
	if len(seen) < 2 {
		t.Fatalf("expected at least two requests, saw %d", len(seen))
	}
	for _, k := range seen {
		if k == "" || k != seen[0] {
			t.Fatalf("idempotency keys differ across the retry: %v", seen)
		}
	}
}

func TestHTTPServerRefusesAnotherHost(t *testing.T) {
	t.Parallel()
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, created()) }))
	t.Cleanup(other.Close)
	srv := newAdapter(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/v2/endpoints/sync", http.StatusTemporaryRedirect)
	}))
	_, err := sync.Sync(context.Background(), srv, target)
	if api.As(err).Code != api.CodeForeignHost {
		t.Fatalf("a redirect to another host must be refused, got %v", err)
	}
}

func TestWaitReady(t *testing.T) {
	t.Parallel()
	var n atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if n.Add(1) < 3 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusMethodNotAllowed) // serve() refuses an unsigned GET: it still answers
	}))
	t.Cleanup(ts.Close)
	if err := sync.WaitReady(context.Background(), ts.URL, 5*time.Second, sync.WaitOptions{Interval: time.Millisecond}); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}
	if n.Load() != 3 {
		t.Fatalf("probes = %d, want 3", n.Load())
	}
}

func TestWaitReadyTimesOut(t *testing.T) {
	t.Parallel()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	t.Cleanup(ts.Close)
	err := sync.WaitReady(context.Background(), ts.URL, 30*time.Millisecond, sync.WaitOptions{Interval: 5 * time.Millisecond})
	if api.As(err).Code != sync.CodeEndpointUnreachable {
		t.Fatalf("err = %v", err)
	}
}

// TestSyncTypesMatchTheSpec keeps the hand-written route, Request and Response in step with operation
// sync-endpoint of the embedded OpenAPI file: a field renamed on the server fails here, not in a run.
func TestSyncTypesMatchTheSpec(t *testing.T) {
	t.Parallel()
	op, err := spec.Describe("sync-endpoint")
	if err != nil {
		t.Fatalf("describe sync-endpoint: %v", err)
	}
	if op.Path != sync.Route || !strings.EqualFold(op.Method, http.MethodPost) {
		t.Fatalf("spec route = %s %s, want POST %s", op.Method, op.Path, sync.Route)
	}

	body, err := json.Marshal(sync.Request{
		URL: "https://app.example.com/api/strait", Environment: "production",
		SigningSecret: strings.Repeat("s", 32), IdempotencyKey: "never in the body",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := spec.Validate("sync-endpoint", body); err != nil {
		t.Errorf("the spec refuses the request body %s: %v", body, err)
	}

	var answer struct {
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required"`
	}
	for _, r := range op.Responses {
		if r.Status == "200" {
			if err := json.Unmarshal(r.Schema, &answer); err != nil {
				t.Fatalf("read the 200 schema: %v", err)
			}
		}
	}
	if len(answer.Properties) == 0 {
		t.Fatal("sync-endpoint documents no 200 answer")
	}
	ours := map[string]bool{}
	rt := reflect.TypeFor[sync.Response]()
	for f := range rt.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		ours[name] = true
		if _, ok := answer.Properties[name]; !ok {
			t.Errorf("Response.%s reads %q, which the spec's answer does not have", f.Name, name)
		}
	}
	for _, name := range answer.Required {
		if !ours[name] {
			t.Errorf("the spec's answer always has %q, which Response does not read", name)
		}
	}
}
