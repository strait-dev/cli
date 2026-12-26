package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/strait-dev/cli/internal/api"
	"github.com/strait-dev/cli/internal/api/gen"
	"github.com/strait-dev/cli/internal/styles"
)

var runKinds = []string{kindJob, "pipeline", kindWorkflow}

func newRunsCommand(state *appState) *cobra.Command {
	cmd := groupCommand("runs", "Find, read, cancel and replay runs")
	cmd.Long = `A run is one execution of a job, a pipeline or a workflow. Every run has a kind, a target and one of
11 statuses: scheduled, queued, running, waiting, paused, completed, failed, timed_out, expired, canceled,
dead_letter. The last six end a run.

Waiting commands (runs watch --until-done, trigger --wait) print the final run on stdout and exit 0 when it
completed, 9 when it ended failed, dead_letter, timed_out, canceled or expired, and 10 when --timeout ran out.`
	cmd.AddCommand(
		newRunsListCommand(state), newRunsGetCommand(state), newRunsStepsCommand(state), newRunsLogsCommand(state),
		newRunsWatchCommand(state), newRunsCancelCommand(state), newRunsReplayCommand(state),
	)
	return needsKey(cmd)
}

func newRunsListCommand(state *appState) *cobra.Command {
	var (
		pf       pageFlags
		statuses []string
		targetID string
		kind     string
		topLevel bool
	)
	cmd := &cobra.Command{
		Use:   verbList,
		Short: "List runs, newest first",
		Long: `Lists runs. Filter by --status (repeat it for several), --kind, --target-id (a job, pipeline or workflow id) and
--top-level (runs that no other run started). A page ends with next_cursor: pass it as --cursor, or use --all.`,
		Example: "  strait runs list --status failed --status dead_letter\n  strait runs list --target-id wf_01H --limit 10\n  strait runs list --status running --all --format json",
		Args:    usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := pf.check(); err != nil {
				return err
			}
			for _, s := range statuses {
				if err := oneOf("status", s, runStatuses...); err != nil {
					return err
				}
			}
			if kind != "" {
				if err := oneOf("kind", kind, runKinds...); err != nil {
					return err
				}
			}
			client, err := state.newAPIClient()
			if err != nil {
				return err
			}
			l := lister{columns: runColumns, project: projectRun}
			l.fetch = runsFetcher(client, &pf, runFilter{statuses: statuses, targetID: targetID, kind: kind, topLevel: topLevel})
			return l.run(cmd.Context(), state, &pf)
		},
	}
	pf.add(cmd)
	cmd.Flags().StringArrayVar(&statuses, "status", nil, "only runs with this status: "+strings.Join(runStatuses, ", ")+"; repeat for several")
	cmd.Flags().StringVar(&targetID, "target-id", "", "only the runs of this job, pipeline or workflow id")
	cmd.Flags().StringVar(&kind, "kind", "", "only runs of this kind: "+strings.Join(runKinds, ", "))
	cmd.Flags().BoolVar(&topLevel, "top-level", false, "only runs that no other run started")
	return cmd
}

// runFilter is what `strait runs list` keeps.
type runFilter struct {
	statuses []string
	targetID string
	kind     string
	topLevel bool
}

// runsFetcher returns the page fetch of `strait runs list`.
func runsFetcher(client *api.Client, pf *pageFlags, f runFilter) func(context.Context, string) (api.Page[map[string]any], error) {
	return func(ctx context.Context, cursor string) (api.Page[map[string]any], error) {
		params := &gen.ListRunsParams{TargetId: api.Ptr(f.targetID), Limit: pf.limitParam(), Cursor: api.Ptr(cursor)}
		if f.kind != "" {
			k := gen.ListRunsParamsKind(f.kind)
			params.Kind = &k
		}
		if f.topLevel {
			params.TopLevel = &f.topLevel
		}
		switch len(f.statuses) {
		case 0:
		case 1:
			params.Status = &f.statuses[0]
		default:
			params.Statuses = &f.statuses
		}
		res, err := client.ListRunsWithResponse(ctx, params)
		if err != nil {
			return api.Page[map[string]any]{}, err
		}
		body, err := need(res.JSON200, "list-runs")
		if err != nil {
			return api.Page[map[string]any]{}, err
		}
		return pageFrom(body.Data, body.HasMore, body.NextCursor)
	}
}

