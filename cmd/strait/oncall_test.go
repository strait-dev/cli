package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

const oncallKey = "sk_test_oncall_0123456789"

// call is one request the fake server saw.
type call struct {
	method, path string
	query        url.Values
	header       http.Header
	body         string
}

// v2Fake is a fake Strait v2 server: handlers by "METHOD /v2/path/{param}", and a log of every request.
type v2Fake struct {
	mu    sync.Mutex
	calls []call
	mux   *http.ServeMux
	url   string
	// routes holds the current handler of each pattern, so a test can replace one.
	routes map[string]http.HandlerFunc
}

func newV2Fake(t *testing.T) *v2Fake {
	t.Helper()
	f := &v2Fake{mux: http.NewServeMux(), routes: map[string]http.HandlerFunc{}}
	srv := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.calls = append(f.calls, call{r.Method, r.URL.Path, r.URL.Query(), r.Header.Clone(), string(body)})
		f.mu.Unlock()
		f.mux.ServeHTTP(w, r)
	}))
	f.url = srv.URL
	return f
}

// handle registers a handler that answers status and the JSON of v.
func (f *v2Fake) handle(t *testing.T, pattern string, status int, v func(r *http.Request) any) {
	t.Helper()
	h := func(w http.ResponseWriter, r *http.Request) { respondJSON(t, w, status, v(r)) }
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.routes[pattern]; !ok {
		f.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			f.mu.Lock()
			current := f.routes[pattern]
			f.mu.Unlock()
			current(w, r)
		})
	}
	f.routes[pattern] = h
}

func (f *v2Fake) seen(method, path string) []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []call
	for _, c := range f.calls {
		if c.method == method && c.path == path {
			out = append(out, c)
		}
	}
	return out
}

func (f *v2Fake) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// cli runs the CLI against the fake with a key.
func (f *v2Fake) cli(t *testing.T, args ...string) result {
	t.Helper()
	return runCLIEnv(t, map[string]string{"STRAIT_SERVER": f.url, "STRAIT_API_KEY": oncallKey}, args...)
}

// runDoc is a run as the v2 server answers it.
func runDoc(id, status string, extra map[string]any) map[string]any {
	doc := map[string]any{
		"id": id, "kind": "workflow", "target": map[string]any{"kind": "workflow", "id": "wf_01HX"},
		"project_id": "proj_1", "status": status, "parent_run_id": nil, "replay_of_run_id": nil,
		"schedule_id": nil, "triggered_by": "api", "created_at": "2026-12-21T10:00:00Z",
	}
	for k, v := range extra {
		doc[k] = v
	}
	return doc
}

func page(items []any, next string) map[string]any {
	p := map[string]any{"data": items, "has_more": next != ""}
	if next != "" {
		p["next_cursor"] = next
	}
	return p
}

// sequence answers statuses[0], statuses[1], ... and then the last one for the same run.
func sequence(id string, statuses ...string) func(*http.Request) any {
	var n atomic.Int64
	return func(*http.Request) any {
		i := int(n.Add(1)) - 1
		if i >= len(statuses) {
			i = len(statuses) - 1
		}
		return runDoc(id, statuses[i], nil)
	}
}

func decodeObject(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("stdout is not one JSON object: %v\n%s", err, s)
	}
	return m
}

func wantExit(t *testing.T, r result, code int) {
	t.Helper()
	if r.code != code {
		t.Fatalf("exit %d, want %d\nstdout: %s\nstderr: %s", r.code, code, r.stdout, r.stderr)
	}
}

func errorCode(t *testing.T, r result) string {
	t.Helper()
	body := decodeObject(t, r.stdout)
	e, _ := body["error"].(map[string]any)
	code, _ := e["code"].(string)
	return code
}

// listFake answers two pages of runs, joined by the cursor c2.
func listFake(t *testing.T) *v2Fake {
	t.Helper()
	f := newV2Fake(t)
	f.handle(t, "GET /v2/runs", 200, func(r *http.Request) any {
		switch r.URL.Query().Get("cursor") {
		case "":
			return page([]any{runDoc("run_1", "failed", nil), runDoc("run_2", "failed", nil)}, "c2")
		case "c2":
			return page([]any{runDoc("run_3", "failed", nil)}, "")
		}
		return page(nil, "")
	})
	return f
}

