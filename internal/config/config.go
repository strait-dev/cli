// Package config reads and writes the YAML config file of the CLI, and merges its settings with the
// environment and the flags of one run into a Resolved.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// DefaultServer is the server when nothing names one.
const DefaultServer = "http://localhost:8080"

const (
	localConfigName = ".strait.yaml"
	serviceDirName  = "strait"
	configFileName  = "config.yaml"

	defaultServer  = DefaultServer
	defaultTimeout = "30s"

	dirMode  = 0o700
	fileMode = 0o600
)

// Context is a named server, project and organization a user switches between.
type Context struct {
	Server  string `yaml:"server,omitempty"`
	Project string `yaml:"project,omitempty"`
	Org     string `yaml:"org,omitempty"`
	Format  string `yaml:"format,omitempty"`
}

// File is the content of a config file, `.strait.yaml` or the one under the home directory.
type File struct {
	ServerURL      string              `yaml:"server,omitempty"`
	Token          string              `yaml:"api_key,omitempty"`
	DefaultProject string              `yaml:"project,omitempty"`
	DefaultOrg     string              `yaml:"org,omitempty"`
	OutputFormat   string              `yaml:"format,omitempty"`
	Aliases        map[string]string   `yaml:"aliases,omitempty"`
	Secrets        map[string][]string `yaml:"secrets,omitempty"`
	ActiveContext  string              `yaml:"active_context,omitempty"`
	Contexts       map[string]Context  `yaml:"contexts,omitempty"`
}

// LoadResult is a config file as Load found it.
type LoadResult struct {
	Path    string
	Exists  bool
	IsLocal bool
	Data    *File
}

// ResolveInput is every source of a setting that Resolve merges: flags, the environment and the config file.
type ResolveInput struct {
	Flags           map[string]string
	BoolFlags       map[string]bool
	DurationFlags   map[string]string
	Changed         map[string]bool
	Config          *File
	Env             map[string]string
	ContextOverride string
	// LocalFile is true when Config is the .strait.yaml of the working directory, which anyone who can
	// write to the folder controls.
	LocalFile bool
}

// Resolved is the settings of one run, after the flags, the environment and the config file are merged.
type Resolved struct {
	ServerURL   string
	Credential  string
	ProjectID   string
	OrgID       string
	Format      string
	ContextName string
	NoColor     bool
	Quiet       bool
	Verbose     bool
	Timeout     string
	ConfigPath  string
	// UnknownContext is a context that --context or STRAIT_CONTEXT named and the config does not have.
	UnknownContext string
	// IgnoredLocalServer is the server a local .strait.yaml named and the run did not use, because the key
	// came from STRAIT_API_KEY.
	IgnoredLocalServer string
}

// Load reads the config file: pathOverride when it is set, else `.strait.yaml`
// of the working directory, else the one under the home directory. A file that
// does not exist is no error: the result is a default config with Exists false.
func Load(pathOverride string) (*LoadResult, error) {
	cwd := ""
	if pathOverride == "" {
		var err error
		cwd, err = os.Getwd()
		if err != nil {
			return nil, fmt.Errorf("get working directory: %w", err)
		}
	}
	return load(pathOverride, cwd)
}

// load is Load with the working directory given, so a test needs not change it.
func load(pathOverride, cwd string) (*LoadResult, error) {
	paths, err := candidatePaths(pathOverride, cwd)
	if err != nil {
		return nil, err
	}

	localPath := ""
	if pathOverride == "" {
		localPath = filepath.Join(cwd, localConfigName)
	}

	for _, p := range paths {
		cfg, found, err := readFile(p)
		if err != nil {
			return nil, err
		}
		if !found {
			continue
		}
		return &LoadResult{Path: p, Exists: true, IsLocal: samePath(p, localPath), Data: cfg}, nil
	}

	defaultPath := paths[len(paths)-1]
	return &LoadResult{Path: defaultPath, Exists: false, Data: newDefault()}, nil
}