func newRunsGetCommand(state *appState) *cobra.Command {
	return &cobra.Command{
		Use:   "get <run-id>",
		Short: "Print one run",
		Long: `Prints one run. On a terminal it is one row: the id, kind, target, status, attempt and creation time.
Off a terminal, or with --format json or yaml, it is the whole run: its payload, result and error too.`,
		Example: "  strait runs get run_01HX8BQNP4\n  strait runs get run_01HX8BQNP4 --format json",
		Args:    usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := state.newAPIClient()
			if err != nil {
				return err
			}
			run, err := runSource{client}.Run(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			return printOne(state, run, runColumns, projectRun)
		},
	}
}

func newRunsStepsCommand(state *appState) *cobra.Command {
	var pf pageFlags
	cmd := &cobra.Command{
		Use:     "steps <run-id>",
		Short:   "List the steps of a run with their status, attempt and error",
		Example: "  strait runs steps run_01HX8BQNP4 --all",
		Args:    usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := pf.check(); err != nil {
				return err
			}
			client, err := state.newAPIClient()
			if err != nil {
				return err
			}
			l := lister{columns: []string{"step_ref", fieldStatus, fieldAttempt, "started_at", "finished_at", "error"}}
			l.fetch = stepsFetcher(client, &pf, args[0])
			return l.run(cmd.Context(), state, &pf)
		},
	}
	pf.add(cmd)
	return cmd
}

// stepsFetcher returns the page fetch of `strait runs steps`.
func stepsFetcher(client *api.Client, pf *pageFlags, runID string) func(context.Context, string) (api.Page[map[string]any], error) {
	return func(ctx context.Context, cursor string) (api.Page[map[string]any], error) {
		res, err := client.ListRunStepsWithResponse(ctx, runID, &gen.ListRunStepsParams{Limit: pf.limitParam(), Cursor: api.Ptr(cursor)})
		if err != nil {
			return api.Page[map[string]any]{}, err
		}
		body, err := need(res.JSON200, "list-run-steps")
		if err != nil {
			return api.Page[map[string]any]{}, err
		}
		return pageFrom(body.Data, body.HasMore, body.NextCursor)
	}
}

// logColumns are the columns of the event log of a run in a table.
var logColumns = []string{fieldCreatedAt, "level", "type", fieldMessage}

func newRunsLogsCommand(state *appState) *cobra.Command {
	var (
		pf     pageFlags
		follow bool
		level  string
		wait   waitOptions
	)
	cmd := &cobra.Command{
		Use:   "logs <run-id>",
		Short: "Print the log lines and events of a run; --follow waits for more until the run ends",
		Long: `Prints the events of a run (log lines, status changes, step results) from the run's event log, oldest first.

With --follow the command keeps reading the event log and prints each new event once, until the run reaches a
final status, then exits 0. On a terminal each event is a line on stderr; otherwise each event is one JSON
object per line on stdout. Without --follow the answer is one page, or every event with --all.`,
		Example: "  strait runs logs run_01HX8BQNP4\n  strait runs logs run_01HX8BQNP4 --follow\n  strait runs logs run_01HX8BQNP4 --level error --all",
		Args:    usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := pf.check(); err != nil {
				return err
			}
			if err := wait.check(); err != nil {
				return err
			}
			client, err := state.newAPIClient()
			if err != nil {
				return err
			}
			fetch := func(size *string) func(context.Context, string) (api.Page[map[string]any], error) {
				return eventsFetcher(client, args[0], level, size)
			}
			if follow {
				return followLogs(cmd.Context(), state, client, args[0], wait, fetch(api.Ptr(strconv.Itoa(logPageSize))))
			}
			return lister{fetch: fetch(pf.limitParam()), columns: logColumns}.run(cmd.Context(), state, &pf)
		},
	}
	pf.add(cmd)
	wait.add(cmd)
	cmd.Flags().BoolVar(&follow, "follow", false, "keep reading until the run ends")
	cmd.Flags().StringVar(&level, "level", "", "only events of this level, such as error")
	return cmd
}