func TestRunsListPaging(t *testing.T) {
	t.Parallel()

	t.Run("one page keeps next_cursor", func(t *testing.T) {
		t.Parallel()
		f := listFake(t)
		r := f.cli(t, "runs", "list", "--status", "failed", "--target-id", "wf_01HX", "--kind", "workflow", "--top-level", "--limit", "2")
		wantExit(t, r, 0)
		out := decodeObject(t, r.stdout)
		if items, _ := out["data"].([]any); len(items) != 2 || out["has_more"] != true || out["next_cursor"] != "c2" {
			t.Errorf("page = %v", out)
		}
		q := f.seen("GET", "/v2/runs")[0].query
		for k, want := range map[string]string{"status": "failed", "target_id": "wf_01HX", "kind": "workflow", "top_level": "true", "limit": "2"} {
			if q.Get(k) != want {
				t.Errorf("query %s = %q, want %q", k, q.Get(k), want)
			}
		}
	})
	t.Run("all follows next_cursor", func(t *testing.T) {
		t.Parallel()
		f := listFake(t)
		r := f.cli(t, "runs", "list", "--all")
		wantExit(t, r, 0)
		out := decodeObject(t, r.stdout)
		if items, _ := out["data"].([]any); len(items) != 3 || out["has_more"] != false {
			t.Errorf("page = %v", out)
		}
	})
	t.Run("cursor continues", func(t *testing.T) {
		t.Parallel()
		f := listFake(t)
		r := f.cli(t, "runs", "list", "--cursor", "c2")
		wantExit(t, r, 0)
		if items, _ := decodeObject(t, r.stdout)["data"].([]any); len(items) != 1 {
			t.Errorf("stdout = %s", r.stdout)
		}
	})
	t.Run("quiet prints ids", func(t *testing.T) {
		t.Parallel()
		f := listFake(t)
		r := f.cli(t, "runs", "list", "--all", "--quiet")
		wantExit(t, r, 0)
		if got := strings.Fields(r.stdout); len(got) != 3 || got[0] != "run_1" {
			t.Errorf("ids = %v", got)
		}
	})
	t.Run("bad status is a usage error", func(t *testing.T) {
		t.Parallel()
		f := listFake(t)
		r := f.cli(t, "runs", "list", "--status", "done")
		wantExit(t, r, ExitConfigError)
		if !strings.Contains(r.stdout, `"field": "status"`) {
			t.Errorf("stdout = %s", r.stdout)
		}
	})
}

func TestRunsTableOnTerminal(t *testing.T) {
	t.Parallel()
	f := newV2Fake(t)
	f.handle(t, "GET /v2/runs", 200, func(*http.Request) any {
		return page([]any{runDoc("run_1", "failed", nil)}, "")
	})
	state := &appState{opts: &rootOptions{}, ttyFn: func() bool { return true }}
	if !useTable(state) {
		t.Fatal("a terminal with no format is a table")
	}
	state.opts.outputFormat = "json"
	if useTable(state) {
		t.Fatal("--format json is never a table")
	}
	if r := f.cli(t, "runs", "list"); !strings.HasPrefix(strings.TrimSpace(r.stdout), "{") {
		t.Errorf("no terminal must answer JSON, got %s", r.stdout)
	}
}

func TestRunsGetAndSteps(t *testing.T) {
	t.Parallel()
	f := newV2Fake(t)
	f.handle(t, "GET /v2/runs/{run_id}", 200, func(r *http.Request) any {
		return runDoc(r.PathValue("run_id"), "completed", map[string]any{"result": map[string]any{"ok": true}})
	})
	f.handle(t, "GET /v2/runs/{run_id}/steps", 200, func(r *http.Request) any {
		return page([]any{map[string]any{"id": "s1", "run_id": r.PathValue("run_id"), "step_ref": "charge", "status": "completed", "attempt": 1}}, "")
	})
	get := f.cli(t, "runs", "get", "run_9")
	wantExit(t, get, 0)
	if run := decodeObject(t, get.stdout); run["id"] != "run_9" || run["status"] != "completed" {
		t.Errorf("run = %v", run)
	}
	steps := f.cli(t, "runs", "steps", "run_9")
	wantExit(t, steps, 0)
	if !strings.Contains(steps.stdout, `"step_ref": "charge"`) {
		t.Errorf("steps = %s", steps.stdout)
	}
	if missing := f.cli(t, "runs", "get"); missing.code != ExitConfigError {
		t.Errorf("missing id exit %d", missing.code)
	}
}

