package main

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/strait-dev/cli/internal/api"
	"github.com/strait-dev/cli/internal/localstack"
	"github.com/strait-dev/cli/internal/styles"
)

// workerStatusActive is the status of a worker that is connected to the gateway.
const workerStatusActive = "active"

// devWorkerPoll is how often `strait dev` asks the local server whether the app's worker is connected.
const devWorkerPoll = 500 * time.Millisecond

// stackClient is a client of the local server with the stack's own key.
func (s *appState) stackClient(stack *localstack.Stack) (*api.Client, error) {
	client, err := api.New(api.Options{
		BaseURL: stack.APIURL, Key: stack.Key.Reveal(), ProjectID: stack.ProjectID,
		HTTPClient: s.httpClient(), UserAgent: userAgent(),
	})
	if err != nil {
		return nil, fmt.Errorf("build the local API client: %w", err)
	}
	return client, nil
}

// waitWorker waits up to wait for a worker of the app to connect to the local stack, and returns its id. The
// guide has the app register its jobs before it runs the worker, so a connected worker means the jobs exist.
func (s *appState) waitWorker(ctx context.Context, stack *localstack.Stack, wait time.Duration) (string, error) {
	if s.dev.WaitWorker != nil {
		return s.dev.WaitWorker(ctx, stack, wait)
	}
	client, err := s.stackClient(stack)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	ticker := time.NewTicker(devWorkerPoll)
	defer ticker.Stop()
	for {
		if id, err := activeWorker(ctx, client); err == nil && id != "" {
			return id, nil
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("no worker connected to the local stack within %s", wait)
		case <-ticker.C:
		}
	}
}

// activeWorker is the id of a connected worker of the stack's project, or "" when there is none yet.
func activeWorker(ctx context.Context, client *api.Client) (string, error) {
	res, err := client.ListWorkersWithResponse(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("list the workers: %w", err)
	}
	body, err := need(res.JSON200, "list-workers")
	if err != nil {
		return "", err
	}
	if body.Data == nil {
		return "", nil
	}
	workers := *body.Data
	for i := range workers {
		if strings.EqualFold(workers[i].Status, workerStatusActive) {
			return workers[i].Id, nil
		}
	}
	return "", nil
}

// devWorkerReport is what `dev --detach` says of the worker of a worker app.
func devWorkerReport(id string, err error) map[string]any {
	if err != nil {
		return map[string]any{"connected": false, fieldMessage: err.Error()}
	}
	return map[string]any{"connected": true, "id": id}
}

// announceWorker waits for the worker of the foreground `dev` and prints whether it connected.
func (s *appState) announceWorker(ctx context.Context, stack *localstack.Stack, out io.Writer) {
	id, err := s.waitWorker(ctx, stack, devAppReadyWait)
	switch {
	case err == nil:
		styles.Fprintln(out, styles.Success("worker "+id+" is connected to the local stack"))
	case ctx.Err() == nil:
		styles.Fprintln(out, styles.Warn(err.Error()+": read the app's output above"))
	}
}