// eventsFetcher returns the page fetch of the event log of run id, size events a page.
func eventsFetcher(client *api.Client, id, level string, size *string) func(context.Context, string) (api.Page[map[string]any], error) {
	return func(ctx context.Context, cursor string) (api.Page[map[string]any], error) {
		res, err := client.ListRunEventsWithResponse(ctx, id, &gen.ListRunEventsParams{
			Level: api.Ptr(level), Limit: size, Cursor: api.Ptr(cursor),
		})
		if err != nil {
			return api.Page[map[string]any]{}, err
		}
		body, err := need(res.JSON200, "list-run-events")
		if err != nil {
			return api.Page[map[string]any]{}, err
		}
		return pageFrom(body.Data, body.HasMore, body.NextCursor)
	}
}

// logFollower prints each event of a run once, however often the log is read again.
type logFollower struct {
	state *appState
	fetch func(context.Context, string) (api.Page[map[string]any], error)
	seen  map[string]bool
	tty   bool
}

// emit reads the whole event log and prints the events it has not printed yet, oldest first.
func (f *logFollower) emit(ctx context.Context, _ *gen.Run) error {
	events, err := api.Collect(api.Pages(ctx, f.fetch), 0)
	if err != nil {
		return err
	}
	slices.SortStableFunc(events, func(a, b map[string]any) int {
		return strings.Compare(fmt.Sprint(a[fieldCreatedAt]), fmt.Sprint(b[fieldCreatedAt]))
	})
	for _, ev := range events {
		key := fmt.Sprint(ev["id"])
		if f.seen[key] {
			continue
		}
		f.seen[key] = true
		if err := f.print(ev); err != nil {
			return err
		}
	}
	return nil
}

// print writes one event: a styled line on stderr on a terminal, one JSON object on stdout otherwise.
func (f *logFollower) print(ev map[string]any) error {
	if f.tty {
		styles.Fprintln(f.state.errOut(), fmt.Sprintf("%v  %s  %v", ev[fieldCreatedAt], styles.LogLevel(fmt.Sprint(ev["level"])), ev[fieldMessage]))
		return nil
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("encode event: %w", err)
	}
	if _, err := fmt.Fprintln(f.state.out(), string(raw)); err != nil {
		return fmt.Errorf("write event: %w", err)
	}
	return nil
}

// followLogs prints every event of the run once, polling the event log until the run is final.
func followLogs(ctx context.Context, state *appState, client *api.Client, id string, wait waitOptions, fetch func(context.Context, string) (api.Page[map[string]any], error)) error {
	f := &logFollower{state: state, fetch: fetch, seen: map[string]bool{}, tty: state.stdoutIsTTY()}
	_, err := waitForRun(ctx, client, id, wait, f.emit)
	return err
}

func newRunsWatchCommand(state *appState) *cobra.Command {
	var (
		untilDone bool
		wait      waitOptions
	)
	cmd := &cobra.Command{
		Use:   "watch <run-id>",
		Short: "Print each status change of a run until it ends; --until-done returns the final run",
		Long: `Reads the run every --interval and stops when it reaches a final status (completed, failed, timed_out,
expired, canceled, dead_letter).

Without --until-done the command reports status changes as they happen (a styled line on stderr on a terminal,
one JSON object per line on stdout otherwise) and exits 0 at the end.

With --until-done nothing is printed on stdout until the end: then the final run, as one JSON document. The
exit code says how it ended: 0 completed; 9 failed, dead_letter, timed_out, canceled or expired (the reason is
on stderr); 10 when --timeout ran out first and the run is still going (the JSON error names the next command).`,
		Example: "  strait runs watch run_01HX8BQNP4\n  strait runs watch run_01HX8BQNP4 --until-done --timeout 10m",
		Args:    usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := wait.check(); err != nil {
				return err
			}
			client, err := state.newAPIClient()
			if err != nil {
				return err
			}
			p := &progress{state: state, toStdout: !untilDone}
			run, err := waitForRun(cmd.Context(), client, args[0], wait, p.poll)
			if err != nil {
				return err
			}
			if untilDone {
				return finishRun(state, run)
			}
			return nil
		},
	}
	wait.add(cmd)
	cmd.Flags().BoolVar(&untilDone, "until-done", false, "print only the final run, and exit 9 when it did not complete")
	return cmd
}