func TestRunsGetNotFoundGoesThroughErrorPath(t *testing.T) {
	t.Parallel()
	f := newV2Fake(t)
	f.handle(t, "GET /v2/runs/{run_id}", 404, func(*http.Request) any {
		return map[string]any{"error": map[string]any{"code": "run_not_found", "message": "run not found"}}
	})
	r := f.cli(t, "runs", "get", "run_nope")
	wantExit(t, r, ExitNotFound)
	if errorCode(t, r) != "run_not_found" {
		t.Errorf("stdout = %s", r.stdout)
	}
}

func TestRunsWatchUntilDoneExitCodes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		final string
		code  int
	}{
		{"completed", ExitOK},
		{"failed", ExitRunFailed},
		{"dead_letter", ExitRunFailed},
		{"canceled", ExitRunFailed},
		{"expired", ExitRunFailed},
		{"timed_out", ExitRunFailed},
	}
	for _, tt := range tests {
		t.Run(tt.final, func(t *testing.T) {
			t.Parallel()
			f := newV2Fake(t)
			f.handle(t, "GET /v2/runs/{run_id}", 200, sequence("run_w", "queued", "running", tt.final))
			r := f.cli(t, "runs", "watch", "run_w", "--until-done", "--interval", "5ms", "--timeout", "10s")
			wantExit(t, r, tt.code)
			if run := decodeObject(t, r.stdout); run["status"] != tt.final {
				t.Errorf("final run = %v", run)
			}
			if got := len(f.seen("GET", "/v2/runs/run_w")); got != 3 {
				t.Errorf("read the run %d times, want 3", got)
			}
			if tt.code != 0 && !strings.Contains(r.stderr, "ended "+tt.final) {
				t.Errorf("stderr = %q", r.stderr)
			}
		})
	}
}

func TestRunsWatchTimeoutExits10(t *testing.T) {
	t.Parallel()
	f := newV2Fake(t)
	f.handle(t, "GET /v2/runs/{run_id}", 200, sequence("run_w", "running"))
	r := f.cli(t, "runs", "watch", "run_w", "--until-done", "--interval", "5ms", "--timeout", "40ms")
	wantExit(t, r, ExitWaitTimeout)
	if errorCode(t, r) != "wait_timeout" || !strings.Contains(r.stdout, "strait runs get run_w") {
		t.Errorf("stdout = %s", r.stdout)
	}
}

func TestRunsWatchPrintsStatusChanges(t *testing.T) {
	t.Parallel()
	f := newV2Fake(t)
	f.handle(t, "GET /v2/runs/{run_id}", 200, sequence("run_w", "queued", "queued", "running", "completed"))
	r := f.cli(t, "runs", "watch", "run_w", "--interval", "5ms")
	wantExit(t, r, 0)
	var statuses []string
	for line := range strings.SplitSeq(strings.TrimSpace(r.stdout), "\n") {
		statuses = append(statuses, decodeObject(t, line)["status"].(string))
	}
	if strings.Join(statuses, ",") != "queued,running,completed" {
		t.Errorf("status changes = %v", statuses)
	}
}

func TestRunsLogsFollowPrintsEachEventOnce(t *testing.T) {
	t.Parallel()
	f := newV2Fake(t)
	f.handle(t, "GET /v2/runs/{run_id}", 200, sequence("run_l", "running", "running", "completed"))
	var polls atomic.Int64
	f.handle(t, "GET /v2/runs/{run_id}/events", 200, func(*http.Request) any {
		ev := func(id, at, msg string) any {
			return map[string]any{"id": id, "run_id": "run_l", "type": "log", "level": "info", "message": msg, "created_at": at}
		}
		items := []any{ev("e1", "2026-12-21T10:00:01Z", "start")}
		if polls.Add(1) >= 2 {
			items = append(items, ev("e2", "2026-12-21T10:00:02Z", "charged"))
		}
		return page(items, "")
	})
	r := f.cli(t, "runs", "logs", "run_l", "--follow", "--interval", "5ms")
	wantExit(t, r, 0)
	lines := strings.Split(strings.TrimSpace(r.stdout), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], "start") || !strings.Contains(lines[1], "charged") {
		t.Errorf("lines = %q", lines)
	}
}

