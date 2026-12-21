package localstack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	seedOrganizationID = "org_local_dev"
	seedUserID         = "usr_local_dev"
	seedProjectName    = "local"
	seedKeyName        = "strait dev"
	seedKeyDays        = 365
	seedBodyLimit      = 1 << 20
	seedHTTPTimeout    = 30 * time.Second
	seedErrorLimit     = 300
	internalSecretHdr  = "X-Internal-Secret"
	actorIDHdr         = "X-Actor-Id"
)

// ErrSeedUnsupported is returned by a Seeder that cannot work against this
// server, so the next one may be tried.
var ErrSeedUnsupported = errors.New("seed not supported by this server")

// SeedTarget is what a Seeder is given.
type SeedTarget struct {
	// APIURL is the base URL of the local server.
	APIURL string
	// InternalSecret is the secret of the local server.
	InternalSecret Secret
	// Server is the name of the server container.
	Server string
	// Runner runs docker, for a seeder that executes a command in the server.
	Runner Runner
	// HTTP is the client to call the server with.
	HTTP *http.Client
}

// Seed is the first project and its key.
type Seed struct {
	ProjectID string
	Key       Secret
}

// Seeder makes the first project and API key of an empty server.
type Seeder interface {
	Seed(ctx context.Context, t SeedTarget) (Seed, error)
}

// SeedCommand runs `strait seed-dev` in the server container. The server
// refuses it unless the database is empty and STRAIT_ENV is development.
//
// Its output is read as a JSON object with "api_key" (or "key") and
// "project_id", or else as text holding one strait_ key.
type SeedCommand struct{}

var keyPattern = regexp.MustCompile(`\bstrait_[A-Za-z0-9_-]{16,}\b`)

// Seed implements Seeder.
func (SeedCommand) Seed(ctx context.Context, t SeedTarget) (Seed, error) {
	out, err := t.Runner.Run(ctx, Command{Args: []string{"exec", t.Server, "strait", "seed-dev"}})
	if err != nil {
		var ce *CommandError
		if errors.As(err, &ce) && strings.Contains(strings.ToLower(ce.Stderr), "unknown command") {
			return Seed{}, fmt.Errorf("seed-dev: %w", ErrSeedUnsupported)
		}
		return Seed{}, &Error{Code: CodeSeedFailed, Message: "strait seed-dev failed", Hint: "run `strait dev logs`, then `strait dev stop` and start again", Err: err}
	}
	return parseSeedOutput(out)
}

func parseSeedOutput(out []byte) (Seed, error) {
	var parsed struct {
		APIKey    string `json:"api_key"`
		Key       string `json:"key"`
		ProjectID string `json:"project_id"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out), &parsed); err == nil {
		key := parsed.APIKey
		if key == "" {
			key = parsed.Key
		}
		if key != "" {
			return Seed{ProjectID: parsed.ProjectID, Key: NewSecret(key)}, nil
		}
	}
	if m := keyPattern.Find(out); m != nil {
		return Seed{Key: NewSecret(string(m))}, nil
	}
	return Seed{}, &Error{Code: CodeSeedFailed, Message: "strait seed-dev printed no API key", Hint: "run `strait dev logs`, then `strait dev stop` and start again"}
}

// SeedInternalRoutes makes the organization member, the project and the key
// through the routes of the internal secret, which need no seed command:
// PUT /v2/instance/organizations/{id}/members/{user}, POST /v2/projects with
// X-Actor-Id, and POST /v2/instance/projects/{id}/api-keys. The member route needs
// read_at in its body (the server refuses it without), which its OpenAPI file leaves out.
type SeedInternalRoutes struct{}

// Seed implements Seeder.
func (SeedInternalRoutes) Seed(ctx context.Context, t SeedTarget) (Seed, error) {
	c := &internalClient{base: t.APIURL, secret: t.InternalSecret, http: t.HTTP}
	if c.http == nil {
		c.http = &http.Client{Timeout: seedHTTPTimeout}
	}
	if err := c.do(ctx, http.MethodPut, "/v2/instance/organizations/"+url.PathEscape(seedOrganizationID)+"/members/"+url.PathEscape(seedUserID),
		"", map[string]string{"role": "owner", "read_at": time.Now().UTC().Format(time.RFC3339Nano)}, nil); err != nil {
		return Seed{}, fmt.Errorf("add the local organization member: %w", err)
	}
	var project struct {
		ID string `json:"id"`
	}
	if err := c.do(ctx, http.MethodPost, "/v2/projects", seedUserID,
		map[string]string{"organization_id": seedOrganizationID, "name": seedProjectName, "slug": seedProjectName}, &project); err != nil {
		return Seed{}, fmt.Errorf("create the local project: %w", err)
	}
	var key struct {
		Key string `json:"key"`
	}
	if err := c.do(ctx, http.MethodPost, "/v2/instance/projects/"+url.PathEscape(project.ID)+"/api-keys", "",
		map[string]any{"name": seedKeyName, "scopes": []string{"*"}, "expires_in_days": seedKeyDays}, &key); err != nil {
		return Seed{}, fmt.Errorf("create the local API key: %w", err)
	}
	if key.Key == "" || project.ID == "" {
		return Seed{}, errors.New("the server answered without a project id or a key")
	}
	return Seed{ProjectID: project.ID, Key: NewSecret(key.Key)}, nil
}

// SeedFirstOf tries each seeder in order and moves on only when one answers
// ErrSeedUnsupported. Any other error ends it.
func SeedFirstOf(seeders ...Seeder) Seeder {
	return seederChain(seeders)
}

type seederChain []Seeder

func (c seederChain) Seed(ctx context.Context, t SeedTarget) (Seed, error) {
	var unsupported error
	for _, s := range c {
		seed, err := s.Seed(ctx, t)
		if err == nil {
			return seed, nil
		}
		if !errors.Is(err, ErrSeedUnsupported) {
			return Seed{}, err
		}
		unsupported = errors.Join(unsupported, err)
	}
	return Seed{}, fmt.Errorf("no seeder worked: %w", unsupported)
}

// defaultSeeder prefers the server's own seed command and falls back to the internal routes.
func defaultSeeder() Seeder {
	return SeedFirstOf(SeedCommand{}, SeedInternalRoutes{})
}

type internalClient struct {
	base   string
	secret Secret
	http   *http.Client
}

func (c *internalClient) do(ctx context.Context, method, path, actor string, body, out any) error {
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encode the request: %w", err)
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.base, "/")+path, rdr)
	if err != nil {
		return fmt.Errorf("build the request: %w", err)
	}
	req.Header.Set(internalSecretHdr, c.secret.Reveal())
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if actor != "" {
		req.Header.Set(actorIDHdr, actor)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, seedBodyLimit))
	if err != nil {
		return fmt.Errorf("%s %s: read the answer: %w", method, path, err)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return &Error{
			Code:    CodeSeedFailed,
			Message: fmt.Sprintf("%s %s answered %d: %s", method, path, resp.StatusCode, truncate(string(raw), seedErrorLimit)),
			Hint:    "run `strait dev logs`, then `strait dev stop` and start again",
		}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("%s %s: decode the answer: %w", method, path, err)
	}
	return nil
}

func truncate(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
