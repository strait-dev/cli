package main

import (
	"time"

	"github.com/spf13/cobra"

	"github.com/strait-dev/cli/internal/styles"
	"github.com/strait-dev/cli/internal/sync"
)

// syncOutput is what `strait sync` prints: the report and whether it changed anything.
type syncOutput struct {
	sync.Report

	Changed bool `json:"changed"`
}

// printSync prints the report of a sync: styled lines on a terminal, JSON otherwise.
func printSync(state *appState, rep sync.Report) error {
	if isTTYRich(state) {
		for _, line := range rep.Lines() {
			styles.Fprintln(state.errOut(), line)
		}
		return nil
	}
	if len(rep.Missing) > 0 {
		styles.Fprintln(state.errOut(), styles.Warn(rep.Lines()[len(rep.Lines())-1]))
	}
	return printData(state, syncOutput{Report: rep, Changed: rep.Changed()})
}

func newSyncCommand(state *appState) *cobra.Command {
	var (
		url       string
		env       string
		waitReady time.Duration
	)
	cmd := &cobra.Command{
		Use:   "sync",
		Short: "Tell Strait which code is live at your serve URL (run it in CI after the host deploy)",
		Long: `Asks Strait to make a signed describe call to your live endpoint and register what it answers
with: its code version, its per-build URL, and its workflows and jobs. Strait never ships or runs your
code; your host deploys it, then CI runs this.

The same code version with the same definitions answers "unchanged" and exits 0, so it is safe to run on
every deploy. A retry after a network error does not register twice. Workflows the endpoint no longer has
are listed and stay on the server: sync removes nothing.

--wait-ready polls the URL until it answers (any status below 500), for a host that is still switching to
the new build. There is no canary mode: a job canary stays reachable through "strait api".`,
		Example: "  strait sync --url https://app.example.com/api/strait --env production\n" +
			"  strait sync --url \"$VERCEL_URL/api/strait\" --env staging --wait-ready 2m",
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, err := state.newAPIClient()
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			if waitReady > 0 {
				if err := sync.WaitReady(ctx, url, waitReady, sync.WaitOptions{}); err != nil {
					return err
				}
			}
			rep, err := sync.Sync(ctx, sync.HTTPServer{Client: client}, sync.Target{URL: url, Environment: env})
			if err != nil {
				return explainFailure(ctx, client, err)
			}
			return printSync(state, rep)
		},
	}
	cmd.Flags().StringVar(&url, "url", "", "the URL where your app's serve() answers (required)")
	cmd.Flags().StringVar(&env, "env", "", "the environment that receives the code, such as production (required)")
	cmd.Flags().DurationVar(&waitReady, "wait-ready", 0, "poll the URL until it answers, for at most this long, before syncing (such as 2m)")
	mustMarkFlagRequired(cmd, "url")
	mustMarkFlagRequired(cmd, "env")
	return needsKey(cmd)
}
