package main

import (
	"context"

	"github.com/spf13/cobra"

	"github.com/strait-dev/cli/internal/api"
	"github.com/strait-dev/cli/internal/api/gen"
)

func newDeadLettersCommand(state *appState) *cobra.Command {
	cmd := groupCommand("dead-letters", "List, replay and purge the runs that used every attempt")
	cmd.AddCommand(newDeadLettersListCommand(state), newDeadLettersReplayCommand(state), newDeadLettersPurgeCommand(state))
	return needsKey(cmd)
}

func newDeadLettersListCommand(state *appState) *cobra.Command {
	var (
		pf       pageFlags
		kind     string
		targetID string
		reason   string
	)
	cmd := &cobra.Command{
		Use:     verbList,
		Short:   "List dead-letter runs",
		Example: "  strait dead-letters list --kind workflow\n  strait dead-letters list --target-id job_01H --all",
		Args:    usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := pf.check(); err != nil {
				return err
			}
			if kind != "" {
				if err := oneOf("kind", kind, kindJob, kindWorkflow); err != nil {
					return err
				}
			}
			client, err := state.newAPIClient()
			if err != nil {
				return err
			}
			l := lister{columns: append(append([]string{}, runColumns...), "failure_reason"), project: projectRun}
			l.fetch = deadLettersFetcher(client, &pf, kind, targetID, reason)
			return l.run(cmd.Context(), state, &pf)
		},
	}
	pf.add(cmd)
	cmd.Flags().StringVar(&kind, "kind", "", "only dead letters of this kind: job, workflow")
	cmd.Flags().StringVar(&targetID, "target-id", "", "only the dead letters of this job or workflow id")
	cmd.Flags().StringVar(&reason, "failure-reason", "", "only runs whose last attempt failed for this reason")
	return cmd
}

// deadLettersFetcher returns the page fetch of `strait dead-letters list`.
func deadLettersFetcher(client *api.Client, pf *pageFlags, kind, targetID, reason string) func(context.Context, string) (api.Page[map[string]any], error) {
	return func(ctx context.Context, cursor string) (api.Page[map[string]any], error) {
		params := &gen.ListDeadLettersParams{TargetId: api.Ptr(targetID), FailureReason: api.Ptr(reason), Limit: pf.limitParam(), Cursor: api.Ptr(cursor)}
		if kind != "" {
			k := gen.ListDeadLettersParamsKind(kind)
			params.Kind = &k
		}
		res, err := client.ListDeadLettersWithResponse(ctx, params)
		if err != nil {
			return api.Page[map[string]any]{}, err
		}
		body, err := need(res.JSON200, "list-dead-letters")
		if err != nil {
			return api.Page[map[string]any]{}, err
		}
		return pageFrom(body.Data, body.HasMore, body.NextCursor)
	}
}

func newDeadLettersReplayCommand(state *appState) *cobra.Command {
	var rf replayFlags
	cmd := &cobra.Command{
		Use:   "replay <run-id>",
		Short: "Replay a dead-letter run as a new run",
		Long: `Makes a new run of a dead-letter run, with the same input, and prints it. A dead letter is replayed once: a
second replay answers 409 with the id of the first. It is "strait runs replay" for a run in dead_letter.`,
		Example: "  strait dead-letters replay run_01HX8BQNP4",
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

func newDeadLettersPurgeCommand(state *appState) *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "purge <run-id>",
		Short: "Delete a dead-letter run for good",
		Long: `Hard-deletes a dead-letter run. It cannot be undone. On a terminal the command asks first; without a terminal
it refuses unless --yes is given (exit 3, with the hint).`,
		Example: "  strait dead-letters purge run_01HX8BQNP4 --yes",
		Args:    usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireConfirmation(state, "purge dead letter "+args[0]+" for good?", yes); err != nil {
				return err
			}
			client, err := state.newAPIClient()
			if err != nil {
				return err
			}
			res, err := client.PurgeDeadLetterWithResponse(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			ack, err := need(res.JSON200, "purge-dead-letter")
			if err != nil {
				return err
			}
			return printData(state, ack)
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "confirm the purge without asking")
	return cmd
}
