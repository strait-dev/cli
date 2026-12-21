package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/strait-dev/cli/internal/api"
	"github.com/strait-dev/cli/internal/api/gen"
	cliconfig "github.com/strait-dev/cli/internal/config"
	"github.com/strait-dev/cli/internal/credentials"
	"github.com/strait-dev/cli/internal/login"
	"github.com/strait-dev/cli/internal/styles"
)

const (
	// credentialSourceConfig is a key read from the api_key field of the config file.
	credentialSourceConfig credentials.Source = "config"
	// maxTokenBytes bounds the key read from stdin with --with-token.
	maxTokenBytes = 4096
	// defaultContextName names the context a login creates when none exists.
	defaultContextName = "default"
	// envTestInteractiveLogin is set to "1" by the end-to-end test of `strait login` only, which runs
	// the built binary without a terminal. It makes the device flow run as if there were one. It is not
	// a setting: it is not in the help, the guide or the commands description.
	envTestInteractiveLogin = "STRAIT_INTERNAL_TEST_INTERACTIVE_LOGIN"
)

// loginOutput is what `strait login` prints. It never holds the key.
type loginOutput struct {
	Context     string   `json:"context"`
	Server      string   `json:"server"`
	ProjectID   string   `json:"project_id,omitempty"`
	Permissions []string `json:"permissions"`
	ExpiresAt   string   `json:"expires_at,omitempty"`
	StoredIn    string   `json:"stored_in"`
	Path        string   `json:"path,omitempty"`
}

func newLoginCommand(state *appState) *cobra.Command {
	var withToken bool
	cmd := &cobra.Command{
		Use:   "login",
		Short: "Sign in: approve a code in the browser, or read a key from stdin",
		Long: `Signs in to the server of the context and stores an API key for it, in the OS keychain, or in a
file of mode 0600 when there is no keychain.

Without a flag it runs the device flow: it prints a code and a URL, opens the browser, and waits until you
approve the code. It needs a terminal. Without one (a script, CI=true) it exits 4 and opens no browser:
set STRAIT_API_KEY instead.

--with-token reads a key from stdin, checks it with GET /v2/me, and stores it. Use it to store a key in CI.
The key is never printed. STRAIT_API_KEY always wins over a stored key.

The context is --context, else the active one, else "default". --server sets its server address.`,
		Example: "  strait login\n  strait login --context staging --server https://api.staging.example\n" +
			"  printf '%s' \"$KEY\" | strait login --with-token",
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if withToken {
				return state.loginWithToken(cmd)
			}
			return state.loginDevice(cmd)
		},
	}
	cmd.Flags().BoolVar(&withToken, "with-token", false, "read the API key from stdin and check it with GET /v2/me, instead of the browser flow")
	return cmd
}

// loginContext is the name the key and the context are stored under.
func (s *appState) loginContext() string {
	if name := strings.TrimSpace(s.opts.contextName); name != "" {
		return name
	}
	return defaultContextName
}

func (s *appState) credentialStore() (*credentials.Store, error) {
	if s.env.Credentials == nil {
		return nil, errors.New("no credential store available")
	}
	return s.env.Credentials, nil
}

func (s *appState) terminal() (stdin, stdout bool) {
	if s.env.Terminal != nil {
		return s.env.Terminal()
	}
	return stdinIsTerminal(), s.stdoutIsTTY()
}

func (s *appState) loginDevice(cmd *cobra.Command) error {
	store, err := s.credentialStore()
	if err != nil {
		return err
	}
	stdin, stdout := s.terminal()
	getenv := s.env.Getenv
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	interactive := login.Interactive(getenv, stdin, stdout) || getenv(envTestInteractiveLogin) == "1"
	res, err := login.Run(cmd.Context(), login.NewHTTP(s.opts.serverURL, s.httpClient()), login.Options{
		Interactive:  interactive,
		DashboardURL: login.DashboardURL(s.opts.serverURL),
		Out:          s.errOut(),
		OpenBrowser:  s.env.OpenBrowser,
		Sleep:        s.env.Sleep,
	})
	if err != nil {
		return loginError(err)
	}
	s.opts.apiKey = res.Key.Reveal()
	return s.storeLogin(cmd, store, res.Key, res.ProjectID, res.Scopes, res.ExpiresAt)
}

