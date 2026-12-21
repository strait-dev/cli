package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/strait-dev/cli/internal/api"
	"github.com/strait-dev/cli/internal/api/gen"
)

// payloadFlags are the flags that build a JSON payload: a whole document, a file, and fields.
type payloadFlags struct {
	json   string
	file   string
	fields []string
}

func (p *payloadFlags) add(cmd *cobra.Command, jsonFlag string, withFile bool) {
	cmd.Flags().StringVar(&p.json, jsonFlag, "", "the payload as JSON, or - to read it from stdin")
	if withFile {
		cmd.Flags().StringVar(&p.file, "input-file", "", "the payload from a JSON file, or - for stdin")
	}
	cmd.Flags().StringArrayVarP(&p.fields, "field", "f", nil, "a payload field as name=value; a value is JSON when it parses (true, 3, {\"a\":1}), else a string; a dotted name nests; repeatable")
}

// build returns the payload and whether there is one. -f fields are merged over a JSON object.
func (p *payloadFlags) build(state *appState, jsonFlag string) (any, bool, error) {
	if p.json != "" && p.file != "" {
		return nil, false, &api.UsageError{Message: "--" + jsonFlag + " and --input-file cannot be used together", Field: jsonFlag, Hint: "pass the payload one way"}
	}
	source, flagName := p.json, jsonFlag
	if p.file != "" {
		source, flagName = p.file, "input-file"
	}
	var payload any
	has := false
	if source != "" {
		raw := []byte(source)
		if source == stdinMarker || p.file != "" {
			var err error
			if raw, err = state.readInput(source); err != nil {
				return nil, false, err
			}
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&payload); err != nil || dec.More() {
			return nil, false, &api.UsageError{Message: "--" + flagName + " is not valid JSON", Field: flagName, Hint: "pass one JSON document, such as '{\"order_id\":42}', or use -f order_id=42"}
		}
		has = true
	}
	if len(p.fields) == 0 {
		return payload, has, nil
	}
	body, ok := payload.(map[string]any)
	if !ok {
		if has {
			return nil, false, &api.UsageError{Message: "-f fields need the payload to be a JSON object", Field: "field", Hint: "pass an object with --" + flagName + ", or only -f fields"}
		}
		body = map[string]any{}
	}
	for _, f := range p.fields {
		name, value, found := strings.Cut(f, "=")
		if !found || name == "" {
			return nil, false, &api.UsageError{Message: fmt.Sprintf("field %q is not name=value", f), Field: "field", Hint: "write it as -f name=value"}
		}
		setField(body, name, fieldValue(nil, name, value))
	}
	return body, true, nil
}

// target is a workflow or a job picked by a name or an id.
type target struct {
	kind string // "workflow" or "job"
	id   string
}

func (t target) String() string { return t.kind + " " + t.id }

