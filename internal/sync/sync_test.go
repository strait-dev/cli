package sync_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/strait-dev/cli/internal/api"
	"github.com/strait-dev/cli/internal/sync"
)

// fakeServer answers from a script: one entry per call, the last repeats.
type fakeServer struct {
	steps []step
	calls []sync.Request
}

type step struct {
	resp sync.Response
	err  error
}

func (f *fakeServer) Sync(_ context.Context, req sync.Request) (sync.Response, error) {
	f.calls = append(f.calls, req)
	i := min(len(f.calls)-1, len(f.steps)-1)
	return f.steps[i].resp, f.steps[i].err
}

var target = sync.Target{URL: "https://app.example.com/api/strait", Environment: "production", RetryWait: time.Nanosecond}

func created() sync.Response {
	return sync.Response{
		CodeVersion: "3f9c2ab", URL: target.URL, PerBuildURL: "https://app-3f9c2ab.example.com/api/strait", Status: sync.StatusCreated,
		Workflows: []sync.Change{{Slug: "send-invoice", Status: sync.StatusCreated}},
		Jobs:      []sync.Change{{Slug: "resize", Status: sync.StatusCreated}},
	}
}

// TestE2ESyncLiveEndpoint is a unit test against a fake Server: CLI-036 needs a real endpoint
// (an SDK serve() and the server's sync route), and neither exists yet. It proves the CLI half:
// what the server answers is what the report says, and the request is the proposed contract.
func TestE2ESyncLiveEndpoint(t *testing.T) {
	t.Parallel()
	srv := &fakeServer{steps: []step{{resp: created()}}}
	rep, err := sync.Sync(context.Background(), srv, target)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if !rep.Changed() || rep.Status != sync.StatusCreated || rep.CodeVersion != "3f9c2ab" || rep.PerBuildURL == "" {
		t.Fatalf("report = %+v", rep)
	}
	if len(srv.calls) != 1 || srv.calls[0].URL != target.URL || srv.calls[0].Environment != "production" {
		t.Fatalf("calls = %+v", srv.calls)
	}
	if !strings.HasPrefix(srv.calls[0].IdempotencyKey, "sync_") {
		t.Fatalf("idempotency key = %q", srv.calls[0].IdempotencyKey)
	}
}

func TestE2ESyncUnchanged(t *testing.T) {
	t.Parallel()
	resp := created()
	resp.Status = sync.StatusUnchanged
	resp.Workflows[0].Status = sync.StatusUnchanged
	resp.Jobs[0].Status = sync.StatusUnchanged
	rep, err := sync.Sync(context.Background(), &fakeServer{steps: []step{{resp: resp}}}, target)
	if err != nil {
		t.Fatalf("an unchanged sync is not an error: %v", err)
	}
	if rep.Changed() {
		t.Fatalf("Changed() = true for %+v", rep)
	}
	if !strings.HasPrefix(rep.Lines()[0], "unchanged") {
		t.Fatalf("first line = %q", rep.Lines()[0])
	}
}

func TestReportChangedWhenOneWorkflowUpdates(t *testing.T) {
	t.Parallel()
	resp := created()
	resp.Status = sync.StatusUnchanged
	resp.Workflows[0].Status = sync.StatusUpdated
	resp.Jobs[0].Status = sync.StatusUnchanged
	rep, err := sync.Sync(context.Background(), &fakeServer{steps: []step{{resp: resp}}}, target)
	if err != nil || !rep.Changed() {
		t.Fatalf("Changed() = %v, err %v", rep.Changed(), err)
	}
}

// TestReportShowsWhatChanged proves the report names the fields that changed and each schedule the code
// declares, keeps the missing workflows on the last line, and counts a deleted schedule as a change.
func TestReportShowsWhatChanged(t *testing.T) {
	t.Parallel()
	resp := created()
	resp.Status = sync.StatusUnchanged
	resp.Workflows[0].Status = sync.StatusUnchanged
	resp.Jobs[0] = sync.Change{Slug: "resize", Status: sync.StatusUpdated, ChangedFields: []string{"timeout", "retry"}}
	resp.Schedules = []sync.ScheduleChange{
		{Name: "code:nightly", TargetKind: "workflow", TargetSlug: "send-invoice", Status: sync.StatusUpdated, ChangedFields: []string{"cron"}},
		{Name: "code:hourly", TargetKind: "job", TargetSlug: "resize", Status: sync.StatusDeleted},
	}
	resp.MissingWorkflows = []string{"old-onboarding"}
	rep, err := sync.Sync(context.Background(), &fakeServer{steps: []step{{resp: resp}}}, target)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	lines := strings.Join(rep.Lines(), "\n")
	for _, want := range []string{
		"job resize: updated (timeout, retry)",
		"schedule code:nightly of workflow send-invoice: updated (cron)",
		"schedule code:hourly of job resize: deleted",
	} {
		if !strings.Contains(lines, want) {
			t.Errorf("report lacks %q:\n%s", want, lines)
		}
	}
	if last := rep.Lines()[len(rep.Lines())-1]; !strings.Contains(last, "old-onboarding") {
		t.Errorf("the last line is %q, want the missing workflows", last)
	}

	tests := []struct {
		name      string
		schedules []sync.ScheduleChange
		want      bool
	}{
		{"no schedules", nil, false},
		{"unchanged schedule", []sync.ScheduleChange{{Name: "code:a", Status: sync.StatusUnchanged}}, false},
		{"deleted schedule", []sync.ScheduleChange{{Name: "code:a", Status: sync.StatusDeleted}}, true},
		{"created schedule", []sync.ScheduleChange{{Name: "code:a", Status: sync.StatusCreated}}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := sync.Report{Status: sync.StatusUnchanged, Schedules: tt.schedules}
			if r.Changed() != tt.want {
				t.Fatalf("Changed() = %v, want %v", r.Changed(), tt.want)
			}
		})
	}
}

