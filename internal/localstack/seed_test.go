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
	"sync/atomic"
	"testing"

	"github.com/strait-dev/cli/internal/localstack"
)

const seedTestKey = "strait_abcdefghijklmnop1234"

func TestSeedCommandParsesOutput(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, out string
		wantErr   bool
	}{
		{"the contract", `{"project_id":"proj_9","api_key":"` + seedTestKey + `"}`, false},
		{"trailing newline and an extra field", `{"organization_id":"org_1","project_id":"proj_9","api_key":"` + seedTestKey + `"}` + "\n", false},
		{"key under another name", `{"key":"` + seedTestKey + `","project_id":"proj_9"}`, true},
		{"no project id", `{"api_key":"` + seedTestKey + `"}`, true},
		{"not a strait key", `{"project_id":"proj_9","api_key":"sk_other"}`, true},
		{"empty key", `{"project_id":"proj_9","api_key":"strait_"}`, true},
		{"text with a key", "Created project.\nAPI key: " + seedTestKey + "\n", true},
		{"output after the object", `{"project_id":"proj_9","api_key":"` + seedTestKey + `"}` + "\ndone\n", true},
		{"two objects", `{"project_id":"a","api_key":"` + seedTestKey + `"}{"project_id":"b","api_key":"` + seedTestKey + `"}`, true},
		{"empty", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := &fakeRunner{answer: func(localstack.Command) ([]byte, error) { return []byte(tt.out), nil }}
			seed, err := localstack.SeedCommand{}.Seed(t.Context(), localstack.SeedTarget{Server: "t1-server", Runner: r})
			if got := strings.Join(r.calls[0].Args, " "); got != "exec t1-server strait seed-dev" {
				t.Errorf("args = %q", got)
			}
			if tt.wantErr {
				if localstack.CodeOf(err) != localstack.CodeSeedFailed || localstack.HintOf(err) == "" {
					t.Fatalf("err = %v, want %s with a hint", err, localstack.CodeSeedFailed)
				}
				if strings.Contains(err.Error(), seedTestKey) {
					t.Errorf("the error shows the key: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if seed.Key.Reveal() != seedTestKey || seed.ProjectID != "proj_9" {
				t.Errorf("seed = %v %q", seed, seed.ProjectID)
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

func TestSeedCommandMissingIsUnsupported(t *testing.T) {
	t.Parallel()
	for name, ce := range map[string]*localstack.CommandError{
		"cobra":         {Subcommand: "exec", ExitCode: 1, Stderr: `Error: unknown command "seed-dev" for "strait"`},
		"subcommand":    {Subcommand: "exec", ExitCode: 2, Stderr: "strait: unknown subcommand seed-dev"},
		"not found":     {Subcommand: "exec", ExitCode: 127, Stderr: ""},
		"no executable": {Subcommand: "exec", ExitCode: 126, Stderr: ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := &fakeRunner{answer: func(localstack.Command) ([]byte, error) { return nil, ce }}
			_, err := localstack.SeedCommand{}.Seed(t.Context(), localstack.SeedTarget{Server: "s", Runner: r})
			if !errors.Is(err, localstack.ErrSeedUnsupported) {
				t.Errorf("err = %v, want ErrSeedUnsupported", err)
			}
		})
	}
}

// The default seeder runs `strait seed-dev` first and uses the internal routes only for an image without it.
func TestDefaultSeederRunsSeedDevFirst(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		answer     func(localstack.Command) ([]byte, error)
		wantProj   string
		wantRoutes bool
	}{
		{
			name: "an image with seed-dev",
			answer: func(localstack.Command) ([]byte, error) {
				return []byte(`{"organization_id":"org_1","project_id":"prj_7","api_key":"` + seedTestKey + `"}`), nil
			},
			wantProj: "prj_7",
		},
		{
			name: "an older image without it",
			answer: func(localstack.Command) ([]byte, error) {
				return nil, &localstack.CommandError{Subcommand: "exec", ExitCode: 1, Stderr: `Error: unknown command "seed-dev" for "strait"`}
			},
			wantProj: "prj_42", wantRoutes: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var routeCalls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				routeCalls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == http.MethodPut:
					_, _ = w.Write([]byte(`{}`))
				case r.URL.Path == "/v2/projects":
					w.WriteHeader(http.StatusCreated)
					_, _ = w.Write([]byte(`{"id":"prj_42"}`))
				default:
					w.WriteHeader(http.StatusCreated)
					_, _ = w.Write([]byte(`{"key":"` + seedTestKey + `"}`))
				}
			}))
			defer srv.Close()
			r := &fakeRunner{answer: tt.answer}
			seed, err := localstack.DefaultSeeder().Seed(t.Context(), localstack.SeedTarget{
				APIURL: srv.URL, InternalSecret: localstack.NewSecret("s"), HTTP: srv.Client(), Server: "srv", Runner: r,
			})
			if err != nil || seed.ProjectID != tt.wantProj {
				t.Fatalf("seed = %+v, %v, want project %s", seed, err, tt.wantProj)
			}
			if len(r.calls) != 1 || strings.Join(r.calls[0].Args, " ") != "exec srv strait seed-dev" {
				t.Errorf("docker calls = %+v, want one seed-dev", r.calls)
			}
			if got := routeCalls.Load() > 0; got != tt.wantRoutes {
				t.Errorf("internal routes called = %v, want %v", got, tt.wantRoutes)
			}
		})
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
