package login

import "strings"

// Local ports of the server and of the dashboard in development.
const (
	serverLocalPort    = ":8080"
	dashboardLocalPort = ":5173"
)

// DashboardURL derives the dashboard address from a server address: the local
// server port maps to the dashboard dev port, and an "api." host maps to "app.".
func DashboardURL(serverURL string) string {
	base := strings.TrimRight(strings.TrimSpace(serverURL), "/")
	if base == "" {
		return ""
	}
	base = strings.Replace(base, serverLocalPort, dashboardLocalPort, 1)
	return strings.Replace(base, "api.", "app.", 1)
}
