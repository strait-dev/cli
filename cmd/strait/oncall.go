package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/strait-dev/cli/internal/api"
	"github.com/strait-dev/cli/internal/api/gen"
	"github.com/strait-dev/cli/internal/runwatch"
	"github.com/strait-dev/cli/internal/styles"
)

const (
	defaultPageSize     = 50
	defaultPollInterval = 2 * time.Second
	logPageSize         = 100
)

// newOnCallCommands builds the commands for the person on call: runs, trigger,
// events, dead-letters and approvals. They are thin: each reads its flags, calls
// the typed client and prints.
func newOnCallCommands(state *appState) []*cobra.Command {
	return []*cobra.Command{
		newRunsCommand(state),
		newTriggerCommand(state),
		newEventsCommand(state),
		newDeadLettersCommand(state),
		newApprovalsCommand(state),
	}
}

// pageFlags are the flags of every list command.
type pageFlags struct {
	limit  int
	all    bool
	cursor string
}

func (p *pageFlags) add(cmd *cobra.Command) {
	cmd.Flags().IntVar(&p.limit, "limit", defaultPageSize, "items per page")
	cmd.Flags().BoolVar(&p.all, "all", false, "follow next_cursor and print every item")
	cmd.Flags().StringVar(&p.cursor, "cursor", "", "continue after this next_cursor")
}

func (p *pageFlags) check() error {
	if p.limit <= 0 {
		return &api.UsageError{Message: "--limit must be a positive number", Field: "limit", Hint: "use --limit 50, or --all for every item"}
	}
	if p.all && p.cursor != "" {
		return &api.UsageError{Message: "--all and --cursor cannot be used together", Field: "cursor", Hint: "drop --cursor to read every page from the start"}
	}
	return nil
}

func (p *pageFlags) limitParam() *string { return api.Ptr(strconv.Itoa(p.limit)) }

// lister reads and prints one list: how to fetch a page, which columns the table has,
// and how a row looks in the table.
type lister struct {
	fetch   func(ctx context.Context, cursor string) (api.Page[map[string]any], error)
	columns []string
	project func(map[string]any) map[string]any
}

func (l lister) run(ctx context.Context, state *appState, pf *pageFlags) error {
	items, hasMore, next, err := l.read(ctx, pf)
	if err != nil {
		return err
	}
	switch {
	case state.opts.quiet, state.opts.outputFormat == "csv", state.opts.outputFormat == "jsonl":
		// csv and jsonl print one item per line, not the page around them.
		return printData(state, items)
	case useTable(state):
		if hasMore {
			styles.Fprintln(state.errOut(), styles.Muted("more: --cursor "+next+" (or --all)"))
		}
		return printDataColumns(state, l.rows(items), l.columns)
	}
	out := map[string]any{"data": items, "has_more": hasMore}
	if next != "" {
		out["next_cursor"] = next
	}
	return printData(state, out)
}

// read fetches the page asked for, or every page with --all.
func (l lister) read(ctx context.Context, pf *pageFlags) (items []map[string]any, hasMore bool, next string, err error) {
	if pf.all {
		items, err = api.Collect(api.Pages(ctx, l.fetch), 0)
	} else {
		var page api.Page[map[string]any]
		page, err = l.fetch(ctx, pf.cursor)
		items, hasMore, next = page.Items, page.HasMore, page.NextCursor
	}
	if err != nil {
		return nil, false, "", err
	}
	if items == nil {
		items = []map[string]any{}
	}
	return items, hasMore, next, nil
}

// rows are the items as the table shows them: the compact row of each when the lister has one.
func (l lister) rows(items []map[string]any) []map[string]any {
	if l.project == nil {
		return items
	}
	rows := make([]map[string]any, len(items))
	for i, it := range items {
		rows[i] = l.project(it)
	}
	return rows
}

// useTable reports whether the output is the compact table: on a terminal, or when --format named a table.
func useTable(state *appState) bool {
	if state.opts.quiet {
		return false
	}
	f := state.renderFormat()
	return f == formatTable || f == formatWide
}

// printOne prints one object: the compact row on a terminal, everything otherwise.
func printOne(state *appState, v any, columns []string, project func(map[string]any) map[string]any) error {
	if !useTable(state) || project == nil {
		return printData(state, v)
	}
	m, err := toMap(v)
	if err != nil {
		return err
	}
	return printDataColumns(state, project(m), columns)
}

// toMap and toMaps turn the generated types into generic JSON values, so a page of any
// kind prints every field the server sent and a table can pick its columns.
func toMap(v any) (map[string]any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encode answer: %w", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("decode answer: %w", err)
	}
	return m, nil
}

// pageFrom adapts the data, has_more and next_cursor of a generated page to an api.Page.
func pageFrom(data any, hasMore bool, next *string) (api.Page[map[string]any], error) {
	raw, err := json.Marshal(data)
	if err != nil {
		return api.Page[map[string]any]{}, fmt.Errorf("encode page: %w", err)
	}
	var items []map[string]any
	if err := json.Unmarshal(raw, &items); err != nil {
		return api.Page[map[string]any]{}, fmt.Errorf("decode page: %w", err)
	}
	return api.Page[map[string]any]{Items: items, HasMore: hasMore, NextCursor: api.Deref(next)}, nil
}