func TestRunsCancelAndReplay(t *testing.T) {
	t.Parallel()
	f := newV2Fake(t)
	f.handle(t, "POST /v2/runs/{run_id}/cancel", 200, func(r *http.Request) any {
		return runDoc(r.PathValue("run_id"), "canceled", nil)
	})
	f.handle(t, "POST /v2/runs/{run_id}/replay", 201, func(*http.Request) any {
		return runDoc("run_new", "queued", map[string]any{"replay_of_run_id": "run_old"})
	})

	cancel := f.cli(t, "runs", "cancel", "run_old", "--reason", "bad input")
	wantExit(t, cancel, 0)
	if body := f.seen("POST", "/v2/runs/run_old/cancel")[0].body; !strings.Contains(body, `"reason":"bad input"`) {
		t.Errorf("cancel body = %s", body)
	}

	replay := f.cli(t, "runs", "replay", "run_old", "--from", "step", "--step", "charge")
	wantExit(t, replay, 0)
	if body := f.seen("POST", "/v2/runs/run_old/replay")[0].body; !strings.Contains(body, `"from":"step"`) || !strings.Contains(body, `"step":"charge"`) {
		t.Errorf("replay body = %s", body)
	}
	if decodeObject(t, replay.stdout)["id"] != "run_new" {
		t.Errorf("stdout = %s", replay.stdout)
	}

	def := f.cli(t, "runs", "replay", "run_old")
	wantExit(t, def, 0)
	if body := f.seen("POST", "/v2/runs/run_old/replay")[1].body; !strings.Contains(body, `"from":"start"`) {
		t.Errorf("default replay body = %s", body)
	}
	for _, args := range [][]string{
		{"runs", "replay", "run_old", "--from", "step"},
		{"runs", "replay", "run_old", "--step", "charge"},
		{"runs", "replay", "run_old", "--from", "middle"},
	} {
		if r := f.cli(t, args...); r.code != ExitConfigError {
			t.Errorf("%v exit %d, want usage", args, r.code)
		}
	}
}

func TestEventsSend(t *testing.T) {
	t.Parallel()
	f := newV2Fake(t)
	f.handle(t, "POST /v2/events", 201, func(*http.Request) any {
		return map[string]any{"event_id": "evt_1", "source": "orders", "dispatched": 2, "duplicate": false}
	})
	r := f.cli(t, "events", "send", "--source", "orders", "--key", "order-42", "--dedupe-key", "d1", "--payload", `{"order_id":42}`, "-f", "paid=true")
	wantExit(t, r, 0)
	if decodeObject(t, r.stdout)["event_id"] != "evt_1" {
		t.Errorf("stdout = %s", r.stdout)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(f.seen("POST", "/v2/events")[0].body), &body); err != nil {
		t.Fatal(err)
	}
	payload, _ := body["payload"].(map[string]any)
	if body["source"] != "orders" || body["key"] != "order-42" || body["dedupe_key"] != "d1" || payload["order_id"] != float64(42) || payload["paid"] != true {
		t.Errorf("body = %v", body)
	}
	if none := f.cli(t, "events", "send", "-f", "a=1"); none.code != ExitConfigError {
		t.Errorf("no source and no key: exit %d", none.code)
	}
	if bad := f.cli(t, "events", "send", "--source", "s", "--payload", "{nope"); bad.code != ExitConfigError {
		t.Errorf("bad payload: exit %d", bad.code)
	}
}

