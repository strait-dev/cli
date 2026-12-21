package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/strait-dev/cli/internal/api"
	"github.com/strait-dev/cli/internal/cmdinfo"
	cliconfig "github.com/strait-dev/cli/internal/config"
)

// out returns the writer for machine-readable output.
func (s *appState) out() io.Writer {
	if s.stdout == nil {
		return os.Stdout // printdata-ok: this method is the official accessor for stdout
	}
	return s.stdout
}

// errOut returns the writer for styled text and diagnostics.
func (s *appState) errOut() io.Writer {
	if s.stderr == nil {
		return os.Stderr
	}
	return s.stderr
}

// in returns the reader for `--input -`.
func (s *appState) in() io.Reader {
	if s.stdin == nil {
		return os.Stdin
	}
	return s.stdin
}

// stdoutIsTTY reports whether machine output goes to a terminal.
func (s *appState) stdoutIsTTY() bool {
	if s.ttyFn != nil {
		return s.ttyFn()
	}
	f, ok := s.out().(*os.File)
	if !ok {
		return false
	}
	return fileIsTerminal(f)
}

func stdinIsTerminal() bool {
	return term.IsTerminal(int(os.Stdin.Fd()))
}

func fileIsTerminal(f *os.File) bool {
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

// secrets are the exact values the output must never print.
func (s *appState) secrets() []string {
	out := slices.Clone(s.extraSecrets)
	if s.opts != nil && s.opts.apiKey != "" {
		out = append(out, s.opts.apiKey)
	}
	return out
}

// isTTYRich reports whether styled text may be used: stdout is a terminal and
// no machine format was asked for.
func isTTYRich(state *appState) bool {
	if !state.stdoutIsTTY() {
		return false
	}
	f := state.opts.outputFormat
	return f == "" || f == formatTable
}

// usageArgs makes an argument check of cobra answer with a usage error, which
// exits 3 with a hint, instead of a bare error.
func usageArgs(check cobra.PositionalArgs) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if err := check(cmd, args); err != nil {
			return &api.UsageError{Message: err.Error(), Hint: "run `" + cmd.CommandPath() + " --help`, or `strait commands --json`"}
		}
		return nil
	}
}

// groupCommand makes a command that only holds subcommands: it prints its help
// when run alone and refuses an unknown subcommand with a usage error.
func groupCommand(use, short string) *cobra.Command {
	return &cobra.Command{
		Use:   use,
		Short: short,
		Args:  usageArgs(cobra.NoArgs),
		RunE:  func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
}

// needsKey marks cmd, and its subcommands, as calling the API with a key. It is
// what `strait commands --json` reports as needs_key.
func needsKey(cmd *cobra.Command) *cobra.Command {
	return cmdinfo.NeedsKey(cmd)
}

// mustMarkFlagRequired panics if MarkFlagRequired returns an error, which only
// happens when the flag name does not exist on the command. That is a
// programmer error caught at command construction.
func mustMarkFlagRequired(cmd *cobra.Command, name string) {
	if err := cmd.MarkFlagRequired(name); err != nil {
		panic(fmt.Sprintf("strait: MarkFlagRequired(%q) on %q: %v", name, cmd.Use, err))
	}
}

func loadConfigForWrite(state *appState) (*cliconfig.File, string, error) {
	path := state.configPath
	if path == "" {
		loaded, err := cliconfig.Load("")
		if err != nil {
			return nil, "", err
		}
		path = loaded.Path
		state.config = loaded.Data
		state.configPath = loaded.Path
	}

	loaded, err := cliconfig.Load(path)
	if err != nil {
		return nil, "", err
	}
	if loaded.Data == nil {
		return nil, "", errors.New("unable to load config")
	}

	state.config = loaded.Data
	state.configPath = loaded.Path

	return loaded.Data, loaded.Path, nil
}

// userAgent is what the CLI sends as User-Agent.
func userAgent() string { return "strait-cli/" + version }

// newAPIClient builds the client of the resolved context. It fails with
// api.MissingKey when there is no key, so a command that needs one exits 4.
func (s *appState) newAPIClient() (*api.Client, error) {
	if s.opts.apiKey == "" {
		if s.keyErr != nil {
			return nil, credentialsError(s.keyErr)
		}
		return nil, api.MissingKey()
	}
	return s.buildClient(s.opts.apiKey)
}

// newAPIClientNoKey builds a client for the calls that need no key.
func (s *appState) newAPIClientNoKey() (*api.Client, error) {
	return s.buildClient("")
}

// httpClient is the HTTP client of every call: the timeout of the run, and the
// debug trace with --debug.
func (s *appState) httpClient() *http.Client {
	httpClient := &http.Client{Timeout: s.opts.timeout}
	if s.opts.debug {
		httpClient.Transport = &debugTransport{next: newBaseTransport(), w: s.errOut()}
	}
	return httpClient
}

func (s *appState) buildClient(key string) (*api.Client, error) {
	httpClient := s.httpClient()
	c, err := api.New(api.Options{
		BaseURL:    s.opts.serverURL,
		Key:        key,
		ProjectID:  s.opts.projectID,
		HTTPClient: httpClient,
		UserAgent:  userAgent(),
	})
	if err != nil {
		return nil, fmt.Errorf("build API client: %w", err)
	}
	return c, nil
}

// Limits of the transport under the debug trace: the ones net/http uses for its default transport.
const (
	transportMaxIdleConns    = 100
	transportIdleConnTimeout = 90 * time.Second
	transportTLSTimeout      = 10 * time.Second
	transportContinueTimeout = time.Second
)

// newBaseTransport is the transport the debug trace wraps: proxy from the environment, HTTP/2 and the
// default limits of net/http.
func newBaseTransport() *http.Transport {
	return &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          transportMaxIdleConns,
		IdleConnTimeout:       transportIdleConnTimeout,
		TLSHandshakeTimeout:   transportTLSTimeout,
		ExpectContinueTimeout: transportContinueTimeout,
	}
}

// debugTransport logs method, path, status and latency to stderr. It never logs
// a header or a body, so it cannot print a key.
type debugTransport struct {
	next http.RoundTripper
	w    io.Writer
}

func (d *debugTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	start := time.Now()
	resp, err := d.next.RoundTrip(req)
	if err != nil {
		fmt.Fprintf(d.w, "debug: %s %s -> error: %v (%s)\n", req.Method, req.URL.Path, err, time.Since(start).Round(time.Millisecond))
		return resp, err
	}
	fmt.Fprintf(d.w, "debug: %s %s -> %d (%s)\n", req.Method, req.URL.Path, resp.StatusCode, time.Since(start).Round(time.Millisecond))
	return resp, err
}

// requireConfirmation never prompts without a terminal. With --yes it passes; on
// a terminal it asks; anywhere else it fails with a usage error that names --yes.
func requireConfirmation(state *appState, msg string, yes bool) error {
	if yes {
		return nil
	}
	if !state.stdoutIsTTY() || !stdinIsTerminal() {
		return api.Usagef("add --yes to confirm: "+msg, "this command changes or deletes data and needs --yes when there is no terminal")
	}
	fmt.Fprintf(state.errOut(), "%s [y/N]: ", msg)
	var answer string
	if _, err := fmt.Fscanln(state.in(), &answer); err != nil && answer == "" {
		return api.Usagef("add --yes to confirm", "no answer was read")
	}
	if answer != "y" && answer != "Y" && answer != "yes" {
		return api.Usagef("", "operation canceled")
	}
	return nil
}
