package sync

import (
	"context"
	"fmt"
	"net/http"

	"github.com/strait-dev/cli/internal/api"
)

// Route is the sync route of the server. See docs/proposals/sync-route.md.
const Route = "/v2/endpoints/sync"

// HTTPServer is the Server over the base client. The route is not in the
// embedded OpenAPI file yet, so it is a raw call through the request path of the
// client (key, host check, retries, error shape). When the route is in the
// generated client, this adapter is the one place that changes.
type HTTPServer struct {
	Client *api.Client
}

// Sync implements Server.
func (h HTTPServer) Sync(ctx context.Context, req Request) (Response, error) {
	if req.IdempotencyKey != "" {
		ctx = api.WithIdempotencyKey(ctx, req.IdempotencyKey)
	}
	var resp Response
	if err := h.Client.DoJSON(ctx, http.MethodPost, Route, req, &resp); err != nil {
		return Response{}, fmt.Errorf("call the sync route: %w", err)
	}
	return resp, nil
}
