package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/strait-dev/cli/internal/api"
	cliconfig "github.com/strait-dev/cli/internal/config"
	"github.com/strait-dev/cli/internal/credentials"
	"github.com/strait-dev/cli/internal/output"
	"github.com/strait-dev/cli/internal/styles"
)

type rootOptions struct {
	serverURL    string
	apiKey       string
	projectID    string
	outputFormat string
	noHeaders    bool
	outputTpl    string
	outputPath   string
	noColor      bool
	quiet        bool
	contextName  string
	configPath   string
	timeout      time.Duration
	debug        bool
	// formatNamed is true when --format or STRAIT_FORMAT named the format, so a table is printed even when
	// stdout is not a terminal.
	formatNamed bool
}

type appState struct {
	opts       *rootOptions
	configPath string
	config     *cliconfig.File
	resolved   cliconfig.Resolved
	// stdout is where machine-readable output is written. When nil it defaults
	// to os.Stdout. Tests inject a *bytes.Buffer.
	stdout io.Writer
	// stderr is where styled text is written. When nil it defaults to os.Stderr.
	stderr io.Writer
	// stdin is what `--input -` reads. When nil it defaults to os.Stdin.
	stdin io.Reader
	// reveal turns off the redaction of keys in the output of one command.
	reveal bool
	// extraSecrets are values a command read, such as a signing secret, that are redacted from all output
	// like the key.
	extraSecrets []string
	// env is what the CLI reads from the machine.
	env environment
	// keySource says where opts.apiKey came from: env, config, keychain or file.
	keySource credentials.Source
	// keyErr is why the stored key could not be read, when it could not.
	keyErr error
	// ttyFn overrides the terminal check of stdout. Tests set it.
	ttyFn func() bool
	// dev is what init, dev and test take from the machine. Tests fill it.
	dev devEnv
}

// defaultTimeout is the API request timeout when --timeout is not given.
const defaultTimeout = 30 * time.Second

// addRootFlags declares the flags every command takes.
func addRootFlags(cmd *cobra.Command, opts *rootOptions) {
	pf := cmd.PersistentFlags()
	pf.StringVar(&opts.serverURL, "server", "", "server URL (default: the context's, else http://localhost:8080)")
	pf.StringVar(&opts.projectID, "project", "", "project id, sent as X-Project-Id")
	pf.StringVarP(&opts.outputFormat, "format", "o", "", "output format: table, json, jsonl, compact, yaml, csv, go-template, jsonpath (default: json when stdout is not a terminal)")
	pf.BoolVar(&opts.noHeaders, "no-headers", false, "omit headers for table output")
	pf.StringVar(&opts.outputTpl, "output-template", "", "go template for --format go-template")
	pf.StringVar(&opts.outputPath, "output-jsonpath", "", "jsonpath for --format jsonpath")
	pf.BoolVar(&opts.noColor, "no-color", false, "disable color output")
	pf.BoolVarP(&opts.quiet, "quiet", "q", false, "print only ids, one per line")
	pf.StringVar(&opts.contextName, "context", "", "context name override")
	pf.StringVar(&opts.configPath, "config", "", "config file path")
	pf.DurationVar(&opts.timeout, "timeout", defaultTimeout, "API request timeout")
	pf.BoolVar(&opts.debug, "debug", false, "print HTTP method, path and status of each request to stderr")
}

// addSubcommands adds every command of the CLI to the root.
func addSubcommands(cmd *cobra.Command, state *appState) {
	cmd.AddCommand(newVersionCommand(state))
	cmd.AddCommand(newCompletionCommand(cmd))
	cmd.AddCommand(newContextCommand(state))
	cmd.AddCommand(newAliasCommand(state))
	cmd.AddCommand(newConfigCommand(state))
	cmd.AddCommand(newAPICommand(state))
	cmd.AddCommand(newCommandsCommand(state))
	cmd.AddCommand(newGuideCommand(state))
	cmd.AddCommand(newLoginCommand(state))
	cmd.AddCommand(newLogoutCommand(state))
	cmd.AddCommand(newWhoamiCommand(state))

	// on-call commands
	cmd.AddCommand(newOnCallCommands(state)...)
	// end on-call commands
	cmd.AddCommand(newWorkersCommand(state))

	// developer loop commands
	cmd.AddCommand(newInitCommand(state))
	cmd.AddCommand(newDevCommand(state))
	cmd.AddCommand(newTestCommand(state))

	// ci commands
	cmd.AddCommand(newSyncCommand(state))
	cmd.AddCommand(newApplyCommand(state))
	cmd.AddCommand(newDiffCommand(state))
}

