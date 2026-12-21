package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/strait-dev/cli/internal/api"
	"github.com/strait-dev/cli/internal/spec"
)

const (
	stdinMarker = "-"
	noContent   = http.StatusNoContent
)

func newAPICommand(state *appState) *cobra.Command {
	var remote bool
	cmd := groupCommand("api", "Reach any of the server's operations: list, describe and call them")
	cmd.Long = `Reaches every operation of the Strait v2 API, by operation id.

The operations come from the OpenAPI file built into the binary, so list and
describe need no network. With --remote they come from the server's own
/reference/openapi.json, which can be newer than this CLI.

An operation id, never a URL, picks what is called: the key is sent only to the
server of the context.`
	cmd.PersistentFlags().BoolVar(&remote, "remote", false, "read the OpenAPI file from the server instead of the copy built into the CLI")

	loadSpec := func(ctx context.Context) (*spec.Spec, error) {
		if !remote {
			return spec.Embedded()
		}
		client, err := state.newAPIClientNoKey()
		if err != nil {
			return nil, err
		}
		return spec.Fetch(ctx, nil, client.BaseURL())
	}
	cmd.AddCommand(newAPIListCommand(state, loadSpec))
	cmd.AddCommand(newAPIDescribeCommand(state, loadSpec))
	cmd.AddCommand(newAPICallCommand(state, loadSpec))
	return cmd
}

type specLoader func(ctx context.Context) (*spec.Spec, error)

// apiListRow is one line of `strait api list`.
type apiListRow struct {
	ID         string   `json:"id"`
	Method     string   `json:"method"`
	Path       string   `json:"path"`
	Summary    string   `json:"summary"`
	Permission string   `json:"permission"`
	Tags       []string `json:"tags"`
}

func newAPIListCommand(state *appState, load specLoader) *cobra.Command {
	var filter string
	cmd := &cobra.Command{
		Use:   verbList,
		Short: "List the operations of the API",
		Long: `Lists every operation: its id, method, path, summary and the permission it needs.

--filter keeps the operations whose id, path, summary or tag holds the text
(case does not matter). Take an id to "strait api describe" and "strait api call".`,
		Example: "  strait api list --filter runs\n  strait api list --filter webhook --format json",
		Args:    usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			sp, err := load(cmd.Context())
			if err != nil {
				return err
			}
			rows := listOperations(sp, filter)
			return printDataColumns(state, rows, []string{"id", "method", "path", "summary"})
		},
	}
	cmd.Flags().StringVar(&filter, "filter", "", "keep operations whose id, path, summary or tag holds this text")
	return cmd
}

// listOperations returns the rows of `strait api list`: every operation, or those that hold filter.
func listOperations(sp *spec.Spec, filter string) []apiListRow {
	needle := strings.ToLower(strings.TrimSpace(filter))
	rows := []apiListRow{}
	ops := sp.Operations()
	for i := range ops {
		op := &ops[i]
		if needle != "" && !matches(op, needle) {
			continue
		}
		tags := op.Tags
		if tags == nil {
			tags = []string{}
		}
		rows = append(rows, apiListRow{ID: op.ID, Method: op.Method, Path: op.Path, Summary: op.Summary, Permission: op.Permission, Tags: tags})
	}
	return rows
}

func matches(op *spec.Operation, needle string) bool {
	fields := append([]string{op.ID, op.Path, op.Summary}, op.Tags...)
	return slices.ContainsFunc(fields, func(f string) bool { return strings.Contains(strings.ToLower(f), needle) })
}

func newAPIDescribeCommand(state *appState, load specLoader) *cobra.Command {
	return &cobra.Command{
		Use:   "describe <operation-id>",
		Short: "Describe an operation: parameters, request body schema and answers",
		Long: `Prints one operation with its parameters (name, place, type, required), the JSON Schema of its
request body and the schemas of its answers, with every reference resolved. The output is JSON.
The body of "strait api call" is checked against this schema before anything is sent.`,
		Example: "  strait api describe trigger-job",
		Args:    usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			sp, err := load(cmd.Context())
			if err != nil {
				return err
			}
			op, err := sp.Describe(args[0])
			if err != nil {
				return api.Usagef("run `strait api list --filter <text>`", "%v", err)
			}
			// A table of nested schemas says nothing: describe is JSON unless another format is asked for.
			if f := state.opts.outputFormat; f == "" || f == formatTable {
				state.opts.outputFormat = formatJSON
			}
			return printData(state, op)
		},
	}
}

// apiCallFlags are the flags of `strait api call`.
type apiCallFlags struct {
	params         []string
	fields         []string
	input          string
	paginate       bool
	idempotencyKey string
	reveal         bool
}