func newRunsCancelCommand(state *appState) *cobra.Command {
	var reason string
	cmd := &cobra.Command{
		Use:     "cancel <run-id>",
		Short:   "Cancel a run that has not ended",
		Example: "  strait runs cancel run_01HX8BQNP4 --reason \"wrong payload\"",
		Args:    usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := state.newAPIClient()
			if err != nil {
				return err
			}
			res, err := client.CancelRunWithResponse(cmd.Context(), args[0], gen.CancelRunJSONRequestBody{Reason: api.Ptr(reason)})
			if err != nil {
				return err
			}
			run, err := need(res.JSON200, "cancel-run")
			if err != nil {
				return err
			}
			return printOne(state, run, runColumns, projectRun)
		},
	}
	cmd.Flags().StringVar(&reason, "reason", "", "why the run is canceled; stored as the run's error")
	return cmd
}

// replayFlags are the flags of a command that replays a run.
type replayFlags struct {
	from string
	step string
}

func (r *replayFlags) add(cmd *cobra.Command) {
	cmd.Flags().StringVar(&r.from, "from", "start", "where to start: start (everything again), unfinished (keep the steps that completed) or step (from --step)")
	cmd.Flags().StringVar(&r.step, "step", "", "the step_ref to start from; only with --from step")
}

func (r *replayFlags) check() error {
	if err := oneOf("from", r.from, "start", "unfinished", kindStep); err != nil {
		return err
	}
	switch {
	case r.from == kindStep && r.step == "":
		return &api.UsageError{Message: "--from step needs --step <step_ref>", Field: "step", Hint: "list the steps with `strait runs steps <run-id>`"}
	case r.from != kindStep && r.step != "":
		return &api.UsageError{Message: "--step only goes with --from step", Field: "step", Hint: "add --from step, or drop --step"}
	}
	return nil
}

// replay makes a new run of run id and prints it.
func (r *replayFlags) replay(ctx context.Context, state *appState, id string) error {
	client, err := state.newAPIClient()
	if err != nil {
		return err
	}
	res, err := client.ReplayRunWithResponse(ctx, id, gen.ReplayRunJSONRequestBody{From: gen.ReplayRunRequestFrom(r.from), Step: api.Ptr(r.step)})
	if err != nil {
		return err
	}
	run, err := need(res.JSON201, "replay-run")
	if err != nil {
		return err
	}
	return printOne(state, run, runColumns, projectRun)
}

func newRunsReplayCommand(state *appState) *cobra.Command {
	var rf replayFlags
	cmd := &cobra.Command{
		Use:   "replay <run-id>",
		Short: "Run an ended run again, with the same input, as a new run",
		Long: `Makes a new run of what an ended run executed and prints it; replay_of_run_id links the two. A run that has
not ended answers 409. --from start runs everything again, --from unfinished keeps the results of the steps that
completed, --from step --step <ref> starts at one step.`,
		Example: "  strait runs replay run_01HX8BQNP4 --from start\n  strait runs replay run_01HX8BQNP4 --from step --step charge-card",
		Args:    usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := rf.check(); err != nil {
				return err
			}
			return rf.replay(cmd.Context(), state, args[0])
		},
	}
	rf.add(cmd)
	return cmd
}