func newTriggerCommand(state *appState) *cobra.Command {
	var (
		pl             payloadFlags
		env            string
		idempotencyKey string
		wait           bool
		wo             waitOptions
	)
	cmd := &cobra.Command{
		Use:   "trigger <workflow-or-job>",
		Short: "Start a run of a workflow or a job, and optionally wait for it to end",
		Long: `Starts a run and prints the answer of the server (the run id and its status).

The argument is a slug or an id. An id starting with wf_ or wfl_ is a workflow, one starting with job_ is a job.
A slug is looked up among the workflows, then the jobs; a slug that matches both, or two things of different
environments, is an error that lists them: pass the id, or add --env. --env narrows the lookup to one
environment (its slug or id); the key still decides where the run is made.

The payload comes from --input (JSON, or - for stdin), --input-file, and -f name=value fields, merged in that order.

--wait waits like "strait runs watch --until-done" and prints the final run with its result: exit 0 when it
completed, 9 when it ended failed, dead_letter, timed_out, canceled or expired, 10 when --timeout ran out.
--idempotency-key makes a repeat of the call return the first run instead of making another.`,
		Example: "  strait trigger send-invoice --input '{\"order_id\":42}' --wait --timeout 5m\n  strait trigger job_01H -f order_id=42 -f dry_run=true\n  strait trigger nightly-report --env production --idempotency-key 2026-12-21",
		Args:    usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := wo.check(); err != nil {
				return err
			}
			payload, hasPayload, err := pl.build(state, "input")
			if err != nil {
				return err
			}
			client, err := state.newAPIClient()
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			t, err := resolveTarget(ctx, client, args[0], env)
			if err != nil {
				return err
			}
			triggerCtx := ctx
			if idempotencyKey != "" {
				triggerCtx = api.WithIdempotencyKey(ctx, idempotencyKey)
			}
			var arg any
			if hasPayload {
				arg = payload
			}
			runID, answer, err := startRun(triggerCtx, client, t, arg)
			if err != nil {
				return err
			}
			if !wait {
				return printData(state, answer)
			}
			if runID == "" {
				return &api.Error{
					Code: "no_run_yet", Message: "the trigger waits in a batch or a debounce window and has no run to wait for",
					Hint: "find the run later with `strait runs list --target-id " + t.id + "`",
				}
			}
			run, err := waitForRun(ctx, client, runID, wo, (&progress{state: state}).poll)
			if err != nil {
				return err
			}
			return finishRun(state, run)
		},
	}
	pl.add(cmd, "input", true)
	cmd.Flags().StringVar(&env, "env", "", "only look for the slug in this environment (slug or id)")
	cmd.Flags().StringVar(&idempotencyKey, "idempotency-key", "", "send Idempotency-Key, so a repeat returns the first run")
	cmd.Flags().BoolVar(&wait, "wait", false, "wait for the run to end and print it")
	wo.add(cmd)
	return needsKey(cmd)
}

// startRun triggers t with the payload and returns the id of the run, empty when the trigger made none yet,
// and the answer of the server.
func startRun(ctx context.Context, client *api.Client, t target, payload any) (string, any, error) {
	switch t.kind {
	case "workflow":
		res, err := client.TriggerWorkflowWithResponse(ctx, t.id, &gen.TriggerWorkflowParams{}, gen.TriggerWorkflowJSONRequestBody{Payload: payload})
		if err != nil {
			return "", nil, err
		}
		body, err := need(res.JSON201, "trigger-workflow")
		if err != nil {
			return "", nil, err
		}
		return body.Id, body, nil
	default:
		res, err := client.TriggerJobWithResponse(ctx, t.id, &gen.TriggerJobParams{}, gen.TriggerJobJSONRequestBody{Payload: payload})
		if err != nil {
			return "", nil, err
		}
		body, err := need(res.JSON201, "trigger-job")
		if err != nil {
			return "", nil, err
		}
		return api.Deref(body.Id), body, nil
	}
}