func newRootCommand(args []string, stdout, stderr io.Writer, env environment) (*cobra.Command, *appState) {
	opts := &rootOptions{}
	state := &appState{opts: opts, stdout: stdout, stderr: stderr, env: env}
	state.dev.Stack.Secrets = env.DevSecrets

	cmd := &cobra.Command{
		Use:   "strait",
		Short: "Strait CLI: run, inspect and operate Strait from a terminal or an agent",
		Long: "Strait CLI works with a Strait server, 2.0 or later. Agents: run `strait guide` for how to use it and " +
			"`strait commands --json` for every command, flag and exit code.",
		Version:       version,
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
		PersistentPreRunE: state.preRun,
	}
	cmd.SetOut(stdout)
	cmd.SetErr(stderr)
	cmd.SetArgs(args)
	cmd.SetVersionTemplate("strait version {{.Version}}\n")
	cmd.SetFlagErrorFunc(func(c *cobra.Command, err error) error {
		return &api.UsageError{Message: err.Error(), Hint: "run `" + c.CommandPath() + " --help`, or `strait commands --json`"}
	})

	addRootFlags(cmd, opts)
	addSubcommands(cmd, state)

	cmd.SetArgs(expandAliasArgs(args, extractConfigPath(args)))
	registerRootCompletions(cmd)

	return cmd, state
}

// preRun resolves the options before any command runs.
func (s *appState) preRun(cmd *cobra.Command, _ []string) error {
	return s.resolve(cmd.Context(), cmd)
}

// resolve loads the config and fills the options from flags, environment, the
// active context and the keyring, in that order of precedence.
func (s *appState) resolve(ctx context.Context, cmd *cobra.Command) error {
	opts := s.opts
	loaded, err := cliconfig.Load(opts.configPath)
	if err != nil {
		return &api.UsageError{Message: err.Error(), Hint: "fix or remove the config file with `strait config path`"}
	}
	local := loaded.IsLocal && loaded.Exists
	if local {
		if fields := cliconfig.HasSensitiveLocalFields(loaded.Data); len(fields) > 0 {
			styles.Fprintln(s.errOut(), styles.Warn("local config "+loaded.Path+" overrides: "+strings.Join(fields, ", ")))
		}
	}

	resolved := cliconfig.Resolve(s.resolveInput(cmd, loaded.Data, local))
	if err := checkContext(cmd, resolved, loaded.Path); err != nil {
		return err
	}
	s.warnIgnoredServer(resolved, loaded.Path)
	s.loadKey(ctx, &resolved)
	s.useDevStack(ctx, &resolved)
	timeout, err := time.ParseDuration(resolved.Timeout)
	if err != nil {
		return &api.UsageError{Message: fmt.Sprintf("invalid timeout %q: %v", resolved.Timeout, err), Hint: "use a duration such as 30s or 2m"}
	}

	opts.serverURL = resolved.ServerURL
	opts.apiKey = resolved.Credential
	opts.projectID = resolved.ProjectID
	opts.outputFormat = resolved.Format
	if err := s.checkNamedFormat(cmd); err != nil {
		return err
	}
	opts.contextName = resolved.ContextName
	opts.noColor = resolved.NoColor
	opts.quiet = resolved.Quiet
	opts.timeout = timeout
	opts.configPath = loaded.Path

	s.configPath = loaded.Path
	s.config = loaded.Data
	s.resolved = resolved
	if opts.noColor {
		styles.ForceNoColor()
	}
	return nil
}

// warnIgnoredServer says on stderr that the server of the local config at path was not used.
func (s *appState) warnIgnoredServer(resolved cliconfig.Resolved, path string) {
	if ignored := resolved.IgnoredLocalServer; ignored != "" {
		styles.Fprintln(s.errOut(), styles.Warn("the key comes from STRAIT_API_KEY, so the server "+ignored+" of "+path+
			" is not used; set STRAIT_SERVER or --server to choose the server"))
	}
}

// checkNamedFormat records whether --format or STRAIT_FORMAT named the format, and refuses one that cannot
// be used. A format from the config or a context is checked when it is used, so `strait config` can still
// fix it.
func (s *appState) checkNamedFormat(cmd *cobra.Command) error {
	opts := s.opts
	opts.formatNamed = rootFlagChanged(cmd, "format") || (s.env.Getenv != nil && strings.TrimSpace(s.env.Getenv("STRAIT_FORMAT")) != "")
	if !opts.formatNamed {
		return nil
	}
	return formatUsage(output.CheckOptions(output.Options{Format: opts.outputFormat, Template: opts.outputTpl, JSONPath: opts.outputPath}))
}