// unexpected is the error of a 2xx answer that is not the one the operation documents.
func unexpected(operation string) error {
	return &api.Error{
		Code: api.CodeUnexpected, Message: operation + " answered with a body the CLI does not know",
		Hint: "run `strait version --check-server`: the CLI may be older than the server",
	}
}

func need[T any](p *T, operation string) (*T, error) {
	if p == nil {
		return nil, unexpected(operation)
	}
	return p, nil
}

// runSource lets runwatch read runs through the typed client.
type runSource struct{ client *api.Client }

func (s runSource) Run(ctx context.Context, id string) (*gen.Run, error) {
	res, err := s.client.GetRunWithResponse(ctx, id)
	if err != nil {
		return nil, err
	}
	return need(res.JSON200, "get-run")
}

// runColumns are the columns of a run in a table.
var runColumns = []string{"id", "kind", fieldTarget, fieldStatus, fieldAttempt, fieldCreatedAt}

// projectRun is the compact row of a run: the target as kind:id.
func projectRun(m map[string]any) map[string]any {
	row := map[string]any{}
	for _, k := range []string{"id", "kind", fieldStatus, fieldAttempt, fieldCreatedAt, "finished_at", "failure_reason", "error"} {
		if v, ok := m[k]; ok {
			row[k] = v
		}
	}
	if t, ok := m[fieldTarget].(map[string]any); ok {
		row[fieldTarget] = fmt.Sprintf("%v:%v", t["kind"], t["id"])
	}
	return row
}

// waitOptions are the flags of a command that waits for a run.
type waitOptions struct {
	interval time.Duration
	timeout  time.Duration
}

func (w *waitOptions) add(cmd *cobra.Command) {
	cmd.Flags().DurationVar(&w.timeout, "timeout", 0, "stop waiting after this long and exit 10 (default: wait until the run ends)")
	cmd.Flags().DurationVar(&w.interval, "interval", defaultPollInterval, "time between two reads of the run")
}

func (w *waitOptions) check() error {
	if w.timeout < 0 || w.interval <= 0 {
		return &api.UsageError{Message: "--timeout must not be negative and --interval must be positive", Field: "interval", Hint: "use a duration such as 30s or 5m"}
	}
	return nil
}

// progress reports each change of status of a run: a styled line on stderr on a terminal,
// and, when toStdout is set and stdout is no terminal, one JSON object per line on stdout.
type progress struct {
	state    *appState
	toStdout bool
	last     gen.RunStatus
}

func (p *progress) poll(_ context.Context, run *gen.Run) error {
	if run.Status == p.last {
		return nil
	}
	p.last = run.Status
	if p.state.stdoutIsTTY() {
		styles.Fprintln(p.state.errOut(), run.Id+"  "+styles.Status(string(run.Status)))
		return nil
	}
	if !p.toStdout {
		return nil
	}
	line := map[string]any{fieldRunID: run.Id, "status": run.Status, "at": time.Now().UTC().Format(time.RFC3339)}
	if run.Attempt != nil {
		line[fieldAttempt] = *run.Attempt
	}
	raw, err := json.Marshal(line)
	if err != nil {
		return fmt.Errorf("encode status change: %w", err)
	}
	_, err = fmt.Fprintln(p.state.out(), string(raw))
	return err
}

// waitForRun waits for run id to end. A wait that runs out is the error wait_timeout (exit 10).
func waitForRun(ctx context.Context, client *api.Client, id string, w waitOptions, onPoll func(context.Context, *gen.Run) error) (*gen.Run, error) {
	run, err := runwatch.Watch(ctx, runSource{client}, id, runwatch.Options{Interval: w.interval, Timeout: w.timeout, OnPoll: onPoll})
	if errors.Is(err, runwatch.ErrTimeout) {
		return run, &api.Error{
			Code: api.CodeWaitTimeout, Message: err.Error(),
			Hint: "the run is still going: read it with `strait runs get " + id + "`, or wait longer with --timeout",
		}
	}
	return run, err
}

// finishRun prints the final run and, when it did not succeed, ends with exit 9 and a line on stderr.
func finishRun(state *appState, run *gen.Run) error {
	if err := printOne(state, run, runColumns, projectRun); err != nil {
		return err
	}
	if !runwatch.Failed(run.Status) {
		return nil
	}
	msg := fmt.Sprintf("run %s ended %s", run.Id, run.Status)
	if run.Error != nil && *run.Error != "" {
		msg += ": " + *run.Error
	}
	return &api.ExitError{
		Code: ExitRunFailed, Message: msg, Printed: true,
		Hint: "read why with `strait runs steps " + run.Id + "` and `strait runs logs " + run.Id + "`, then `strait runs replay " + run.Id + " --from start`",
	}
}

// oneOf makes a usage error for a flag value that is not in values.
func oneOf(flag, value string, values ...string) error {
	if slices.Contains(values, value) {
		return nil
	}
	return &api.UsageError{
		Message: fmt.Sprintf("--%s %q is not one of %s", flag, value, strings.Join(values, ", ")),
		Field:   flag, Hint: "use one of: " + strings.Join(values, ", "),
	}
}

// runStatuses are the 11 statuses of a run.
var runStatuses = []string{"scheduled", "queued", "running", "waiting", "paused", "completed", "failed", "timed_out", "expired", "canceled", "dead_letter"}