func TestDeadLetters(t *testing.T) {
	t.Parallel()
	f := newV2Fake(t)
	f.handle(t, "GET /v2/dead-letters", 200, func(*http.Request) any {
		return page([]any{runDoc("run_dl", "dead_letter", map[string]any{"failure_reason": "job_error"})}, "")
	})
	f.handle(t, "POST /v2/runs/{run_id}/replay", 201, func(*http.Request) any { return runDoc("run_re", "queued", nil) })
	f.handle(t, "POST /v2/dead-letters/{run_id}/purge", 200, func(r *http.Request) any {
		return map[string]any{"ok": true, "run_id": r.PathValue("run_id")}
	})

	list := f.cli(t, "dead-letters", "list", "--kind", "workflow", "--target-id", "wf_01HX")
	wantExit(t, list, 0)
	if !strings.Contains(list.stdout, "run_dl") {
		t.Errorf("stdout = %s", list.stdout)
	}
	if q := f.seen("GET", "/v2/dead-letters")[0].query; q.Get("kind") != "workflow" || q.Get("target_id") != "wf_01HX" {
		t.Errorf("query = %v", q)
	}

	replay := f.cli(t, "dead-letters", "replay", "run_dl")
	wantExit(t, replay, 0)
	if decodeObject(t, replay.stdout)["id"] != "run_re" {
		t.Errorf("stdout = %s", replay.stdout)
	}

	before := f.total()
	refused := f.cli(t, "dead-letters", "purge", "run_dl")
	wantExit(t, refused, ExitConfigError)
	if !strings.Contains(refused.stdout, "--yes") {
		t.Errorf("the refusal must name --yes: %s", refused.stdout)
	}
	if f.total() != before || len(f.seen("POST", "/v2/dead-letters/run_dl/purge")) != 0 {
		t.Error("a refused purge must not call the server")
	}

	purged := f.cli(t, "dead-letters", "purge", "run_dl", "--yes")
	wantExit(t, purged, 0)
	if out := decodeObject(t, purged.stdout); out["ok"] != true || out["run_id"] != "run_dl" {
		t.Errorf("stdout = %s", purged.stdout)
	}
}

func TestApprovals(t *testing.T) {
	t.Parallel()
	f := newV2Fake(t)
	approval := func(id string) map[string]any {
		return map[string]any{
			"id": id, "run_id": "run_1", "status": "pending", "project_id": "p", "requested_at": "2026-12-21T10:00:00Z",
			"can_approve": true, "can_reject": true, "approvers": []string{"user_1"},
			"reason_codes": map[string]any{"approve": []string{"verified"}, "reject": []string{"suspicious", "other"}},
		}
	}
	f.handle(t, "GET /v2/approvals", 200, func(*http.Request) any { return page([]any{approval("appr_1")}, "") })
	f.handle(t, "GET /v2/approvals/{approval_id}", 200, func(r *http.Request) any { return approval(r.PathValue("approval_id")) })
	f.handle(t, "POST /v2/approvals/{approval_id}/decide", 200, func(r *http.Request) any {
		return map[string]any{"approval": approval(r.PathValue("approval_id")), "repeated": false}
	})

	list := f.cli(t, "approvals", "list", "--status", "pending", "--waiting")
	wantExit(t, list, 0)
	if q := f.seen("GET", "/v2/approvals")[0].query; q.Get("status") != "pending" || q.Get("waiting") != "true" {
		t.Errorf("query = %v", q)
	}
	if !strings.Contains(list.stdout, "appr_1") {
		t.Errorf("stdout = %s", list.stdout)
	}

	approve := f.cli(t, "approvals", "decide", "appr_1", "--approve", "--comment", "checked")
	wantExit(t, approve, 0)
	deny := f.cli(t, "approvals", "decide", "appr_1", "--deny", "--reason-code", "other")
	wantExit(t, deny, 0)
	calls := f.seen("POST", "/v2/approvals/appr_1/decide")
	if len(calls) != 2 {
		t.Fatalf("decide called %d times", len(calls))
	}
	if b := calls[0].body; !strings.Contains(b, `"verdict":"approve"`) || !strings.Contains(b, `"reason_code":"verified"`) || !strings.Contains(b, `"note":"checked"`) {
		t.Errorf("approve body = %s", b)
	}
	if b := calls[1].body; !strings.Contains(b, `"verdict":"reject"`) || !strings.Contains(b, `"reason_code":"other"`) {
		t.Errorf("deny body = %s", b)
	}
	for _, args := range [][]string{
		{"approvals", "decide", "appr_1"},
		{"approvals", "decide", "appr_1", "--approve", "--deny"},
	} {
		if r := f.cli(t, args...); r.code != ExitConfigError {
			t.Errorf("%v exit %d, want usage", args, r.code)
		}
	}
}

func TestOnCallCommandsNeedAKey(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"runs", "list"},
		{"runs", "get", "run_1"},
		{"trigger", "x"},
		{"events", "send", "--source", "s"},
		{"dead-letters", "list"},
		{"approvals", "list"},
	} {
		r := runCLIEnv(t, map[string]string{"STRAIT_SERVER": "http://127.0.0.1:1"}, args...)
		if r.code != ExitAuthError {
			t.Errorf("%v exit %d, want 4 with no key", args, r.code)
		}
	}
}
