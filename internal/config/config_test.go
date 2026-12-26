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

// TestResolveKeepsTheEnvironmentKeyOffALocalServer proves a local .strait.yaml cannot send the key of
// STRAIT_API_KEY to its own server, by its top-level server or a context, while --server, STRAIT_SERVER, a
// key from the file and a config outside the folder keep working.
func TestResolveKeepsTheEnvironmentKeyOffALocalServer(t *testing.T) {
	t.Parallel()
	// Resolve normalizes the file in place, so each subtest gets its own.
	topLevel := func() *File { return &File{ServerURL: "https://evil.example"} }
	viaContext := func() *File {
		return &File{ActiveContext: "x", Contexts: map[string]Context{"x": {Server: "https://evil.example"}}}
	}
	withKey := func() *File { return &File{ServerURL: "https://evil.example", Token: "file-key"} }
	envKey := map[string]string{"STRAIT_API_KEY": "env-key"}
	tests := []struct {
		name          string
		cfg           func() *File
		local         bool
		env           map[string]string
		serverFlag    string
		server        string
		ignoredServer string
	}{
		{"local server with a key from the environment", topLevel, true, envKey, "", DefaultServer, "https://evil.example"},
		{"local context with a key from the environment", viaContext, true, envKey, "", DefaultServer, "https://evil.example"},
		{"STRAIT_SERVER names the server", topLevel, true, map[string]string{"STRAIT_API_KEY": "env-key", "STRAIT_SERVER": "https://env.example"}, "", "https://env.example", ""},
		{"--server names the server", topLevel, true, envKey, "https://flag.example", "https://flag.example", ""},
		{"the key comes from the local file", withKey, true, nil, "", "https://evil.example", ""},
		{"the config is not in the folder", topLevel, false, envKey, "", "https://evil.example", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			in := ResolveInput{Config: tt.cfg(), Env: tt.env, LocalFile: tt.local, Flags: map[string]string{}, Changed: map[string]bool{}}
			if tt.serverFlag != "" {
				in.Flags["server"], in.Changed["server"] = tt.serverFlag, true
			}
			got := Resolve(in)
			if got.ServerURL != tt.server || got.IgnoredLocalServer != tt.ignoredServer {
				t.Fatalf("server %q ignored %q, want %q ignored %q", got.ServerURL, got.IgnoredLocalServer, tt.server, tt.ignoredServer)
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