// resolveTarget finds the workflow or the job that name stands for.
func resolveTarget(ctx context.Context, client *api.Client, name, env string) (target, error) {
	switch {
	case strings.HasPrefix(name, "job_"):
		return target{kind: "job", id: name}, nil
	case strings.HasPrefix(name, "wf_"), strings.HasPrefix(name, "wfl_"):
		return target{kind: "workflow", id: name}, nil
	case strings.HasPrefix(name, "run_"):
		return target{}, &api.UsageError{
			Message: fmt.Sprintf("%q is a run id, not a workflow or a job", name), Field: "target",
			Hint: "replay a run with `strait runs replay " + name + "`",
		}
	}
	envID := ""
	if env != "" {
		id, err := resolveEnvironment(ctx, client, env)
		if err != nil {
			return target{}, err
		}
		envID = id
	}
	inEnv := func(got *string) bool { return envID == "" || api.Deref(got) == envID }

	var found []target
	workflows, err := api.Collect(api.Pages(ctx, func(ctx context.Context, cursor string) (api.Page[gen.WorkflowResponse], error) {
		archived := gen.ListWorkflowsParamsArchivedFalse
		res, err := client.ListWorkflowsWithResponse(ctx, &gen.ListWorkflowsParams{Archived: &archived, Cursor: api.Ptr(cursor)})
		if err != nil {
			return api.Page[gen.WorkflowResponse]{}, err
		}
		body, err := need(res.JSON200, "list-workflows")
		if err != nil {
			return api.Page[gen.WorkflowResponse]{}, err
		}
		return api.Page[gen.WorkflowResponse]{Items: api.Deref(body.Data), HasMore: body.HasMore, NextCursor: api.Deref(body.NextCursor)}, nil
	}), 0)
	if err != nil {
		return target{}, err
	}
	for _, w := range workflows {
		if w.Slug == name && inEnv(w.EnvironmentId) {
			found = append(found, target{kind: "workflow", id: w.Id})
		}
	}
	jobs, err := api.Collect(api.Pages(ctx, func(ctx context.Context, cursor string) (api.Page[gen.Job], error) {
		res, err := client.ListJobsWithResponse(ctx, &gen.ListJobsParams{Slug: &name, Cursor: api.Ptr(cursor)})
		if err != nil {
			return api.Page[gen.Job]{}, err
		}
		body, err := need(res.JSON200, "list-jobs")
		if err != nil {
			return api.Page[gen.Job]{}, err
		}
		return api.Page[gen.Job]{Items: api.Deref(body.Data), HasMore: body.HasMore, NextCursor: api.Deref(body.NextCursor)}, nil
	}), 0)
	if err != nil {
		return target{}, err
	}
	for _, j := range jobs {
		if j.Slug == name && inEnv(j.EnvironmentId) {
			found = append(found, target{kind: "job", id: j.Id})
		}
	}

	switch len(found) {
	case 0:
		where := ""
		if env != "" {
			where = " in environment " + env
		}
		return target{}, &api.Error{
			Status: 404, Code: "not_found", Message: fmt.Sprintf("no workflow or job with the slug %q%s", name, where), Field: "target",
			Hint: "list the workflows with `strait api call list-workflows` and the jobs with `strait api call list-jobs`",
		}
	case 1:
		return found[0], nil
	}
	parts := make([]string, len(found))
	for i, t := range found {
		parts[i] = t.String()
	}
	return target{}, &api.UsageError{
		Message: fmt.Sprintf("%q is ambiguous: it matches %s", name, strings.Join(parts, " and ")), Field: "target",
		Hint: "trigger one by its id, such as `strait trigger " + found[0].id + "`, or narrow the lookup with --env",
	}
}

// resolveEnvironment turns an environment slug or id into its id.
func resolveEnvironment(ctx context.Context, client *api.Client, env string) (string, error) {
	envs, err := api.Collect(api.Pages(ctx, func(ctx context.Context, cursor string) (api.Page[gen.EnvironmentResponse], error) {
		res, err := client.ListEnvironmentsWithResponse(ctx, &gen.ListEnvironmentsParams{Cursor: api.Ptr(cursor)})
		if err != nil {
			return api.Page[gen.EnvironmentResponse]{}, err
		}
		body, err := need(res.JSON200, "list-environments")
		if err != nil {
			return api.Page[gen.EnvironmentResponse]{}, err
		}
		return api.Page[gen.EnvironmentResponse]{Items: api.Deref(body.Data), HasMore: body.HasMore, NextCursor: api.Deref(body.NextCursor)}, nil
	}), 0)
	if err != nil {
		return "", err
	}
	for _, e := range envs {
		if e.Id == env || e.Slug == env {
			return e.Id, nil
		}
	}
	return "", &api.Error{
		Status: 404, Code: "not_found", Message: fmt.Sprintf("no environment %q", env), Field: "env",
		Hint: "list them with `strait api call list-environments`",
	}
}
