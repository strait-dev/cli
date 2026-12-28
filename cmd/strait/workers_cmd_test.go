package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

const (
	workerSecretPath   = "/v2/settings/worker-signing-secret"
	workerSecretRotate = "/v2/settings/worker-signing-secret/rotate"
	testWorkerSecret   = "whsec_0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

func workerSecretDoc(withSecret bool) func(*http.Request) any {
	return func(*http.Request) any {
		doc := map[string]any{"created_at": "2026-12-28T10:00:00Z", "rotated_at": "2026-12-28T11:00:00Z", "previous_expires_at": "2026-12-29T11:00:00Z"}
		if withSecret {
			doc["secret"] = testWorkerSecret
		}
		return doc
	}
}

func newWorkerSecretFake(t *testing.T) *v2Fake {
	t.Helper()
	f := newV2Fake(t)
	f.handle(t, "GET "+workerSecretPath, http.StatusOK, workerSecretDoc(false))
	f.handle(t, "POST "+workerSecretRotate, http.StatusOK, workerSecretDoc(true))
	f.mux.HandleFunc("DELETE "+workerSecretPath, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	return f
}

func TestWorkerSecretShow(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		args    []string
		wantEnv string
	}{
		{"the key's environment", nil, ""},
		{"a named environment", []string{"--env", "production"}, "production"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newWorkerSecretFake(t)
			r := f.cli(t, append([]string{"workers", "signing-secret", "show"}, tt.args...)...)
			wantExit(t, r, 0)
			out := decodeObject(t, r.stdout)
			if out["created_at"] != "2026-12-28T10:00:00Z" || out["previous_expires_at"] != "2026-12-29T11:00:00Z" {
				t.Errorf("stdout = %s", r.stdout)
			}
			if _, ok := out["secret"]; ok {
				t.Errorf("show must not print a secret: %s", r.stdout)
			}
			if got := f.seen("GET", workerSecretPath)[0].query.Get("environment"); got != tt.wantEnv {
				t.Errorf("environment = %q, want %q", got, tt.wantEnv)
			}
			if tt.wantEnv != "" && out["environment"] != tt.wantEnv {
				t.Errorf("the output must name the environment: %s", r.stdout)
			}
		})
	}
}

func TestWorkerSecretRotate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		args      []string
		wantGrace string // the grace_period_secs of the body, "" when it is left out
	}{
		{"the server's default grace", nil, ""},
		{"a longer grace", []string{"--grace", "48h"}, "172800"},
		{"no grace", []string{"--grace", "0"}, "0"},
		{"the longest grace", []string{"--grace", "168h"}, "604800"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newWorkerSecretFake(t)
			r := f.cli(t, append([]string{"workers", "signing-secret", "rotate", "--env", "production", "--debug"}, tt.args...)...)
			wantExit(t, r, 0)
			out := decodeObject(t, r.stdout)
			if out["secret"] != testWorkerSecret {
				t.Errorf("rotate must print the new secret once, unredacted: %s", r.stdout)
			}
			if out["variable"] != "STRAIT_WORKER_SIGNING_SECRET" {
				t.Errorf("rotate must name the variable of the workers: %s", r.stdout)
			}
			if strings.Contains(r.stderr, testWorkerSecret) {
				t.Errorf("the debug output must not hold the secret: %s", r.stderr)
			}
			calls := f.seen("POST", workerSecretRotate)
			if len(calls) != 1 || calls[0].query.Get("environment") != "production" {
				t.Fatalf("calls = %+v", calls)
			}
			var body map[string]json.Number
			dec := json.NewDecoder(strings.NewReader(calls[0].body))
			dec.UseNumber()
			if err := dec.Decode(&body); err != nil {
				t.Fatalf("body %q: %v", calls[0].body, err)
			}
			grace, sent := body["grace_period_secs"]
			if (tt.wantGrace == "") == sent || sent && string(grace) != tt.wantGrace {
				t.Errorf("body = %s, want grace_period_secs %q", calls[0].body, tt.wantGrace)
			}
		})
	}
}

func TestWorkerSecretRotateQuietPrintsOnlyTheSecret(t *testing.T) {
	t.Parallel()
	f := newWorkerSecretFake(t)
	r := f.cli(t, "workers", "signing-secret", "rotate", "-q")
	wantExit(t, r, 0)
	if r.stdout != testWorkerSecret+"\n" {
		t.Errorf("stdout = %q, want the secret alone", r.stdout)
	}
}

