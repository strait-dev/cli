//go:build e2e

package e2e

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// describeBody is the only body of a describe call.
const describeBody = `{"type":"describe"}`

// describeApp stands in for an app's serve(): it answers Strait's signed describe call, and refuses one whose
// signature does not match its own signing secret with 401, as an SDK does.
type describeApp struct {
	mu          sync.Mutex
	secret      string
	codeVersion string
	workflows   []string
	// cron, when set, is the cron of the schedule code:nightly, which the first workflow declares.
	cron    string
	calls   int
	refused int
}

func (a *describeApp) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<16))
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls++
	if err != nil || !a.signedDescribe(r, body) {
		a.refused++
		http.Error(w, "bad signature", http.StatusUnauthorized)
		return
	}
	workflows := make([]map[string]any, 0, len(a.workflows))
	for i, slug := range a.workflows {
		wf := map[string]any{"slug": slug}
		if i == 0 && a.cron != "" {
			wf["schedules"] = []map[string]string{{"name": "code:nightly", "cron": a.cron, "timezone": "UTC"}}
		}
		workflows = append(workflows, wf)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"protocol": "1.0", "sdk": "e2e-describe@0.0.0", "code_version": a.codeVersion, "url": nil,
		"workflows": workflows, "jobs": []any{},
	})
}

// setCron sets the cron of the schedule code:nightly; empty declares no schedule.
func (a *describeApp) setCron(codeVersion, cron string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.codeVersion, a.cron = codeVersion, cron
}

func (a *describeApp) set(secret, codeVersion string, workflows ...string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.secret, a.codeVersion, a.workflows = secret, codeVersion, workflows
}

func (a *describeApp) counts() (calls, refused int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.calls, a.refused
}

// signedDescribe checks the call the way an SDK does: a POST of the describe body, a dsc_ run id, and
// X-Strait-Signature v1=HMAC-SHA256(secret, timestamp.runID.body). Called with a.mu held.
func (a *describeApp) signedDescribe(r *http.Request, body []byte) bool {
	runID := r.Header.Get("X-Run-Id")
	if r.Method != http.MethodPost || string(body) != describeBody ||
		r.Header.Get("X-Strait-Call") != "describe" || !strings.HasPrefix(runID, "dsc_") {
		return false
	}
	ts, err := strconv.ParseInt(r.Header.Get("X-Strait-Timestamp"), 10, 64)
	if err != nil || time.Since(time.Unix(ts, 0)).Abs() > 5*time.Minute {
		return false
	}
	mac := hmac.New(sha256.New, []byte(a.secret))
	mac.Write([]byte(strconv.FormatInt(ts, 10) + "." + runID + "." + string(body)))
	want := "v1=" + hex.EncodeToString(mac.Sum(nil))
	for got := range strings.SplitSeq(r.Header.Get("X-Strait-Signature"), ",") {
		if hmac.Equal([]byte(strings.TrimSpace(got)), []byte(want)) {
			return true
		}
	}
	return false
}

// serveDescribeApp listens on every address of this machine, so the server container reaches it through
// host.docker.internal, and returns the URL the server calls.
func serveDescribeApp(t *testing.T, app *describeApp) string {
	t.Helper()
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatalf("listen for the describe app: %v", err)
	}
	srv := &http.Server{Handler: app, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("describe app: %v", err)
		}
	}()
	t.Cleanup(func() { _ = srv.Close() })
	port := ln.Addr().(*net.TCPAddr).Port
	return "http://host.docker.internal:" + strconv.Itoa(port) + "/api/strait"
}

type syncAnswer struct {
	Status      string `json:"status"`
	CodeVersion string `json:"code_version"`
	Changed     bool   `json:"changed"`
	Workflows   []struct {
		Slug   string `json:"slug"`
		Status string `json:"status"`
	} `json:"workflows"`
	Schedules []struct {
		Name          string   `json:"name"`
		TargetKind    string   `json:"target_kind"`
		TargetSlug    string   `json:"target_slug"`
		Status        string   `json:"status"`
		ChangedFields []string `json:"changed_fields"`
	} `json:"schedules"`
	Missing []string `json:"missing_workflows"`
}

