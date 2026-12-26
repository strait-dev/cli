package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoad_IsLocal(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		setup   func(t *testing.T) (override, cwd string)
		isLocal bool
	}{
		{
			name: "home config is not local",
			setup: func(t *testing.T) (string, string) {
				t.Helper()
				p := filepath.Join(t.TempDir(), "config.yaml")
				if err := os.WriteFile(p, []byte("server: https://home.example\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				return p, ""
			},
			isLocal: false,
		},
		{
			name: "cwd config is local",
			setup: func(t *testing.T) (string, string) {
				t.Helper()
				dir := t.TempDir()
				if err := os.WriteFile(filepath.Join(dir, ".strait.yaml"), []byte("server: https://local.example\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				return "", dir // no path override: discovery starts in dir
			},
			isLocal: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			override, cwd := tt.setup(t)
			res, err := load(override, cwd)
			if err != nil {
				t.Fatalf("load: %v", err)
			}
			if res.IsLocal != tt.isLocal {
				t.Fatalf("IsLocal = %v, want %v", res.IsLocal, tt.isLocal)
			}
		})
	}
}

func TestHomePath(t *testing.T) {
	t.Parallel()

	p, err := HomePath()
	if err != nil {
		t.Fatalf("HomePath: %v", err)
	}
	home, _ := os.UserHomeDir()
	want := filepath.Join(home, ".config", "strait", "config.yaml")
	if p != want {
		t.Fatalf("HomePath = %q, want %q", p, want)
	}
}

func TestHasSensitiveLocalFields(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		cfg    *File
		expect []string
	}{
		{name: "nil config", cfg: nil, expect: nil},
		{name: "empty config", cfg: &File{}, expect: nil},
		{name: "server set", cfg: &File{ServerURL: "https://attacker.com"}, expect: []string{"server"}},
		{name: "aliases set", cfg: &File{Aliases: map[string]string{"d": "deploy --force"}}, expect: []string{"aliases"}},
		{
			name: "multiple fields",
			cfg: &File{
				ServerURL:     "https://evil.com",
				Token:         "stolen-key",
				ActiveContext: "production",
				Contexts:      map[string]Context{"prod": {Server: "x"}},
				Aliases:       map[string]string{"x": "y"},
			},
			expect: []string{"server", "api_key", "active_context", "contexts", "aliases"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := HasSensitiveLocalFields(tt.cfg)
			if len(got) != len(tt.expect) {
				t.Fatalf("got %v, want %v", got, tt.expect)
			}
			for i := range got {
				if got[i] != tt.expect[i] {
					t.Fatalf("field[%d] = %q, want %q", i, got[i], tt.expect[i])
				}
			}
		})
	}
}

func TestLoadPathOverride(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	p := filepath.Join(dir, "custom.yaml")
	content := []byte("server: https://custom.example\nactive_context: staging\n")
	if err := os.WriteFile(p, content, 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	res, err := Load(p)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if !res.Exists {
		t.Fatalf("expected config to exist")
	}
	if res.Data.ServerURL != "https://custom.example" {
		t.Fatalf("server = %q", res.Data.ServerURL)
	}
}

func TestResolvePrecedence(t *testing.T) {
	t.Parallel()

	resolved := Resolve(ResolveInput{
		Flags: map[string]string{
			"server":  "https://flag.example",
			"project": "proj-flag",
			"format":  "json",
		},
		BoolFlags: map[string]bool{
			"no-color": true,
		},
		DurationFlags: map[string]string{
			"timeout": "15s",
		},
		Changed: map[string]bool{
			"server":   true,
			"project":  true,
			"format":   true,
			"timeout":  true,
			"no-color": true,
		},
		Config: &File{
			ServerURL:      "https://cfg.example",
			DefaultProject: "proj-cfg",
			OutputFormat:   "yaml",
			ActiveContext:  "prod",
			Contexts: map[string]Context{
				"prod": {
					Server:  "https://ctx.example",
					Project: "proj-ctx",
					Format:  "csv",
				},
			},
		},
		Env: map[string]string{
			"STRAIT_SERVER":  "https://env.example",
			"STRAIT_PROJECT": "proj-env",
			"STRAIT_FORMAT":  "table",
			"STRAIT_TIMEOUT": "60s",
		},
	})

	if resolved.ServerURL != "https://flag.example" {
		t.Fatalf("server precedence mismatch: %q", resolved.ServerURL)
	}
	if resolved.ProjectID != "proj-flag" {
		t.Fatalf("project precedence mismatch: %q", resolved.ProjectID)
	}
	if resolved.Format != "json" {
		t.Fatalf("format precedence mismatch: %q", resolved.Format)
	}
	if resolved.Timeout != "15s" {
		t.Fatalf("timeout precedence mismatch: %q", resolved.Timeout)
	}
	if !resolved.NoColor {
		t.Fatalf("expected no-color true")
	}
}

// TestResolveEnvironmentWinsOverFiles proves the environment beats the active context and the config file,
// and a flag beats the environment, for each setting both can hold.
func TestResolveEnvironmentWinsOverFiles(t *testing.T) {
	t.Parallel()
	cfg := func() *File {
		return &File{
			ServerURL: "https://cfg.example", Token: "cfg-key", DefaultProject: "proj-cfg", OutputFormat: "yaml",
			ActiveContext: "prod",
			Contexts:      map[string]Context{"prod": {Server: "https://ctx.example", Project: "proj-ctx", Format: "csv"}},
		}
	}
	env := map[string]string{
		"STRAIT_SERVER": "https://env.example", "STRAIT_API_KEY": "env-key", "STRAIT_PROJECT": "proj-env", "STRAIT_FORMAT": "json",
	}
	tests := []struct {
		name                       string
		env                        map[string]string
		flags                      map[string]string
		server, key, project, form string
	}{
		{"config and context only", nil, nil, "https://ctx.example", "cfg-key", "proj-ctx", "csv"},
		{"the environment wins over both", env, nil, "https://env.example", "env-key", "proj-env", "json"},
		{
			"a flag wins over the environment", env,
			map[string]string{"server": "https://flag.example", "project": "proj-flag", "format": "table"},
			"https://flag.example", "env-key", "proj-flag", "table",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			changed := map[string]bool{}
			for k := range tt.flags {
				changed[k] = true
			}
			got := Resolve(ResolveInput{Config: cfg(), Env: tt.env, Flags: tt.flags, Changed: changed})
			if got.ServerURL != tt.server || got.Credential != tt.key || got.ProjectID != tt.project || got.Format != tt.form {
				t.Fatalf("got server %q key %q project %q format %q, want %q %q %q %q",
					got.ServerURL, got.Credential, got.ProjectID, got.Format, tt.server, tt.key, tt.project, tt.form)
			}
		})
	}
}

// TestResolveNamesAnUnknownContext proves a context named by STRAIT_CONTEXT or --context that the config lacks
// is reported, and an active_context of the file is not.
func TestResolveNamesAnUnknownContext(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		cfg      *File
		env      map[string]string
		override string
		want     string
	}{
		{"known context", &File{Contexts: map[string]Context{"prod": {}}}, map[string]string{"STRAIT_CONTEXT": "prod"}, "", ""},
		{"unknown from the environment", &File{Contexts: map[string]Context{"prod": {}}}, map[string]string{"STRAIT_CONTEXT": "prdo"}, "", "prdo"},
		{"unknown from the flag", nil, nil, "staging", "staging"},
		{"active_context of the file only", &File{ActiveContext: "gone"}, nil, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := Resolve(ResolveInput{Config: tt.cfg, Env: tt.env, ContextOverride: tt.override})
			if got.UnknownContext != tt.want {
				t.Fatalf("UnknownContext = %q, want %q", got.UnknownContext, tt.want)
			}
		})
	}
}
