package localstack_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/strait-dev/cli/internal/localstack"
)

func TestSeedCommandParsesOutput(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, out, wantKey, wantProject string
	}{
		{"json api_key", `{"api_key":"strait_abcdefghijklmnop1234","project_id":"proj_9"}`, "strait_abcdefghijklmnop1234", "proj_9"},
		{"json key", `{"key":"strait_abcdefghijklmnop1234"}`, "strait_abcdefghijklmnop1234", ""},
		{"text", "Created project.\nAPI key: strait_abcdefghijklmnop1234\n", "strait_abcdefghijklmnop1234", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := &fakeRunner{answer: func(localstack.Command) ([]byte, error) { return []byte(tt.out), nil }}
			seed, err := localstack.SeedCommand{}.Seed(t.Context(), localstack.SeedTarget{Server: "t1-server", Runner: r})
			if err != nil {
				t.Fatal(err)
			}
			if seed.Key.Reveal() != tt.wantKey || seed.ProjectID != tt.wantProject {
				t.Errorf("seed = %v %q", seed, seed.ProjectID)
			}
			if got := strings.Join(r.calls[0].Args, " "); got != "exec t1-server strait seed-dev" {
				t.Errorf("args = %q", got)
			}
		})
	}
}

func TestSeedCommandNoKeyInOutput(t *testing.T) {
	t.Parallel()
	r := &fakeRunner{answer: func(localstack.Command) ([]byte, error) { return []byte("done\n"), nil }}
	_, err := localstack.SeedCommand{}.Seed(t.Context(), localstack.SeedTarget{Server: "s", Runner: r})
	if localstack.CodeOf(err) != localstack.CodeSeedFailed {
		t.Fatalf("err = %v", err)
	}
}

func TestSeedFirstOfFallsBackOnlyWhenUnsupported(t *testing.T) {
	t.Parallel()
	unsupported := &fakeRunner{answer: func(localstack.Command) ([]byte, error) {
		return nil, &localstack.CommandError{Subcommand: "exec", ExitCode: 1, Stderr: `Error: unknown command "seed-dev" for "strait"`}
	}}
	second := &fakeSeeder{seed: localstack.Seed{ProjectID: "p"}}
	got, err := localstack.SeedFirstOf(localstack.SeedCommand{}, second).Seed(t.Context(), localstack.SeedTarget{Server: "s", Runner: unsupported})
	if err != nil || got.ProjectID != "p" {
		t.Fatalf("fallback failed: %v %v", got, err)
	}

	refused := &fakeRunner{answer: func(localstack.Command) ([]byte, error) {
		return nil, &localstack.CommandError{Subcommand: "exec", ExitCode: 1, Stderr: "refused: the database is not empty"}
	}}
	second = &fakeSeeder{}
	_, err = localstack.SeedFirstOf(localstack.SeedCommand{}, second).Seed(t.Context(), localstack.SeedTarget{Server: "s", Runner: refused})
	if localstack.CodeOf(err) != localstack.CodeSeedFailed {
		t.Fatalf("a refused seed must stop the chain: %v", err)
	}
	if second.got.Server != "" {
		t.Error("the second seeder must not run after a real failure")
	}

	_, err = localstack.SeedFirstOf(&fakeSeeder{err: localstack.ErrSeedUnsupported}).Seed(t.Context(), localstack.SeedTarget{})
	if !errors.Is(err, localstack.ErrSeedUnsupported) {
		t.Errorf("err = %v", err)
	}
}

func TestSeedInternalRoutes(t *testing.T) {
	t.Parallel()
	type call struct {
		method, path, secret, actor string
		body                        map[string]any
	}
	var mu sync.Mutex
	var calls []call
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		calls = append(calls, call{r.Method, r.URL.Path, r.Header.Get("X-Internal-Secret"), r.Header.Get("X-Actor-Id"), body})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPut:
			_, _ = w.Write([]byte(`{"organization_id":"org_local_dev","user_id":"usr_local_dev","role":"owner"}`))
		case r.URL.Path == "/v2/projects":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"prj_42"}`))
		default:
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"key":"strait_abcdefghijklmnop1234","id":"key_1"}`))
		}
	}))
	defer srv.Close()

	seed, err := localstack.SeedInternalRoutes{}.Seed(t.Context(), localstack.SeedTarget{
		APIURL: srv.URL, InternalSecret: localstack.NewSecret("internal-secret-value"), HTTP: srv.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if seed.ProjectID != "prj_42" || seed.Key.Reveal() != "strait_abcdefghijklmnop1234" {
		t.Errorf("seed = %v %q", seed, seed.ProjectID)
	}
	want := []struct{ method, path, actor string }{
		{"PUT", "/v2/instance/organizations/org_local_dev/members/usr_local_dev", ""},
		{"POST", "/v2/projects", "usr_local_dev"},
		{"POST", "/v2/instance/projects/prj_42/api-keys", ""},
	}
	if len(calls) != len(want) {
		t.Fatalf("calls = %d", len(calls))
	}
	for i, w := range want {
		c := calls[i]
		if c.method != w.method || c.path != w.path || c.actor != w.actor || c.secret != "internal-secret-value" {
			t.Errorf("call %d = %+v, want %+v", i, c, w)
		}
	}
	if calls[1].body["organization_id"] != "org_local_dev" {
		t.Errorf("project body = %v", calls[1].body)
	}
}

func TestSeedInternalRoutesErrorNeverHasTheSecret(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"forbidden"}`))
	}))
	defer srv.Close()
	_, err := localstack.SeedInternalRoutes{}.Seed(context.Background(), localstack.SeedTarget{
		APIURL: srv.URL, InternalSecret: localstack.NewSecret("internal-secret-value"), HTTP: srv.Client(),
	})
	if err == nil {
		t.Fatal("want an error")
	}
	if strings.Contains(err.Error(), "internal-secret-value") || !strings.Contains(err.Error(), "403") {
		t.Errorf("err = %v", err)
	}
}