func (s syncAnswer) workflowStatus(slug string) string {
	for _, w := range s.Workflows {
		if w.Slug == slug {
			return w.Status
		}
	}
	return ""
}

// TestE2ESyncAgainstTheLocalStack runs `strait sync` from the built binary against a real server in the
// local stack, which makes a signed describe call to an endpoint on this machine. It covers the first sync
// and its secret, a repeat, a new code version, a rollback, a secret that no longer matches, a schedule the
// code declares, changes and drops, and an environment the project does not have.
//
// The machine's firewall must let containers reach it: ufw's default INPUT policy drops that traffic, and
// every sync then fails with endpoint_unreachable (`sudo ufw allow in from 172.16.0.0/12` opens it).
func TestE2ESyncAgainstTheLocalStack(t *testing.T) {
	r := newDevRig(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Minute)
	defer cancel()

	upCtx, upCancel := context.WithTimeout(ctx, devReadyWait)
	defer upCancel()
	out, errOut, code := r.strait(upCtx, "", nil, "dev", "--detach", "--no-app", "--image", r.image)
	if code != 0 {
		t.Fatalf("dev --detach exit %d\nstdout: %s\nstderr: %s", code, out, errOut)
	}
	up := decodeStatus(t, out)
	key := r.stackKey(t)

	const (
		secret      = "e2e-signing-secret-0123456789abcdef"
		otherSecret = "e2e-signing-secret-rotated-9876543210"
	)
	app := &describeApp{}
	app.set(secret, "build-1", "order-placed", "invoice-sent")
	url := serveDescribeApp(t, app)
	base := []string{"STRAIT_SERVER=" + up.APIURL, "STRAIT_API_KEY=" + key, "STRAIT_PROJECT=" + up.ProjectID}

	syncCmd := func(t *testing.T, env string, extraEnv []string, flags ...string) (syncAnswer, string, int) {
		t.Helper()
		args := append([]string{"sync", "--url", url, "--env", env, "--format", "json"}, flags...)
		out, errOut, code := r.strait(ctx, "", append(append([]string{}, base...), extraEnv...), args...)
		for _, s := range []string{secret, otherSecret, key} {
			if strings.Contains(out+errOut, s) {
				t.Fatalf("sync printed a secret\nstdout: %s\nstderr: %s", out, errOut)
			}
		}
		var ans syncAnswer
		if code == 0 {
			if err := json.Unmarshal([]byte(out), &ans); err != nil {
				t.Fatalf("sync answer is not JSON: %v\n%s", err, out)
			}
		}
		return ans, out + errOut, code
	}
	wantRefusal := func(t *testing.T, text string, code, wantExit int, wantCode string) {
		t.Helper()
		if code != wantExit || !strings.Contains(text, `"`+wantCode+`"`) {
			t.Fatalf("exit %d, want %d with %s\n%s", code, wantExit, wantCode, text)
		}
	}
	withSecret := func(s string) []string { return []string{"STRAIT_SIGNING_SECRET=" + s} }

	t.Run("a new endpoint without its secret is refused", func(t *testing.T) {
		_, text, code := syncCmd(t, "development", nil)
		wantRefusal(t, text, code, 7, "signing_secret_required")
	})

	t.Run("the first sync with the secret registers the code", func(t *testing.T) {
		ans, text, code := syncCmd(t, "development", withSecret(secret), "--with-signing-secret")
		if code != 0 {
			t.Fatalf("exit %d\n%s", code, text)
		}
		if ans.Status != "created" || ans.CodeVersion != "build-1" || !ans.Changed ||
			ans.workflowStatus("order-placed") != "created" || ans.workflowStatus("invoice-sent") != "created" {
			t.Fatalf("answer = %+v", ans)
		}
	})

	t.Run("a repeat of the same code changes nothing", func(t *testing.T) {
		ans, text, code := syncCmd(t, "development", nil)
		if code != 0 || ans.Status != "unchanged" || ans.Changed {
			t.Fatalf("exit %d, answer = %+v\n%s", code, ans, text)
		}
	})

	t.Run("a new code version without a workflow lists it as missing", func(t *testing.T) {
		app.set(secret, "build-2", "order-placed")
		ans, text, code := syncCmd(t, "development", nil)
		if code != 0 || ans.Status != "created" || ans.CodeVersion != "build-2" || !ans.Changed {
			t.Fatalf("exit %d, answer = %+v\n%s", code, ans, text)
		}
		if len(ans.Missing) != 1 || ans.Missing[0] != "invoice-sent" {
			t.Errorf("missing_workflows = %v, want [invoice-sent]", ans.Missing)
		}
	})

	t.Run("a sync of the older build rolls back", func(t *testing.T) {
		app.set(secret, "build-1", "order-placed", "invoice-sent")
		ans, text, code := syncCmd(t, "development", nil)
		if code != 0 || ans.Status != "updated" || ans.CodeVersion != "build-1" || !ans.Changed {
			t.Fatalf("exit %d, answer = %+v\n%s", code, ans, text)
		}
	})

	t.Run("an app whose secret changed refuses the call until the new one is sent", func(t *testing.T) {
		app.set(otherSecret, "build-1", "order-placed", "invoice-sent")
		_, refusedBefore := app.counts()
		_, text, code := syncCmd(t, "development", nil)
		wantRefusal(t, text, code, 8, "describe_signature_invalid")
		if _, refused := app.counts(); refused == refusedBefore {
			t.Error("the app never saw the call it refused")
		}
		if _, text, code := syncCmd(t, "development", withSecret(otherSecret), "--with-signing-secret"); code != 0 {
			t.Fatalf("sync with the new secret exit %d\n%s", code, text)
		}
	})

	t.Run("a schedule of the code is created, updated with its changed fields, and deleted", func(t *testing.T) {
		steps := []struct {
			build, cron, want string
			field             string
		}{
			{"build-3", "0 3 * * *", "created", ""},
			{"build-4", "0 4 * * *", "updated", "cron"},
			{"build-5", "", "deleted", ""},
		}
		for _, st := range steps {
			app.setCron(st.build, st.cron)
			ans, text, code := syncCmd(t, "development", nil)
			if code != 0 || !ans.Changed || len(ans.Schedules) != 1 {
				t.Fatalf("%s: exit %d, answer = %+v\n%s", st.build, code, ans, text)
			}
			got := ans.Schedules[0]
			if got.Name != "code:nightly" || got.TargetKind != "workflow" || got.TargetSlug != "order-placed" || got.Status != st.want {
				t.Fatalf("%s: schedule = %+v, want %s", st.build, got, st.want)
			}
			if st.field != "" && !slices.Contains(got.ChangedFields, st.field) {
				t.Errorf("%s: changed_fields = %v, want %s", st.build, got.ChangedFields, st.field)
			}
		}
	})

	t.Run("a schedule the server cannot read is refused and changes nothing", func(t *testing.T) {
		app.setCron("build-6", "not a cron")
		_, text, code := syncCmd(t, "development", nil)
		wantRefusal(t, text, code, 7, "describe_invalid")
		if !strings.Contains(text, "schedules[0]") {
			t.Errorf("the refusal does not name the schedule:\n%s", text)
		}
		app.setCron("build-5", "")
		if ans, text, code := syncCmd(t, "development", nil); code != 0 || ans.CodeVersion != "build-5" || len(ans.Schedules) != 0 {
			t.Fatalf("after the refusal: exit %d, answer = %+v\n%s", code, ans, text)
		}
	})

	t.Run("an environment the project does not have", func(t *testing.T) {
		_, text, code := syncCmd(t, "no-such-environment", nil)
		wantRefusal(t, text, code, 5, "environment_not_found")
	})

	if calls, _ := app.counts(); calls == 0 {
		t.Error("the server never called the app")
	}
}