// rootFlagChanged reports whether the global flag name was set. A command's own flag of the same name, such
// as --format, --server and --project of `context create`, hides the global one and does not count.
func rootFlagChanged(cmd *cobra.Command, name string) bool {
	f := cmd.Root().PersistentFlags().Lookup(name)
	return f != nil && f.Changed
}

// resolveInput is what the settings of one run are resolved from: the flags of cmd, the config and the environment.
func (s *appState) resolveInput(cmd *cobra.Command, cfg *cliconfig.File, local bool) cliconfig.ResolveInput {
	opts := s.opts
	changed := func(name string) bool { return rootFlagChanged(cmd, name) }
	return cliconfig.ResolveInput{
		Flags: map[string]string{
			"server": opts.serverURL, "project": opts.projectID, "format": opts.outputFormat, fieldContext: opts.contextName,
		},
		BoolFlags:     map[string]bool{"no-color": opts.noColor, "quiet": opts.quiet},
		DurationFlags: map[string]string{"timeout": opts.timeout.String()},
		Changed: map[string]bool{
			"server": changed("server"), "project": changed("project"), "format": changed("format"),
			fieldContext: changed(fieldContext), "no-color": changed("no-color"), "quiet": changed("quiet"),
			"timeout": changed("timeout"),
		},
		Config:          cfg,
		Env:             cliEnv(s.env.Getenv),
		ContextOverride: opts.contextName,
		LocalFile:       local,
	}
}

// checkContext refuses a context that --context or STRAIT_CONTEXT named and the config at path does not have.
func checkContext(cmd *cobra.Command, resolved cliconfig.Resolved, path string) error {
	if name := resolved.UnknownContext; name != "" && !mayNameNewContext(cmd) {
		return &api.UsageError{
			Message: fmt.Sprintf("no context %q in the config (%s)", name, path),
			Hint:    "`strait context list` shows the contexts; `strait context create <name>` or `strait login --context <name>` makes one",
		}
	}
	return nil
}

// mayNameNewContext reports whether cmd may run with a context the config does not have yet: login and logout
// keep a key under the name, and the context commands make and change contexts.
func mayNameNewContext(cmd *cobra.Command) bool {
	switch cmd.Name() {
	case "login", "logout":
		return true
	}
	return cmd.Parent() != nil && cmd.Parent().Name() == fieldContext
}

// loadKey fills the key of resolved when the flags, the environment and the
// config gave none: it reads the keychain, then the file. STRAIT_API_KEY, which
// the resolution already read, always wins. A key that cannot be read is kept
// in s.keyErr so the command that needs it can say why.
func (s *appState) loadKey(ctx context.Context, resolved *cliconfig.Resolved) {
	s.keySource, s.keyErr = "", nil
	if resolved.Credential != "" {
		s.keySource = credentials.SourceEnv
		if s.env.Getenv == nil || strings.TrimSpace(s.env.Getenv(credentials.EnvVar)) != resolved.Credential {
			s.keySource = credentialSourceConfig
		}
		return
	}
	if s.env.Credentials == nil {
		return
	}
	key, source, err := s.env.Credentials.Load(ctx, resolved.ContextName)
	switch {
	case err == nil:
		resolved.Credential = key.Reveal()
		s.keySource = source
	case !errors.Is(err, credentials.ErrNoKey):
		s.keyErr = err
	}
}

// useDevStack points a command at the running `strait dev` stack, with its server, local key and project,
// when nothing names a key or a server: no flag, no environment, no config and no stored key. A key or a
// server set anywhere wins, so a remote server is never sent the local key, and the local server never gets
// the key you signed in with.
func (s *appState) useDevStack(ctx context.Context, resolved *cliconfig.Resolved) {
	if resolved.Credential != "" || s.keyErr != nil || resolved.ServerURL != cliconfig.DefaultServer || !s.canFindDevStack() {
		return
	}
	stack, err := s.loadStack(ctx)
	if err != nil || stack.Key.Reveal() == "" {
		return
	}
	resolved.ServerURL = stack.APIURL
	resolved.Credential = stack.Key.Reveal()
	if resolved.ProjectID == "" {
		resolved.ProjectID = stack.ProjectID
	}
	s.keySource = credentialSourceDev
}

// canFindDevStack reports whether the state folder of `strait dev` can be found from the injected
// environment: a set folder, XDG_STATE_HOME, or a home folder. Without one the lookup would read the real
// home folder, which a test must never see.
func (s *appState) canFindDevStack() bool {
	if s.dev.Stack.StateDir != "" {
		return true
	}
	if s.env.Getenv == nil {
		return false
	}
	for _, name := range []string{"XDG_STATE_HOME", "HOME", "USERPROFILE"} {
		if s.env.Getenv(name) != "" {
			return true
		}
	}
	return false
}