func newAPICallCommand(state *appState, load specLoader) *cobra.Command {
	var flags apiCallFlags
	cmd := &cobra.Command{
		Use:   "call <operation-id>",
		Short: "Call an operation by id and print its JSON answer",
		Long: `Calls one operation of the API, checks the body against its schema first, and prints the answer.

  -p name=value    a path, query or header parameter; repeat it for an array
  -f field=value   a field of the JSON body; a dotted name nests (retry_policy.max_attempts=3);
                   a value is JSON when the schema does not say string (true, 3, {"a":1})
  --input file|-   the JSON body from a file or from stdin; -f fields are merged over it
  --paginate       follow next_cursor and print every item as one array
  --idempotency-key  send Idempotency-Key, so a repeat does not do the work twice

The answer is redacted: a key or secret is replaced unless --reveal is given. Use --reveal for
the one answer that carries a new key, such as create-api-key.`,
		Example: `  strait api call get-run -p run_id=run_01H
  strait api call trigger-job -p job_id=job_01H -f payload='{"a":1}' --idempotency-key 7f3
  strait api call list-runs -p status=failed --paginate
  echo '{"name":"qa","slug":"qa"}' | strait api call create-environment --input -`,
		Args: usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return state.runAPICall(cmd.Context(), load, args[0], flags)
		},
	}
	cmd.Flags().StringArrayVarP(&flags.params, "param", "p", nil, "parameter as name=value (path, query or header); repeatable")
	cmd.Flags().StringArrayVarP(&flags.fields, "field", "f", nil, "body field as name=value; a dotted name nests; repeatable")
	cmd.Flags().StringVar(&flags.input, "input", "", "JSON body from a file, or - for stdin")
	cmd.Flags().BoolVar(&flags.paginate, "paginate", false, "follow next_cursor and print every item")
	cmd.Flags().StringVar(&flags.idempotencyKey, "idempotency-key", "", "send this Idempotency-Key")
	cmd.Flags().BoolVar(&flags.reveal, "reveal", false, "do not redact keys and secrets in the answer")
	return needsKey(cmd)
}

// runAPICall describes operation id, builds its input from flags, calls it and prints the answer.
func (s *appState) runAPICall(ctx context.Context, load specLoader, id string, flags apiCallFlags) error {
	if strings.Contains(id, "/") || strings.Contains(id, "://") || strings.Contains(id, ".") {
		return api.Usagef("list the operations with `strait api list`", "api call takes an operation id, never a URL or a path (got %q)", id)
	}
	sp, err := load(ctx)
	if err != nil {
		return err
	}
	op, err := sp.Describe(id)
	if err != nil {
		return api.Usagef("run `strait api list --filter <text>`", "%v", err)
	}
	in, err := s.callInput(op, flags.params, flags.fields, flags.input)
	if err != nil {
		return err
	}
	client, err := s.clientFor(op)
	if err != nil {
		return err
	}
	if flags.idempotencyKey != "" {
		ctx = api.WithIdempotencyKey(ctx, flags.idempotencyKey)
	}
	s.reveal = flags.reveal

	var data any
	if flags.paginate {
		data, err = collectPages(ctx, client, sp, id, in)
	} else {
		data, err = callOnce(ctx, client, sp, id, in)
	}
	if err != nil {
		return err
	}
	return printData(s, data)
}

// collectPages follows next_cursor and returns every item as one array.
func collectPages(ctx context.Context, client *api.Client, sp *spec.Spec, id string, in api.CallInput) ([]any, error) {
	items := []any{}
	for item, perr := range client.CallPages(ctx, sp, id, in) {
		if perr != nil {
			return nil, explainFailure(ctx, client, perr)
		}
		var decoded any
		if uerr := json.Unmarshal(item, &decoded); uerr != nil {
			return nil, fmt.Errorf("decode item: %w", uerr)
		}
		items = append(items, decoded)
	}
	return items, nil
}

// callOnce makes one call and returns its body, or the status when the answer has none.
func callOnce(ctx context.Context, client *api.Client, sp *spec.Spec, id string, in api.CallInput) (any, error) {
	res, err := client.Call(ctx, sp, id, in)
	if err != nil {
		return nil, explainFailure(ctx, client, err)
	}
	if res.Status == noContent || len(res.Body) == 0 {
		return map[string]any{fieldStatus: res.Status}, nil
	}
	return res.Body, nil
}

// clientFor builds the client for op: an operation that needs no permission
// (the device-code flow, health) is called without a key.
func (s *appState) clientFor(op spec.Operation) (*api.Client, error) {
	if op.Permission == "none" && s.opts.apiKey == "" {
		return s.newAPIClientNoKey()
	}
	return s.newAPIClient()
}

