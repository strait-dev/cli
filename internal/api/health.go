package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

const maxHealthBody = 1 << 20

// Health is the answer of GET /health. The version fields are absent from
// servers that do not send them yet.
type Health struct {
	Status        string `json:"status"`
	Version       string `json:"version,omitempty"`
	APIVersion    string `json:"api_version,omitempty"`
	MinCLIVersion string `json:"min_cli_version,omitempty"`
}

// Health reads GET /health.
func (c *Client) Health(ctx context.Context) (Health, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL()+"/health", http.NoBody)
	if err != nil {
		return Health{}, fmt.Errorf("build health request: %w", err)
	}
	resp, err := c.t.Do(req)
	if err != nil {
		return Health{}, err
	}
	defer resp.Body.Close()
	var h Health
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxHealthBody)).Decode(&h); err != nil {
		return Health{}, fmt.Errorf("read health answer: %w", err)
	}
	return h, nil
}

// CheckVersion asks the server which CLI versions it accepts, and returns an
// *Error with code upgrade_required when cliVersion is older than the server's
// min_cli_version, or when the server speaks an API older than v2. It never
// fails for anything else: an unreachable server, a /health without the
// version fields, or a version it cannot read all return nil.
func (c *Client) CheckVersion(ctx context.Context, cliVersion string) error {
	h, err := c.Health(ctx)
	if err != nil {
		return nil //nolint:nilerr // The call that follows reports a server that is down.
	}
	return CheckHealth(h, cliVersion)
}

// CheckHealth is CheckVersion for a Health already read.
func CheckHealth(h Health, cliVersion string) error {
	if major, ok := parseVersion(h.APIVersion); ok && major[0] < 2 {
		return &Error{Code: "unsupported_server", Message: fmt.Sprintf("the server speaks API v%d, this CLI needs v2", major[0]), Hint: hintV1Server}
	}
	minimum, ok := parseVersion(h.MinCLIVersion)
	if !ok {
		return nil
	}
	have, ok := parseVersion(cliVersion)
	if !ok || !versionLess(have, minimum) {
		return nil
	}
	return &Error{
		Code: CodeUpgradeRequired,
		Message: fmt.Sprintf("this CLI (%s) is older than the server accepts (minimum %s): upgrade the CLI",
			strings.TrimPrefix(cliVersion, "v"), strings.TrimPrefix(h.MinCLIVersion, "v")),
		Hint: hintUpgrade,
	}
}

// parseVersion reads major.minor.patch, ignoring a leading v and any
// pre-release or build suffix: a 0.2.0-dev build is a 0.2.0.
func parseVersion(s string) ([3]int, bool) {
	var out [3]int
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	if s == "" {
		return out, false
	}
	if i := strings.IndexAny(s, "-+"); i >= 0 {
		s = s[:i]
	}
	parts := strings.Split(s, ".")
	if len(parts) > len(out) {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

func versionLess(a, b [3]int) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}