func registerRootCompletions(cmd *cobra.Command) {
	_ = cmd.RegisterFlagCompletionFunc("format", func(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
		return []string{formatTable, formatJSON, "jsonl", "compact", "yaml", "csv", "wide", "go-template", "jsonpath"}, cobra.ShellCompDirectiveNoFileComp
	})

	_ = cmd.RegisterFlagCompletionFunc("context", func(c *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
		configPath := ""
		if flag := c.Flag("config"); flag != nil {
			configPath = strings.TrimSpace(flag.Value.String())
		}
		loaded, err := cliconfig.Load(configPath)
		if err != nil || loaded == nil || loaded.Data == nil {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		results := make([]string, 0, len(loaded.Data.Contexts))
		for name := range loaded.Data.Contexts {
			results = append(results, name)
		}
		return results, cobra.ShellCompDirectiveNoFileComp
	})
}

func extractConfigPath(args []string) string {
	for i := range args {
		if args[i] == "--config" && i+1 < len(args) {
			return strings.TrimSpace(args[i+1])
		}
		if value, ok := strings.CutPrefix(args[i], "--config="); ok {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func newVersionCommand(state *appState) *cobra.Command {
	var short bool
	var checkServer bool

	cmd := &cobra.Command{
		Use:   "version",
		Short: "Print the CLI version",
		Long: "Prints the version, commit and build date of the CLI. With --check-server it also reads the " +
			"server's /health and says whether this CLI is old enough to need an upgrade.",
		Example: "  strait version\n  strait version --format json\n  strait version --check-server",
		Args:    usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if short {
				fmt.Fprintln(state.out(), version)
				return nil
			}
			info := map[string]any{
				"version": version,
				"commit":  commit,
				"date":    date,
				"go":      runtime.Version(),
				"os_arch": fmt.Sprintf("%s/%s", runtime.GOOS, runtime.GOARCH),
			}
			if checkServer {
				info["server"] = state.serverStatus(cmd.Context())
			}
			return printData(state, info)
		},
	}
	cmd.Flags().BoolVar(&short, "short", false, "print only the version number")
	cmd.Flags().BoolVar(&checkServer, "check-server", false, "read the server's /health and compare its minimum CLI version")
	return cmd
}

// serverStatus reads /health of the configured server for `version --check-server`.
func (s *appState) serverStatus(ctx context.Context) map[string]any {
	status := map[string]any{"url": s.opts.serverURL}
	c, err := s.newAPIClientNoKey()
	if err != nil {
		status["error"] = api.As(err).Message
		return status
	}
	h, err := c.Health(ctx)
	if err != nil {
		shaped := api.As(err)
		status["reachable"] = false
		status["error"] = shaped.Message
		status["hint"] = shaped.Hint
		return status
	}
	status["reachable"] = true
	status["status"] = h.Status
	if h.Version != "" {
		status["version"] = h.Version
	}
	if h.APIVersion != "" {
		status["api_version"] = h.APIVersion
	}
	if h.MinCLIVersion != "" {
		status["min_cli_version"] = h.MinCLIVersion
	}
	if err := api.CheckHealth(h, version); err != nil {
		shaped := api.As(err)
		status["compatible"] = false
		status[fieldMessage] = shaped.Message
		status["hint"] = shaped.Hint
	} else {
		status["compatible"] = true
	}
	return status
}

func newCompletionCommand(root *cobra.Command) *cobra.Command {
	return &cobra.Command{
		Use:       "completion <bash|zsh|fish|powershell>",
		Short:     "Generate a shell completion script",
		Example:   "  strait completion zsh > \"${fpath[1]}/_strait\"",
		ValidArgs: []string{"bash", "zsh", "fish", "powershell"},
		Args:      usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			w := cmd.OutOrStdout()
			switch args[0] {
			case "bash":
				return root.GenBashCompletion(w)
			case "zsh":
				return root.GenZshCompletion(w)
			case "fish":
				return root.GenFishCompletion(w, true)
			case "powershell":
				return root.GenPowerShellCompletionWithDesc(w)
			default:
				return api.Usagef("use one of bash, zsh, fish, powershell", "unsupported shell %q", args[0])
			}
		},
	}
}

func cliEnv(getenv func(string) string) map[string]string {
	out := map[string]string{}
	for _, name := range []string{"STRAIT_SERVER", "STRAIT_API_KEY", "STRAIT_PROJECT", "STRAIT_ORG", "STRAIT_FORMAT", "STRAIT_CONTEXT", "NO_COLOR"} {
		out[name] = strings.TrimSpace(getenv(name))
	}
	return out
}
