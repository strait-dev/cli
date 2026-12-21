package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/strait-dev/cli/internal/api"
	"github.com/strait-dev/cli/internal/spec"
)

func embedded(t *testing.T) *spec.Spec {
	t.Helper()
	s, err := spec.Embedded()
	if err != nil {
		t.Fatalf("spec.Embedded: %v", err)
	}
	return s
}

func TestCallBuildsPathQueryAndBody(t *testing.T) {
	t.Parallel()
	var method, path, rawQuery, contentType, body string
	c, _ := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		method, path, rawQuery, contentType, body = r.Method, r.URL.EscapedPath(), r.URL.RawQuery, r.Header.Get("Content-Type"), string(b)
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"id":"run_01"}`))
	}), api.Options{Key: testKey})
	res, err := c.Call(context.Background(), embedded(t), "trigger-job", api.CallInput{
		Params: map[string][]string{"job_id": {"job 1/x"}},
		Body:   []byte(`{"payload":{"a":1},"priority":2}`),
	})
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	if method != "POST" || path != "/v2/jobs/job%201%2Fx/trigger" || rawQuery != "" || contentType != "application/json" || !strings.Contains(body, `"priority":2`) {
		t.Errorf("request = %s %s ?%s %s %s", method, path, rawQuery, contentType, body)
	}
	if res.Status != 202 || string(res.Body) != `{"id":"run_01"}` {
		t.Errorf("result = %d %s", res.Status, res.Body)
	}
}

func TestCallValidatesTheBodyBeforeSending(t *testing.T) {
	t.Parallel()
	var sent bool
	c, _ := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		sent = true
		_, _ = w.Write([]byte(`{}`))
	}), api.Options{Key: testKey})
	_, err := c.Call(context.Background(), embedded(t), "create-environment", api.CallInput{Body: []byte(`{"name":"x"}`)})
	var verr *spec.ValidationError
	if !errors.As(err, &verr) || verr.Field != "slug" {
		t.Fatalf("err = %v, want a validation error on slug", err)
	}
	if api.ExitCode(err) != api.ExitValidation || sent {
		t.Errorf("exit = %d, sent = %v; want 7 and nothing sent", api.ExitCode(err), sent)
	}
	shaped := api.As(err)
	if shaped.Field != "slug" || shaped.Code != "validation_failed" {
		t.Errorf("shaped = %+v", shaped)
	}
}

func TestCallUsageErrors(t *testing.T) {
	t.Parallel()
	c, _ := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{}`)) }), api.Options{})
	sp := embedded(t)
	cases := []struct {
		name string
		id   string
		in   api.CallInput
		want string
	}{
		{"unknown parameter", "get-run", api.CallInput{Params: map[string][]string{"run_id": {"r"}, "nope": {"1"}}}, `no parameter "nope"`},
		{"missing path parameter", "get-run", api.CallInput{}, `needs the path parameter "run_id"`},
		{"body for a bodiless operation", "get-run", api.CallInput{Params: map[string][]string{"run_id": {"r"}}, Body: []byte(`{}`)}, "takes no request body"},
		{"missing required body", "create-environment", api.CallInput{}, "needs a request body"},
		{"two values for one", "get-run", api.CallInput{Params: map[string][]string{"run_id": {"a", "b"}}}, "takes one value"},
	}
	for _, tc := range cases {
		_, err := c.Call(context.Background(), sp, tc.id, tc.in)
		var usage *api.UsageError
		if !errors.As(err, &usage) || !strings.Contains(err.Error(), tc.want) || api.ExitCode(err) != api.ExitConfigError {
			t.Errorf("%s: err = %v, want a usage error holding %q", tc.name, err, tc.want)
		}
	}
	if _, err := c.Call(context.Background(), sp, "no-such-op", api.CallInput{}); !errors.Is(err, spec.ErrUnknownOperation) {
		t.Errorf("unknown operation: err = %v", err)
	}
}

func TestCallArrayParametersAreCommaSeparated(t *testing.T) {
	t.Parallel()
	var query string
	c, _ := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.Query().Get("statuses") + "|" + r.URL.Query().Get("limit")
		_, _ = w.Write([]byte(`{"data":[],"has_more":false}`))
	}), api.Options{})
	_, err := c.Call(context.Background(), embedded(t), "list-runs", api.CallInput{
		Params: map[string][]string{"statuses": {"failed", "crashed"}, "limit": {"5"}},
	})
	if err != nil || query != "failed,crashed|5" {
		t.Errorf("query = %q, err = %v", query, err)
	}
}

func TestCallReturnsAPIErrorForNon2xx(t *testing.T) {
	t.Parallel()
	c, _ := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, 404, "not_found", "run not found", nil)
	}), api.Options{})
	_, err := c.Call(context.Background(), embedded(t), "get-run", api.CallInput{Params: map[string][]string{"run_id": {"run_x"}}})
	var apiErr *api.Error
	if !errors.As(err, &apiErr) || apiErr.Status != 404 || api.ExitCode(err) != api.ExitNotFound {
		t.Errorf("err = %v", err)
	}
}

func TestCallNoContent(t *testing.T) {
	t.Parallel()
	c, _ := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }), api.Options{})
	res, err := c.Call(context.Background(), embedded(t), "get-run", api.CallInput{Params: map[string][]string{"run_id": {"r"}}})
	if err != nil || res.Status != 204 || len(res.Body) != 0 {
		t.Errorf("res = %+v, err = %v", res, err)
	}
}

func TestCallPagesYieldsEveryItem(t *testing.T) {
	t.Parallel()
	var seen []string
	c, _ := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cursor := r.URL.Query().Get("cursor")
		seen = append(seen, cursor+"/"+r.URL.Query().Get("status"))
		if cursor == "" {
			_, _ = w.Write([]byte(`{"data":[{"id":"a"},{"id":"b"}],"has_more":true,"next_cursor":"p2"}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"c"}],"has_more":false}`))
	}), api.Options{})
	var ids []string
	for item, err := range c.CallPages(context.Background(), embedded(t), "list-runs", api.CallInput{Params: map[string][]string{"status": {"failed"}}}) {
		if err != nil {
			t.Fatalf("CallPages: %v", err)
		}
		var run struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(item, &run); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, run.ID)
	}
	if strings.Join(ids, ",") != "a,b,c" || strings.Join(seen, ",") != "/failed,p2/failed" {
		t.Errorf("ids = %v, requests = %v", ids, seen)
	}
}

func TestCallPagesRefusesWhatIsNotPaginated(t *testing.T) {
	t.Parallel()
	c, _ := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"id":"r"}`)) }), api.Options{})
	for _, id := range []string{"get-run", "list-runs"} {
		var got error
		for _, err := range c.CallPages(context.Background(), embedded(t), id, api.CallInput{Params: map[string][]string{"run_id": {"r"}}}) {
			got = err
			break
		}
		if _, ok := errors.AsType[*api.UsageError](got); !ok {
			t.Errorf("%s: err = %v, want a usage error", id, got)
		}
	}
}
