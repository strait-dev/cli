package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/strait-dev/cli/internal/api"
	"github.com/strait-dev/cli/internal/api/gen"
)

var approvalStatuses = []string{"pending", "approved", "rejected", "expired", "canceled"}

func newApprovalsCommand(state *appState) *cobra.Command {
	cmd := groupCommand("approvals", "List approvals and decide the ones that wait")
	cmd.AddCommand(newApprovalsListCommand(state), newApprovalsDecideCommand(state))
	return needsKey(cmd)
}

func newApprovalsListCommand(state *appState) *cobra.Command {
	var (
		pf      pageFlags
		status  string
		waiting bool
	)
	cmd := &cobra.Command{
		Use:   verbList,
		Short: "List approvals",
		Long: `Lists approvals. --status keeps one status (` + strings.Join(approvalStatuses, ", ") + `); --waiting keeps the ones that
wait for an answer of the caller.`,
		Example: "  strait approvals list --status pending\n  strait approvals list --waiting",
		Args:    usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := pf.check(); err != nil {
				return err
			}
			if status != "" {
				if err := oneOf("status", status, approvalStatuses...); err != nil {
					return err
				}
			}
			client, err := state.newAPIClient()
			if err != nil {
				return err
			}
			l := lister{columns: []string{"id", "run_id", fieldStatus, "requested_by", "requested_at", "expires_at"}}
			l.fetch = approvalsFetcher(client, &pf, status, waiting)
			return l.run(cmd.Context(), state, &pf)
		},
	}
	pf.add(cmd)
	cmd.Flags().StringVar(&status, "status", "", "only approvals with this status: "+strings.Join(approvalStatuses, ", "))
	cmd.Flags().BoolVar(&waiting, "waiting", false, "only approvals that wait for an answer of the caller")
	return cmd
}

// approvalsFetcher returns the page fetch of `strait approvals list`.
func approvalsFetcher(client *api.Client, pf *pageFlags, status string, waiting bool) func(context.Context, string) (api.Page[map[string]any], error) {
	return func(ctx context.Context, cursor string) (api.Page[map[string]any], error) {
		params := &gen.ListApprovalsParams{Limit: pf.limitParam(), Cursor: api.Ptr(cursor)}
		if status != "" {
			st := gen.ListApprovalsParamsStatus(status)
			params.Status = &st
		}
		if waiting {
			params.Waiting = &waiting
		}
		res, err := client.ListApprovalsWithResponse(ctx, params)
		if err != nil {
			return api.Page[map[string]any]{}, err
		}
		body, err := need(res.JSON200, "list-approvals")
		if err != nil {
			return api.Page[map[string]any]{}, err
		}
		return pageFrom(body.Data, body.HasMore, body.NextCursor)
	}
}

func newApprovalsDecideCommand(state *appState) *cobra.Command {
	var (
		approve, deny bool
		comment       string
		reasonCode    string
	)
	cmd := &cobra.Command{
		Use:   "decide <approval-id>",
		Short: "Approve or deny an approval that waits",
		Long: `Answers an approval with --approve or --deny (exactly one). The server needs a reason code for the answer: pass
--reason-code, or leave it out and the command uses the first one the approval allows for that answer.
--comment is kept with the decision. The same answer again returns the first one.`,
		Example: "  strait approvals decide appr_01H --approve --comment \"checked the invoice\"\n  strait approvals decide appr_01H --deny --reason-code fraud",
		Args:    usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if approve == deny {
				return &api.UsageError{Message: "pass exactly one of --approve and --deny", Field: "verdict", Hint: "`strait approvals decide " + args[0] + " --approve`, or --deny"}
			}
			verdict := gen.DecideApprovalRequestVerdictApprove
			if deny {
				verdict = gen.DecideApprovalRequestVerdictReject
			}
			client, err := state.newAPIClient()
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			if reasonCode == "" {
				code, err := defaultReasonCode(ctx, client, args[0], verdict)
				if err != nil {
					return err
				}
				reasonCode = code
			}
			res, err := client.DecideApprovalWithResponse(ctx, args[0], &gen.DecideApprovalParams{}, gen.DecideApprovalJSONRequestBody{
				Verdict: verdict, ReasonCode: reasonCode, Note: api.Ptr(comment),
			})
			if err != nil {
				return err
			}
			answer, err := need(res.JSON200, "decide-approval")
			if err != nil {
				return err
			}
			return printData(state, answer)
		},
	}
	cmd.Flags().BoolVar(&approve, "approve", false, "approve")
	cmd.Flags().BoolVar(&deny, "deny", false, "deny (the server calls it reject)")
	cmd.Flags().StringVar(&comment, "comment", "", "a note kept with the decision")
	cmd.Flags().StringVar(&reasonCode, "reason-code", "", "one of the reason codes the approval allows for this answer (default: the first)")
	return cmd
}

// defaultReasonCode reads the approval and returns the first reason code it allows for verdict.
func defaultReasonCode(ctx context.Context, client *api.Client, id string, verdict gen.DecideApprovalRequestVerdict) (string, error) {
	res, err := client.GetApprovalWithResponse(ctx, id)
	if err != nil {
		return "", err
	}
	approval, err := need(res.JSON200, "get-approval")
	if err != nil {
		return "", err
	}
	codes := approval.ReasonCodes.Approve
	if verdict == gen.DecideApprovalRequestVerdictReject {
		codes = approval.ReasonCodes.Reject
	}
	if codes == nil || len(*codes) == 0 {
		return "", &api.UsageError{
			Message: fmt.Sprintf("approval %s allows no reason code for this answer", id), Field: "reason_code",
			Hint: "read the approval with `strait api call get-approval -p approval_id=" + id + "` and pass --reason-code",
		}
	}
	return (*codes)[0], nil
}
