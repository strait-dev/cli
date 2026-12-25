package main

import (
	"context"
	"time"

	"github.com/spf13/cobra"

	"github.com/strait-dev/cli/internal/api"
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
		url        string
		env        string
		waitReady  time.Duration
		withSecret bool
	)
	cmd := &cobra.Command{
		Use:   "sync",
		Short: "Tell Strait which code is live at your serve URL (run it in CI after the host deploy)",
		Long: `Asks Strait to make a signed describe call to your live endpoint and register what it answers
with: its code version, its per-build URL, its workflows and jobs, and the schedules its code declares.
Strait never ships or runs your code; your host deploys it, then CI runs this.

The report names the fields of each updated job, and each schedule of the code (its name starts with
code:) as created, updated, unchanged, or deleted when the code no longer has it. A sync that changes
schedules needs schedules:write and jobs:trigger or workflows:trigger besides deployments:write; a
missing one fails with forbidden (exit 4) and changes nothing.

The same code version with the same definitions answers "unchanged" and exits 0, so it is safe to run on
every deploy. A retry after a network error does not register twice. Workflows the endpoint no longer has
are listed and stay on the server: sync removes nothing.

--wait-ready polls the URL until it answers (any status below 500), for a host that is still switching to
the new build. There is no canary mode: a job canary stays reachable through "strait api".

A sync makes the synced code version the current one for the environment, older or not: to roll back,
sync the older build.

The first sync of an endpoint, and the first one after its signing secret changed, must send the secret:
set STRAIT_SIGNING_SECRET to the value the app uses and add --with-signing-secret (the key then needs
secrets:write). Without the flag the secret is never sent, even when the variable is set. The secret is
read only from the environment and never printed.`,
		Example: "  strait sync --url https://app.example.com/api/strait --env production\n" +
			"  strait sync --url \"$VERCEL_URL/api/strait\" --env staging --wait-ready 2m\n" +
			"  STRAIT_SIGNING_SECRET=... strait sync --url https://app.example.com/api/strait --env production --with-signing-secret",
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			target, err := syncTarget(state, url, env, withSecret)
			if err != nil {
				return err
			}
			return runSync(cmd.Context(), state, target, waitReady)
		},
	}
	cmd.Flags().StringVar(&url, "url", "", "the URL where your app's serve() answers (required)")
	cmd.Flags().StringVar(&env, "env", "", "the environment that receives the code, such as production (required)")
	cmd.Flags().DurationVar(&waitReady, "wait-ready", 0, "poll the URL until it answers, for at most this long, before syncing (such as 2m)")
	cmd.Flags().BoolVar(&withSecret, "with-signing-secret", false,
		"send the app's signing secret from "+envSigningSecret+": needed when the endpoint is new or its secret changed")
	mustMarkFlagRequired(cmd, "url")
	mustMarkFlagRequired(cmd, "env")
	return needsKey(cmd)
}

// syncTarget is the target of `strait sync`. With --with-signing-secret it reads the secret from the
// environment and adds it to what the output redacts.
func syncTarget(state *appState, url, env string, withSecret bool) (sync.Target, error) {
	target := sync.Target{URL: url, Environment: env}
	if !withSecret {
		return target, nil
	}
	target.SigningSecret = state.env.Getenv(envSigningSecret)
	if target.SigningSecret == "" {
		return sync.Target{}, api.Usagef("set "+envSigningSecret+" to the signing secret your app uses",
			"--with-signing-secret reads %s, which is empty", envSigningSecret)
	}
	state.extraSecrets = append(state.extraSecrets, target.SigningSecret)
	return target, nil
}

// runSync waits for the URL when asked, makes the sync and prints the report.
func runSync(ctx context.Context, state *appState, target sync.Target, waitReady time.Duration) error {
	client, err := state.newAPIClient()
	if err != nil {
		return err
	}
	if waitReady > 0 {
		if err := sync.WaitReady(ctx, target.URL, waitReady, sync.WaitOptions{}); err != nil {
			return err
		}
	}
	rep, err := sync.Sync(ctx, sync.HTTPServer{Client: client}, target)
	if err != nil {
		return explainFailure(ctx, client, err)
	}
	return printSync(state, rep)
}