func (s *appState) loginWithToken(cmd *cobra.Command) error {
	store, err := s.credentialStore()
	if err != nil {
		return err
	}
	raw, err := io.ReadAll(io.LimitReader(s.in(), maxTokenBytes+1))
	if err != nil {
		return fmt.Errorf("read the key from stdin: %w", err)
	}
	token := strings.TrimSpace(string(raw))
	if token == "" || len(token) > maxTokenBytes {
		return api.Usagef("pipe the key in: printf '%s' \"$KEY\" | strait login --with-token", "--with-token needs a key on stdin")
	}
	s.opts.apiKey = token
	client, err := s.buildClient(token)
	if err != nil {
		return err
	}
	me, err := client.GetMeWithResponse(cmd.Context())
	if err != nil {
		return fmt.Errorf("check the key: %w", err)
	}
	if me.JSON200 == nil {
		return &api.Error{Status: http.StatusBadGateway, Code: api.CodeUnexpected, Message: "the server sent no answer for GET /v2/me"}
	}
	return s.storeLogin(cmd, store, credentials.NewKey(token), deref(me.JSON200.ProjectId), derefList(me.JSON200.Permissions), nil)
}

// storeLogin saves the key, records the context, and prints the result.
func (s *appState) storeLogin(cmd *cobra.Command, store *credentials.Store, key credentials.Key, projectID string, scopes []string, expires *time.Time) error {
	name := s.loginContext()
	source, err := store.Save(cmd.Context(), name, key)
	if err != nil {
		return credentialsError(err)
	}
	if err := s.recordContext(name, projectID); err != nil {
		return err
	}
	out := loginOutput{
		Context:     name,
		Server:      s.opts.serverURL,
		ProjectID:   projectID,
		Permissions: nonNil(scopes),
		StoredIn:    string(source),
	}
	if expires != nil {
		out.ExpiresAt = expires.Format(time.RFC3339)
	}
	if source == credentials.SourceFile {
		out.Path = store.FilePath()
		styles.Fprintln(s.errOut(), styles.Warn("the OS keychain is unavailable: the key is in "+out.Path+" (mode 0600)"))
	}
	if isTTYRich(s) {
		s.printLoginText(out)
		return nil
	}
	return printData(s, out)
}

func (s *appState) printLoginText(out loginOutput) {
	w := s.errOut()
	styles.Fprintln(w, styles.Success("Logged in to "+out.Server+" as context "+styles.Bold.Render(out.Context)))
	if out.ProjectID != "" {
		fmt.Fprintf(w, "  project:     %s\n", out.ProjectID)
	}
	fmt.Fprintf(w, "  permissions: %s\n", permissionsText(out.Permissions))
	if out.ExpiresAt != "" {
		fmt.Fprintf(w, "  expires:     %s\n", out.ExpiresAt)
	}
	fmt.Fprintf(w, "  key stored:  %s\n", out.StoredIn)
}

// recordContext makes sure the config names the context with the server that
// the key belongs to, so the next command reaches the same server.
func (s *appState) recordContext(name, projectID string) error {
	cfg, path, err := loadConfigForWrite(s)
	if err != nil {
		return err
	}
	ctx := cfg.Contexts[name]
	ctx.Server = s.opts.serverURL
	if ctx.Project == "" {
		ctx.Project = projectID
	}
	cfg.Contexts[name] = ctx
	if cfg.ActiveContext == "" {
		cfg.ActiveContext = name
	}
	if err := cliconfig.Save(path, cfg); err != nil {
		return fmt.Errorf("save context %q: %w", name, err)
	}
	return nil
}

// logoutOutput is what `strait logout` prints.
type logoutOutput struct {
	Context string `json:"context"`
	// EnvKeyStillSet is true when STRAIT_API_KEY is set: logout cannot remove it.
	EnvKeyStillSet bool `json:"env_key_still_set"`
}

