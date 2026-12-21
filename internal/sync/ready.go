package sync

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/strait-dev/cli/internal/api"
)

const (
	defaultReadyInterval = 2 * time.Second
	readyProbeTimeout    = 10 * time.Second
	// probeBodyLimit is how much of an answer WaitReady drains, so the connection can be reused.
	probeBodyLimit = 1 << 16
)

// WaitOptions tunes WaitReady.
type WaitOptions struct {
	// Client makes the probes. Nil means a client with a 10 second timeout.
	Client *http.Client
	// Interval is the pause between probes: 0 means 2 seconds.
	Interval time.Duration
}

// WaitReady probes url until it answers, or until limit passes. An answer is
// any HTTP status below 500: a serve() endpoint refuses an unsigned GET, which
// still proves the host serves the new build. A 5xx or a connection error means
// the host is still deploying. No key is sent.
func WaitReady(ctx context.Context, url string, limit time.Duration, opts WaitOptions) error {
	if err := validate(Target{URL: url, Environment: "-"}); err != nil {
		return err
	}
	client, interval := opts.Client, opts.Interval
	if client == nil {
		client = &http.Client{Timeout: readyProbeTimeout}
	}
	if interval <= 0 {
		interval = defaultReadyInterval
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	var last string
	for {
		status, err := probe(ctx, client, url)
		switch {
		case err == nil && status < http.StatusInternalServerError:
			return nil
		case err != nil:
			last = err.Error()
		default:
			last = fmt.Sprintf("answered %d", status)
		}
		select {
		case <-ctx.Done():
			return &api.Error{
				Code: CodeEndpointUnreachable, Status: http.StatusServiceUnavailable,
				Message: fmt.Sprintf("%s did not answer within %s (%s)", url, limit, last),
				Hint:    "check the host's deploy and that the URL is the serve() URL, then run sync again with a longer --wait-ready",
			}
		case <-time.After(interval):
		}
	}
}

func probe(ctx context.Context, client *http.Client, url string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return 0, fmt.Errorf("build probe: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("probe %s: %w", url, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, probeBodyLimit))
	return resp.StatusCode, nil
}