func TestWorkerSecretRotateRefusesABadGrace(t *testing.T) {
	t.Parallel()
	for _, grace := range []string{"169h", "-1s"} {
		t.Run(grace, func(t *testing.T) {
			t.Parallel()
			f := newWorkerSecretFake(t)
			r := f.cli(t, "workers", "signing-secret", "rotate", "--grace="+grace)
			wantExit(t, r, ExitConfigError)
			if f.total() != 0 {
				t.Error("a bad --grace must not call the server")
			}
		})
	}
}

func TestWorkerSecretDelete(t *testing.T) {
	t.Parallel()
	f := newWorkerSecretFake(t)
	refused := f.cli(t, "workers", "signing-secret", "delete", "--env", "production")
	wantExit(t, refused, ExitConfigError)
	if !strings.Contains(refused.stdout, "--yes") || !strings.Contains(refused.stdout, "STRAIT_WORKER_SIGNING_SECRET") {
		t.Errorf("the refusal must name --yes and what workers do then: %s", refused.stdout)
	}
	if f.total() != 0 {
		t.Error("a refused delete must not call the server")
	}

	deleted := f.cli(t, "workers", "signing-secret", "delete", "--env", "production", "--yes")
	wantExit(t, deleted, 0)
	if out := decodeObject(t, deleted.stdout); !isTrue(out["deleted"]) || out["environment"] != "production" {
		t.Errorf("stdout = %s", deleted.stdout)
	}
	if calls := f.seen("DELETE", workerSecretPath); len(calls) != 1 || calls[0].query.Get("environment") != "production" {
		t.Errorf("calls = %+v", calls)
	}
}

func TestWorkerSecretWithoutASecret(t *testing.T) {
	t.Parallel()
	f := newV2Fake(t)
	f.handle(t, "GET "+workerSecretPath, http.StatusNotFound, func(*http.Request) any {
		return map[string]any{"error": map[string]any{"code": "not_found", "message": "there is no worker signing secret for this environment"}}
	})
	r := f.cli(t, "workers", "signing-secret", "show")
	wantExit(t, r, ExitNotFound)
	e := decodeError(t, r.stdout)
	if e["code"] != "not_found" || !strings.Contains(e["hint"].(string), "signing-secret rotate") {
		t.Errorf("error = %v", e)
	}
}

// TestWorkerSecretOnAnOldServer: Strait 2.0.1 and older have no routes for the secret. They answer 404 "route not
// found", or 405 for a path that another method has.
func TestWorkerSecretOnAnOldServer(t *testing.T) {
	t.Parallel()
	routeNotFound := func(w http.ResponseWriter, _ *http.Request) {
		respondJSON(t, w, http.StatusNotFound, map[string]any{"error": map[string]any{"code": "not_found", "message": "route not found"}})
	}
	methodNotAllowed := func(w http.ResponseWriter, _ *http.Request) {
		respondJSON(t, w, http.StatusMethodNotAllowed, map[string]any{"error": map[string]any{"code": "method_not_allowed", "message": "method not allowed for this route"}})
	}
	tests := []struct {
		name   string
		answer http.HandlerFunc
		args   []string
	}{
		{"show", routeNotFound, []string{"show"}},
		{"rotate", routeNotFound, []string{"rotate"}},
		{"delete", routeNotFound, []string{"delete", "--yes"}},
		{"delete on 405", methodNotAllowed, []string{"delete", "--yes"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newV2Fake(t)
			f.mux.HandleFunc("/", tt.answer)
			r := f.cli(t, append([]string{"workers", "signing-secret"}, tt.args...)...)
			e := decodeError(t, r.stdout)
			if e["code"] != "unsupported_server" || !strings.Contains(e["message"].(string), "newer than 2.0.1") {
				t.Errorf("exit %d, error = %v", r.code, e)
			}
		})
	}
}

// decodeError is the error object of the JSON error a command printed.
func decodeError(t *testing.T, stdout string) map[string]any {
	t.Helper()
	e, ok := decodeObject(t, stdout)["error"].(map[string]any)
	if !ok {
		t.Fatalf("no error object in %s", stdout)
	}
	return e
}
