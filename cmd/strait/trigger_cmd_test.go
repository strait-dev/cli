package main

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

// triggerFake answers workflows and jobs the way the v2 server does.
func triggerFake(t *testing.T, workflows, jobs []any) *v2Fake {
	t.Helper()
	f := newV2Fake(t)
	f.handle(t, "GET /v2/workflows", 200, func(*http.Request) any { return page(workflows, "") })
	f.handle(t, "GET /v2/jobs", 200, func(*http.Request) any { return page(jobs, "") })
	f.handle(t, "GET /v2/environments", 200, func(*http.Request) any {
		return page([]any{
			map[string]any{"id": "env_prod", "slug": "production", "name": "Production", "project_id": "p"},
			map[string]any{"id": "env_stg", "slug": "staging", "name": "Staging", "project_id": "p"},
		}, "")
	})
	f.handle(t, "POST /v2/workflows/{workflow_id}/trigger", 201, func(r *http.Request) any {
		return map[string]any{
			"id": "run_wf", "workflow_id": r.PathValue("workflow_id"), "version_id": "v1", "code_version": "abc",
			"status": "queued", "created_at": "2026-12-21T10:00:00Z", "created": true,
		}
	})
	f.handle(t, "POST /v2/jobs/{job_id}/trigger", 201, func(*http.Request) any {
		return map[string]any{"id": "run_job", "status": "queued", "idempotency_hit": false}
	})
	return f
}

func wfDoc(id, slug, env string) map[string]any {
	d := map[string]any{"id": id, "slug": slug, "enabled": true, "version_gone_policy": "hold", "created_at": "2026-12-21T10:00:00Z", "updated_at": "2026-12-21T10:00:00Z"}
	if env != "" {
		d["environment_id"] = env
	}
	return d
}

func jobDoc(id, slug, env string) map[string]any {
	d := map[string]any{"id": id, "slug": slug, "name": slug, "enabled": true, "project_id": "p", "created_at": "2026-12-21T10:00:00Z", "updated_at": "2026-12-21T10:00:00Z"}
	if env != "" {
		d["environment_id"] = env
	}
	return d
}

func TestTriggerResolvesSlugAndId(t *testing.T) {
	t.Parallel()
	f := triggerFake(t,
		[]any{wfDoc("wf_01A", "send-invoice", "")},
		[]any{jobDoc("job_01B", "cleanup", "")})

	t.Run("workflow slug", func(t *testing.T) {
		t.Parallel()
		r := f.cli(t, "trigger", "send-invoice", "--input", `{"order_id":42}`, "-f", "dry=true")
		wantExit(t, r, 0)
		calls := f.seen("POST", "/v2/workflows/wf_01A/trigger")
		if len(calls) == 0 || !strings.Contains(calls[0].body, `"order_id":42`) || !strings.Contains(calls[0].body, `"dry":true`) {
			t.Errorf("calls = %+v", calls)
		}
		if decodeObject(t, r.stdout)["id"] != "run_wf" {
			t.Errorf("stdout = %s", r.stdout)
		}
	})
	t.Run("job slug", func(t *testing.T) {
		t.Parallel()
		r := f.cli(t, "trigger", "cleanup")
		wantExit(t, r, 0)
		if len(f.seen("POST", "/v2/jobs/job_01B/trigger")) == 0 {
			t.Error("the job was not triggered")
		}
	})
	t.Run("prefixed ids skip the lookup", func(t *testing.T) {
		t.Parallel()
		g := triggerFake(t, nil, nil)
		wantExit(t, g.cli(t, "trigger", "wf_01Z"), 0)
		wantExit(t, g.cli(t, "trigger", "job_01Z"), 0)
		if len(g.seen("GET", "/v2/workflows"))+len(g.seen("GET", "/v2/jobs")) != 0 {
			t.Error("an id needs no lookup")
		}
		if len(g.seen("POST", "/v2/workflows/wf_01Z/trigger")) != 1 || len(g.seen("POST", "/v2/jobs/job_01Z/trigger")) != 1 {
			t.Errorf("calls = %+v", g.calls)
		}
	})
	t.Run("unknown slug", func(t *testing.T) {
		t.Parallel()
		r := f.cli(t, "trigger", "nope")
		wantExit(t, r, ExitNotFound)
		if errorCode(t, r) != "not_found" {
			t.Errorf("stdout = %s", r.stdout)
		}
	})
	t.Run("a run id is refused", func(t *testing.T) {
		t.Parallel()
		r := f.cli(t, "trigger", "run_01HX")
		wantExit(t, r, ExitConfigError)
		if !strings.Contains(r.stdout, "strait runs replay run_01HX") {
			t.Errorf("stdout = %s", r.stdout)
		}
	})
	t.Run("input conflicts", func(t *testing.T) {
		t.Parallel()
		r := f.cli(t, "trigger", "send-invoice", "--input", "{}", "--input-file", "x.json")
		wantExit(t, r, ExitConfigError)
		wantExit(t, f.cli(t, "trigger", "send-invoice", "--input", "{bad"), ExitConfigError)
	})
}