// readFile parses the config file at p. It reports found false when p does not exist.
func readFile(p string) (cfg *File, found bool, err error) {
	st, err := os.Stat(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("stat config %q: %w", p, err)
	}
	if st.IsDir() {
		return nil, false, fmt.Errorf("config path %q is a directory", p)
	}

	content, err := os.ReadFile(p)
	if err != nil {
		return nil, false, fmt.Errorf("read config %q: %w", p, err)
	}

	cfg = &File{}
	if len(content) > 0 {
		if err := yaml.Unmarshal(content, cfg); err != nil {
			return nil, false, fmt.Errorf("parse config %q: %w", p, err)
		}
	}
	normalize(cfg)
	return cfg, true, nil
}

// samePath reports whether a and b are the same file once symbolic links are followed.
// An empty b is no path.
func samePath(a, b string) bool {
	if b == "" {
		return false
	}
	resolvedA, errA := filepath.EvalSymlinks(a)
	resolvedB, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && resolvedA == resolvedB
}

// Save writes cfg to path, creating its directory, readable by the user only.
func Save(path string, cfg *File) error {
	normalize(cfg)
	if err := os.MkdirAll(filepath.Dir(path), dirMode); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}

	encoded, err := yaml.Marshal(cfg) //nolint:gosec // G117: File round-trips an api_key a user set by hand; the file is written 0600
	if err != nil {
		return fmt.Errorf("encode config: %w", err)
	}

	if writeErr := os.WriteFile(path, encoded, fileMode); writeErr != nil {
		return fmt.Errorf("write config file: %w", writeErr)
	}

	return nil
}

// Resolve merges the settings of one run. A later source wins over an earlier
// one: the config file, then the active context, then the environment, then the
// flags the user set. The environment wins over every file, so a config file in
// the working folder cannot point a command that has STRAIT_SERVER or
// STRAIT_API_KEY set at another server or key.
func Resolve(input ResolveInput) Resolved {
	cfg := input.Config
	if cfg == nil {
		cfg = newDefault()
	}
	normalize(cfg)

	active, named := cfg.ActiveContext, false
	if envContext := strings.TrimSpace(input.Env["STRAIT_CONTEXT"]); envContext != "" {
		active, named = envContext, true
	}
	if input.ContextOverride != "" {
		active, named = input.ContextOverride, true
	}

	resolved := Resolved{
		ContextName: active,
		NoColor:     input.BoolFlags["no-color"],
		Quiet:       input.BoolFlags["quiet"],
		Verbose:     input.BoolFlags["verbose"],
		Timeout:     strings.TrimSpace(input.DurationFlags["timeout"]),
	}

	applyFile(&resolved, cfg)
	if ctx, ok := cfg.Contexts[active]; ok {
		applyContext(&resolved, ctx)
	} else if named {
		resolved.UnknownContext = active
	}
	applyEnv(&resolved, input.Env)
	applyFlags(&resolved, input)
	keepEnvKeyHome(&resolved, input)

	if resolved.ServerURL == "" {
		resolved.ServerURL = defaultServer
	}
	// An empty format stays empty: the output is a table on a terminal and JSON anywhere else.
	if resolved.Timeout == "" {
		resolved.Timeout = defaultTimeout
	}

	return resolved
}

// keepEnvKeyHome drops a server that only a local .strait.yaml named when the key comes from STRAIT_API_KEY,
// so a folder cannot send the key of the environment to a server of its choosing. --server and
// STRAIT_SERVER still name any server.
func keepEnvKeyHome(resolved *Resolved, input ResolveInput) {
	keyFromEnv := strings.TrimSpace(input.Env["STRAIT_API_KEY"]) != ""
	serverNamed := input.Changed["server"] || strings.TrimSpace(input.Env["STRAIT_SERVER"]) != ""
	if !input.LocalFile || !keyFromEnv || serverNamed || resolved.ServerURL == "" || resolved.ServerURL == defaultServer {
		return
	}
	resolved.IgnoredLocalServer = resolved.ServerURL
	resolved.ServerURL = ""
}

// applyFile sets what the config file sets.
func applyFile(resolved *Resolved, cfg *File) {
	setIf(&resolved.ServerURL, cfg.ServerURL)
	setIf(&resolved.Credential, cfg.Token)
	setIf(&resolved.ProjectID, cfg.DefaultProject)
	setIf(&resolved.OrgID, cfg.DefaultOrg)
	setIf(&resolved.Format, cfg.OutputFormat)
}