// explainFailure returns err, or, when the failure looks like a CLI and server
// that do not match (a 404, a 400 or an answer that is no Strait error), the
// upgrade message of the server's /health when it has one.
func explainFailure(ctx context.Context, client *api.Client, err error) error {
	var apiErr *api.Error
	if !errors.As(err, &apiErr) {
		return err
	}
	switch apiErr.Status {
	case http.StatusBadRequest, http.StatusNotFound, http.StatusUnprocessableEntity:
	default:
		if apiErr.Code != api.CodeUnexpected {
			return err
		}
	}
	if upgrade := client.CheckVersion(ctx, version); upgrade != nil {
		return upgrade
	}
	return err
}

// callInput turns the flags of `api call` into an api.CallInput.
func (s *appState) callInput(op spec.Operation, params, fields []string, input string) (api.CallInput, error) {
	in := api.CallInput{}
	var err error
	if in.Params, err = parseParams(params); err != nil {
		return in, err
	}
	body := map[string]any{}
	hasBody := false
	if input != "" {
		raw, err := s.readInput(input)
		if err != nil {
			return in, err
		}
		trimmed := bytes.TrimSpace(raw)
		if len(fields) == 0 {
			in.Body = trimmed
			return in, nil
		}
		if err := json.Unmarshal(trimmed, &body); err != nil {
			return in, api.Usagef("--input must hold a JSON object to merge -f fields into it", "--input is not a JSON object: %v", err)
		}
		hasBody = true
	}
	if len(fields) > 0 {
		if err := mergeFields(body, describedProperties(op), fields); err != nil {
			return in, err
		}
		hasBody = true
	}
	if hasBody {
		data, err := json.Marshal(body)
		if err != nil {
			return in, fmt.Errorf("encode body: %w", err)
		}
		in.Body = data
	}
	return in, nil
}

// parseParams groups the -p name=value flags by name.
func parseParams(params []string) (map[string][]string, error) {
	out := map[string][]string{}
	for _, p := range params {
		name, value, ok := strings.Cut(p, "=")
		if !ok || name == "" {
			return nil, api.Usagef("write it as -p name=value", "parameter %q is not name=value", p)
		}
		out[name] = append(out[name], value)
	}
	return out, nil
}

// mergeFields sets every -f name=value of fields in body, typed by the schema.
func mergeFields(body map[string]any, schema map[string]string, fields []string) error {
	for _, f := range fields {
		name, value, ok := strings.Cut(f, "=")
		if !ok || name == "" {
			return api.Usagef("write it as -f name=value", "field %q is not name=value", f)
		}
		setField(body, name, fieldValue(schema, name, value))
	}
	return nil
}

func (s *appState) readInput(input string) ([]byte, error) {
	if input == stdinMarker {
		if f, ok := s.in().(*os.File); ok && fileIsTerminal(f) {
			return nil, api.Usagef("pipe the body in, or pass a file: --input body.json", "--input - reads stdin, but stdin is a terminal")
		}
		data, err := io.ReadAll(io.LimitReader(s.in(), maxInputBytes))
		if err != nil {
			return nil, fmt.Errorf("read stdin: %w", err)
		}
		return data, nil
	}
	data, err := os.ReadFile(input)
	if err != nil {
		return nil, api.Usagef("check the path", "read --input %s: %v", input, errors.Unwrap(err))
	}
	return data, nil
}

const maxInputBytes = 64 << 20

// describedProperties returns the top-level property types of the request schema of op.
func describedProperties(op spec.Operation) map[string]string {
	types := map[string]string{}
	var schema struct {
		Properties map[string]struct {
			Type any `json:"type"`
		} `json:"properties"`
	}
	if json.Unmarshal(op.RequestSchema, &schema) != nil {
		return types
	}
	for name, p := range schema.Properties {
		if t, ok := p.Type.(string); ok {
			types[name] = t
		}
	}
	return types
}

// fieldValue types the value of -f name=value: a string where the schema says
// string, else JSON when it parses as JSON, else a string.
func fieldValue(types map[string]string, name, value string) any {
	top, _, _ := strings.Cut(name, ".")
	if types[top] == "string" && !strings.Contains(name, ".") {
		return value
	}
	var v any
	dec := json.NewDecoder(strings.NewReader(value))
	dec.UseNumber()
	if err := dec.Decode(&v); err == nil && !dec.More() {
		return v
	}
	return value
}

// setField sets a dotted name in body, creating the objects on the way.
func setField(body map[string]any, name string, value any) {
	parts := strings.Split(name, ".")
	cur := body
	for _, part := range parts[:len(parts)-1] {
		next, ok := cur[part].(map[string]any)
		if !ok {
			next = map[string]any{}
			cur[part] = next
		}
		cur = next
	}
	cur[parts[len(parts)-1]] = value
}