func TestTriggerAmbiguousSlugListsBoth(t *testing.T) {
	t.Parallel()
	f := triggerFake(t, []any{wfDoc("wf_01A", "report", "")}, []any{jobDoc("job_01B", "report", "")})
	r := f.cli(t, "trigger", "report")
	wantExit(t, r, ExitConfigError)
	for _, want := range []string{"workflow wf_01A", "job job_01B", "ambiguous"} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("stdout lacks %q: %s", want, r.stdout)
		}
	}
	if len(f.seen("POST", "/v2/workflows/wf_01A/trigger"))+len(f.seen("POST", "/v2/jobs/job_01B/trigger")) != 0 {
		t.Error("an ambiguous slug must trigger nothing")
	}
}

func TestTriggerEnvNarrowsTheLookup(t *testing.T) {
	t.Parallel()
	f := triggerFake(t,
		[]any{wfDoc("wf_prod", "report", "env_prod"), wfDoc("wf_stg", "report", "env_stg")}, nil)
	wantExit(t, f.cli(t, "trigger", "report"), ExitConfigError)
	wantExit(t, f.cli(t, "trigger", "report", "--env", "staging"), 0)
	if len(f.seen("POST", "/v2/workflows/wf_stg/trigger")) != 1 {
		t.Errorf("calls = %+v", f.calls)
	}
	wantExit(t, f.cli(t, "trigger", "report", "--env", "env_prod"), 0)
	if len(f.seen("POST", "/v2/workflows/wf_prod/trigger")) != 1 {
		t.Errorf("calls = %+v", f.calls)
	}
	if r := f.cli(t, "trigger", "report", "--env", "moon"); r.code != ExitNotFound {
		t.Errorf("unknown environment: exit %d", r.code)
	}
}

func TestTriggerSendsIdempotencyKeyHeader(t *testing.T) {
	t.Parallel()
	f := triggerFake(t, []any{wfDoc("wf_01A", "send-invoice", "")}, nil)
	wantExit(t, f.cli(t, "trigger", "send-invoice", "--idempotency-key", "order-42"), 0)
	calls := f.seen("POST", "/v2/workflows/wf_01A/trigger")
	if len(calls) != 1 || calls[0].header.Get("Idempotency-Key") != "order-42" {
		t.Errorf("trigger headers = %+v", calls)
	}
	if got := f.seen("GET", "/v2/workflows")[0].header.Get("Idempotency-Key"); got != "" {
		t.Errorf("the lookup must not carry the key, got %q", got)
	}
	if got := calls[0].header.Get("Authorization"); got != "Bearer "+oncallKey {
		t.Errorf("Authorization = %q", got)
	}
}

func TestTriggerWaitReturnsTheFinalRun(t *testing.T) {
	t.Parallel()
	f := triggerFake(t, []any{wfDoc("wf_01A", "send-invoice", "")}, []any{jobDoc("job_01B", "cleanup", "")})
	var n atomic.Int64
	f.handle(t, "GET /v2/runs/{run_id}", 200, func(r *http.Request) any {
		if n.Add(1) < 3 {
			return runDoc(r.PathValue("run_id"), "running", nil)
		}
		return runDoc(r.PathValue("run_id"), "completed", map[string]any{"result": map[string]any{"invoice": "inv_9"}})
	})

	ok := f.cli(t, "trigger", "send-invoice", "--wait", "--interval", "5ms", "--timeout", "10s")
	wantExit(t, ok, 0)
	run := decodeObject(t, ok.stdout)
	result, _ := run["result"].(map[string]any)
	if run["id"] != "run_wf" || run["status"] != "completed" || result["invoice"] != "inv_9" {
		t.Errorf("final run = %v", run)
	}

	g := triggerFake(t, nil, []any{jobDoc("job_01B", "cleanup", "")})
	g.handle(t, "GET /v2/runs/{run_id}", 200, func(r *http.Request) any {
		return runDoc(r.PathValue("run_id"), "failed", map[string]any{"error": "boom"})
	})
	failed := g.cli(t, "trigger", "cleanup", "--wait", "--interval", "5ms")
	wantExit(t, failed, ExitRunFailed)
	if decodeObject(t, failed.stdout)["status"] != "failed" || !strings.Contains(failed.stderr, "boom") {
		t.Errorf("stdout %s stderr %s", failed.stdout, failed.stderr)
	}

	h := triggerFake(t, nil, nil)
	h.handle(t, "GET /v2/runs/{run_id}", 200, func(r *http.Request) any { return runDoc(r.PathValue("run_id"), "running", nil) })
	slow := h.cli(t, "trigger", "wf_01A", "--wait", "--interval", "5ms", "--timeout", "40ms")
	wantExit(t, slow, ExitWaitTimeout)
}

func TestTriggerWaitWithoutARunYet(t *testing.T) {
	t.Parallel()
	f := triggerFake(t, nil, nil)
	f.handle(t, "POST /v2/jobs/{job_id}/trigger", 201, func(*http.Request) any {
		return map[string]any{"debounced": true, "status": "debounced", "idempotency_hit": false}
	})
	r := f.cli(t, "trigger", "job_01B", "--wait")
	wantExit(t, r, ExitGeneralError)
	if errorCode(t, r) != "no_run_yet" {
		t.Errorf("stdout = %s", r.stdout)
	}
}