func newLogoutCommand(state *appState) *cobra.Command {
	return &cobra.Command{
		Use:   "logout",
		Short: "Remove the stored key of the context",
		Long: `Removes the key of the context (--context, else the active one) from the OS keychain and from the
credentials file. It succeeds when there is no key. It cannot unset STRAIT_API_KEY; it says when that is set.`,
		Example: "  strait logout\n  strait logout --context staging",
		Args:    usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			store, err := state.credentialStore()
			if err != nil {
				return err
			}
			name := state.loginContext()
			if err := store.Delete(cmd.Context(), name); err != nil {
				return credentialsError(err)
			}
			out := logoutOutput{Context: name}
			if state.env.Getenv != nil {
				out.EnvKeyStillSet = strings.TrimSpace(state.env.Getenv(credentials.EnvVar)) != ""
			}
			if out.EnvKeyStillSet {
				styles.Fprintln(state.errOut(), styles.Warn(credentials.EnvVar+" is still set: unset it to stop using that key"))
			}
			if isTTYRich(state) {
				styles.Fprintln(state.errOut(), styles.Success("Logged out of context "+styles.Bold.Render(name)))
				return nil
			}
			return printData(state, out)
		},
	}
}

// whoamiOutput is what `strait whoami` prints.
type whoamiOutput struct {
	Kind          string   `json:"kind"`
	ID            string   `json:"id,omitempty"`
	ProjectID     string   `json:"project_id,omitempty"`
	EnvironmentID string   `json:"environment_id,omitempty"`
	Role          string   `json:"role,omitempty"`
	Permissions   []string `json:"permissions"`
	KeySource     string   `json:"key_source"`
	Context       string   `json:"context,omitempty"`
	Server        string   `json:"server"`
}

func newWhoamiCommand(state *appState) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "whoami",
		Short: "Show who the key is: kind, project, environment, role, permissions and where the key is stored",
		Long: `Calls GET /v2/me with the key of the context and prints who the request is made as: the kind (user,
oidc_machine or internal), the id, the project and the environment, the role, and what the key may do.
It also says where the key comes from: env (STRAIT_API_KEY), config, keychain or file. The key is never printed.`,
		Example: "  strait whoami\n  strait whoami --format json",
		Args:    usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, err := state.newAPIClient()
			if err != nil {
				return err
			}
			me, err := client.GetMeWithResponse(cmd.Context())
			if err != nil {
				return fmt.Errorf("whoami: %w", err)
			}
			if me.JSON200 == nil {
				return &api.Error{Status: http.StatusBadGateway, Code: api.CodeUnexpected, Message: "the server sent no answer for GET /v2/me"}
			}
			return printData(state, whoamiFrom(state, me.JSON200))
		},
	}
	return needsKey(cmd)
}

func whoamiFrom(state *appState, me *gen.Me) whoamiOutput {
	out := whoamiOutput{
		Kind:          string(me.Kind),
		ID:            deref(me.Id),
		ProjectID:     deref(me.ProjectId),
		EnvironmentID: deref(me.EnvironmentId),
		Permissions:   derefList(me.Permissions),
		KeySource:     string(state.keySource),
		Context:       state.opts.contextName,
		Server:        state.opts.serverURL,
	}
	if me.Role != nil {
		out.Role = me.Role.Name
	}
	return out
}

// credentialsError gives a credentials failure the error shape of the CLI.
func credentialsError(err error) error {
	if ce, ok := errors.AsType[*credentials.Error](err); ok {
		if errors.Is(err, credentials.ErrNoKey) {
			return api.MissingKey()
		}
		return &api.Error{Code: ce.Code(), Message: ce.Error(), Hint: ce.Hint()}
	}
	return err
}

// loginError gives a login failure the error shape of the CLI and its exit code.
func loginError(err error) error {
	var le *login.Error
	if !errors.As(err, &le) {
		return err
	}
	shaped := &api.Error{Code: le.Code(), Message: le.Error(), Hint: le.Hint()}
	if le.ExitCode() == login.ExitCodeAuth {
		shaped.Status = http.StatusUnauthorized
	}
	return shaped
}

func permissionsText(p []string) string {
	if len(p) == 0 {
		return "none"
	}
	return strings.Join(p, ", ")
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func derefList(p *[]string) []string {
	if p == nil {
		return []string{}
	}
	return *p
}

func nonNil(p []string) []string {
	if p == nil {
		return []string{}
	}
	return p
}