// TestReportAlwaysHasSchedules proves the JSON report has a schedules list, empty when the server sent none.
func TestReportAlwaysHasSchedules(t *testing.T) {
	t.Parallel()
	rep, err := sync.Sync(context.Background(), &fakeServer{steps: []step{{resp: created()}}}, target)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"schedules":[]`) {
		t.Fatalf("report JSON lacks an empty schedules list: %s", raw)
	}
}

func TestE2ESyncListsMissingWorkflows(t *testing.T) {
	t.Parallel()
	resp := created()
	resp.MissingWorkflows = []string{"old-onboarding", "legacy-export"}
	rep, err := sync.Sync(context.Background(), &fakeServer{steps: []step{{resp: resp}}}, target)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if !slices.Equal(rep.Missing, resp.MissingWorkflows) {
		t.Fatalf("Missing = %v", rep.Missing)
	}
	last := rep.Lines()[len(rep.Lines())-1]
	for _, want := range []string{"old-onboarding", "legacy-export", "they stay on the server"} {
		if !strings.Contains(last, want) {
			t.Errorf("line %q lacks %q", last, want)
		}
	}
}

func TestE2ESyncRefused(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		err      *api.Error
		wantCode string
		wantExit int
		hintHas  string
	}{
		{"bad key", &api.Error{Status: http.StatusUnauthorized, Code: "authentication_required", Message: "invalid key"}, "authentication_required", api.ExitAuthError, ""},
		{"unknown environment", &api.Error{Status: http.StatusNotFound, Code: sync.CodeEnvironmentNotFound, Message: "no environment qa"}, sync.CodeEnvironmentNotFound, api.ExitNotFound, "--env"},
		{"describe failed", &api.Error{Status: http.StatusBadGateway, Code: sync.CodeEndpointUnreachable, Message: "endpoint answered 500"}, sync.CodeEndpointUnreachable, api.ExitServerError, "--wait-ready"},
		{"bad signature", &api.Error{Status: http.StatusBadGateway, Code: sync.CodeDescribeSignatureInvalid, Message: "signature mismatch"}, sync.CodeDescribeSignatureInvalid, api.ExitServerError, "signing secret"},
		{"bad schedule", &api.Error{Status: http.StatusUnprocessableEntity, Code: sync.CodeDescribeInvalid, Message: "cron is invalid", Field: "jobs[0].schedules[1]"}, sync.CodeDescribeInvalid, api.ExitValidation, "at jobs[0].schedules[1]"},
		{"no schedule permission", &api.Error{Status: http.StatusForbidden, Code: sync.CodeForbidden, Message: "the key lacks schedules:write"}, sync.CodeForbidden, api.ExitAuthError, "schedules:write"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv := &fakeServer{steps: []step{{err: tt.err}}}
			rep, err := sync.Sync(context.Background(), srv, target)
			if err == nil {
				t.Fatalf("a refusal must be an error, got %+v", rep)
			}
			if rep.Changed() || rep.CodeVersion != "" {
				t.Fatalf("a refusal reports nothing registered, got %+v", rep)
			}
			shaped := api.As(err)
			if shaped.Code != tt.wantCode || api.ExitCode(err) != tt.wantExit || !strings.Contains(shaped.Hint, tt.hintHas) {
				t.Fatalf("code %q exit %d hint %q", shaped.Code, api.ExitCode(err), shaped.Hint)
			}
			if len(srv.calls) != 1 {
				t.Fatalf("a refusal is not retried: %d calls", len(srv.calls))
			}
		})
	}
}

func TestSyncRejectsBadTarget(t *testing.T) {
	t.Parallel()
	tests := []sync.Target{
		{URL: "https://app.example.com", Environment: ""},
		{URL: "ftp://app.example.com", Environment: "production"},
		{URL: "not a url", Environment: "production"},
		{URL: "https://user:pw@app.example.com", Environment: "production"},
	}
	for _, tt := range tests {
		srv := &fakeServer{steps: []step{{resp: created()}}}
		_, err := sync.Sync(context.Background(), srv, tt)
		if api.ExitCode(err) != api.ExitConfigError || len(srv.calls) != 0 {
			t.Errorf("target %+v: exit %d, %d calls", tt, api.ExitCode(err), len(srv.calls))
		}
	}
}

func TestE2ESyncRetryAfterNetworkError(t *testing.T) {
	t.Parallel()
	down := &api.Error{Code: api.CodeNetwork, Message: "cannot reach"}
	srv := &fakeServer{steps: []step{{err: down}, {err: down}, {resp: created()}}}
	rep, err := sync.Sync(context.Background(), srv, target)
	if err != nil || rep.Status != sync.StatusCreated {
		t.Fatalf("report %+v, err %v", rep, err)
	}
	if len(srv.calls) != 3 {
		t.Fatalf("calls = %d, want 3", len(srv.calls))
	}
	for _, c := range srv.calls {
		if c.IdempotencyKey != srv.calls[0].IdempotencyKey {
			t.Fatalf("keys differ across retries: %q vs %q", c.IdempotencyKey, srv.calls[0].IdempotencyKey)
		}
	}
}

func TestSyncGivesUpAfterAttempts(t *testing.T) {
	t.Parallel()
	srv := &fakeServer{steps: []step{{err: &api.Error{Code: api.CodeTimeout, Message: "slow"}}}}
	_, err := sync.Sync(context.Background(), srv, target)
	if err == nil || len(srv.calls) != 3 {
		t.Fatalf("err %v, calls %d", err, len(srv.calls))
	}
}

func TestIdempotencyKey(t *testing.T) {
	t.Parallel()
	a := sync.IdempotencyKey("production", "https://a", "n1")
	if a != sync.IdempotencyKey("production", "https://a", "n1") {
		t.Fatal("the same inputs must give the same key")
	}
	for _, other := range []string{
		sync.IdempotencyKey("staging", "https://a", "n1"),
		sync.IdempotencyKey("production", "https://b", "n1"),
		sync.IdempotencyKey("production", "https://a", "n2"),
	} {
		if other == a {
			t.Fatal("a different environment, URL or nonce must give a different key")
		}
	}
	// Two invocations without a nonce must not share a key.
	s1, s2 := &fakeServer{steps: []step{{resp: created()}}}, &fakeServer{steps: []step{{resp: created()}}}
	_, _ = sync.Sync(context.Background(), s1, target)
	_, _ = sync.Sync(context.Background(), s2, target)
	if s1.calls[0].IdempotencyKey == s2.calls[0].IdempotencyKey {
		t.Fatal("each invocation needs its own nonce")
	}
}

func TestSyncStopsWhenContextCanceled(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	srv := &fakeServer{steps: []step{{err: &api.Error{Code: api.CodeNetwork, Message: "down"}}}}
	tgt := target
	tgt.RetryWait = time.Hour
	_, err := sync.Sync(ctx, srv, tgt)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestSyncSendsTheSigningSecretOnlyWhenGiven(t *testing.T) {
	t.Parallel()
	secret := strings.Repeat("s", 40)
	tests := []struct {
		name   string
		secret string
	}{
		{"without", ""},
		{"with", secret},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv := &fakeServer{steps: []step{{resp: created()}}}
			tgt := target
			tgt.SigningSecret = tt.secret
			if _, err := sync.Sync(context.Background(), srv, tgt); err != nil {
				t.Fatalf("Sync: %v", err)
			}
			if got := srv.calls[0].SigningSecret; got != tt.secret {
				t.Fatalf("sent secret %q, want %q", got, tt.secret)
			}
		})
	}
}

func TestSyncRejectsASigningSecretOfTheWrongSize(t *testing.T) {
	t.Parallel()
	for _, n := range []int{1, 31, 4097} {
		srv := &fakeServer{steps: []step{{resp: created()}}}
		tgt := target
		tgt.SigningSecret = strings.Repeat("s", n)
		_, err := sync.Sync(context.Background(), srv, tgt)
		if api.ExitCode(err) != api.ExitConfigError || len(srv.calls) != 0 {
			t.Fatalf("%d bytes: exit %d, calls %d; want 3 and no call", n, api.ExitCode(err), len(srv.calls))
		}
	}
}

func TestSyncSigningSecretRequiredNamesTheFlag(t *testing.T) {
	t.Parallel()
	srv := &fakeServer{steps: []step{{err: &api.Error{
		Status: http.StatusUnprocessableEntity, Code: sync.CodeSigningSecretRequired, Message: "the endpoint is new", Field: "signing_secret",
	}}}}
	_, err := sync.Sync(context.Background(), srv, target)
	shaped := api.As(err)
	if shaped.Code != sync.CodeSigningSecretRequired || api.ExitCode(err) != api.ExitValidation ||
		!strings.Contains(shaped.Hint, "--with-signing-secret") || !strings.Contains(shaped.Hint, "STRAIT_SIGNING_SECRET") {
		t.Fatalf("code %q exit %d hint %q", shaped.Code, api.ExitCode(err), shaped.Hint)
	}
}