// applyEnv lets the environment override the config file and the active context.
func applyEnv(resolved *Resolved, env map[string]string) {
	setIf(&resolved.ServerURL, strings.TrimSpace(env["STRAIT_SERVER"]))
	setIf(&resolved.Credential, strings.TrimSpace(env["STRAIT_API_KEY"]))
	setIf(&resolved.ProjectID, strings.TrimSpace(env["STRAIT_PROJECT"]))
	setIf(&resolved.OrgID, strings.TrimSpace(env["STRAIT_ORG"]))
	setIf(&resolved.Format, strings.TrimSpace(env["STRAIT_FORMAT"]))
	if strings.TrimSpace(env["NO_COLOR"]) != "" {
		resolved.NoColor = true
	}
}

// applyContext lets the active context override the config file.
func applyContext(resolved *Resolved, ctx Context) {
	setIf(&resolved.ServerURL, ctx.Server)
	setIf(&resolved.ProjectID, ctx.Project)
	setIf(&resolved.OrgID, ctx.Org)
	setIf(&resolved.Format, ctx.Format)
}

// applyFlags lets every flag the user set override the rest.
func applyFlags(resolved *Resolved, input ResolveInput) {
	setFlag := func(dst *string, name string) {
		if input.Changed[name] {
			*dst = strings.TrimSpace(input.Flags[name])
		}
	}
	setFlag(&resolved.ServerURL, "server")
	setFlag(&resolved.Credential, "api-key")
	setFlag(&resolved.ProjectID, "project")
	setFlag(&resolved.Format, "format")
	setFlag(&resolved.ContextName, "context")
	if input.Changed["no-color"] {
		resolved.NoColor = input.BoolFlags["no-color"]
	}
	if input.Changed["quiet"] {
		resolved.Quiet = input.BoolFlags["quiet"]
	}
	if input.Changed["verbose"] {
		resolved.Verbose = input.BoolFlags["verbose"]
	}
	if input.Changed["timeout"] {
		resolved.Timeout = input.DurationFlags["timeout"]
	}
}

// setIf sets *dst to value when value is not empty.
func setIf(dst *string, value string) {
	if value != "" {
		*dst = value
	}
}

func candidatePaths(pathOverride, cwd string) ([]string, error) {
	if pathOverride != "" {
		return []string{pathOverride}, nil
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("get user home: %w", err)
	}

	return []string{
		filepath.Join(cwd, localConfigName),
		filepath.Join(home, ".config", serviceDirName, configFileName),
	}, nil
}

func normalize(cfg *File) {
	if cfg == nil {
		return
	}
	if cfg.Aliases == nil {
		cfg.Aliases = map[string]string{}
	}
	if cfg.Secrets == nil {
		cfg.Secrets = map[string][]string{}
	}
	if cfg.Contexts == nil {
		cfg.Contexts = map[string]Context{}
	}
}

func newDefault() *File {
	return &File{
		Aliases:  map[string]string{},
		Secrets:  map[string][]string{},
		Contexts: map[string]Context{},
	}
}

// HomePath returns the path to the user's home config file only.
func HomePath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("get user home: %w", err)
	}
	return filepath.Join(home, ".config", serviceDirName, configFileName), nil
}

// HasSensitiveLocalFields returns field names that are set in cfg among
// security-sensitive fields: server, api_key, active_context, contexts, aliases.
func HasSensitiveLocalFields(cfg *File) []string {
	if cfg == nil {
		return nil
	}
	var fields []string
	if cfg.ServerURL != "" {
		fields = append(fields, "server")
	}
	if cfg.Token != "" {
		fields = append(fields, "api_key")
	}
	if cfg.ActiveContext != "" {
		fields = append(fields, "active_context")
	}
	if len(cfg.Contexts) > 0 {
		fields = append(fields, "contexts")
	}
	if len(cfg.Aliases) > 0 {
		fields = append(fields, "aliases")
	}
	return fields
}
