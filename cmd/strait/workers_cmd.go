package main

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/spf13/cobra"

	"github.com/strait-dev/cli/internal/api"
	"github.com/strait-dev/cli/internal/api/gen"
)

const (
	// workerSecretVariable is where a worker reads the worker signing secret. It is not STRAIT_SIGNING_SECRET,
	// which holds the secret of signed jobs.
	workerSecretVariable = "STRAIT_WORKER_SIGNING_SECRET"
	// maxWorkerSecretGrace is the longest grace period the server takes.
	maxWorkerSecretGrace = 7 * 24 * time.Hour
	// defaultWorkerSecretGrace is the grace period of the server when none is sent.
	defaultWorkerSecretGrace = 24 * time.Hour
	// routeNotFound is the message of a server that has no route for the path.
	routeNotFound = "route not found"
	// fieldEnvironment is the environment a command names in its output.
	fieldEnvironment = "environment"
)

// newWorkersCommand holds the commands about the workers of a project.
func newWorkersCommand(state *appState) *cobra.Command {
	cmd := groupCommand("workers", "Manage what the workers of a project share")
	cmd.AddCommand(newWorkerSecretCommand(state))
	return needsKey(cmd)
}

func newWorkerSecretCommand(state *appState) *cobra.Command {
	cmd := groupCommand("signing-secret", "Show, rotate and delete the secret that signs workflow calls to workers")
	cmd.Long = `The worker signing secret signs the workflow calls that Strait sends to your workers. A worker reads it from
` + workerSecretVariable + `. That is not STRAIT_SIGNING_SECRET, which stays the secret of signed jobs.

There is one secret for each environment, and one for the workers whose API key has no environment. --env names the
environment of the API key your workers connect with, by id, slug or name. Without --env the command means the
environment of your own key, or the workers whose key has no environment.

The secret is shown once, by rotate. show prints only its dates. It needs a Strait server newer than 2.0.1.`
	cmd.AddCommand(newWorkerSecretShowCommand(state), newWorkerSecretRotateCommand(state), newWorkerSecretDeleteCommand(state))
	return cmd
}

func addWorkerEnvFlag(cmd *cobra.Command, env *string) {
	cmd.Flags().StringVar(env, "env", "", "the environment of the API key your workers connect with, by id, slug or name")
}

func newWorkerSecretShowCommand(state *appState) *cobra.Command {
	var env string
	cmd := &cobra.Command{
		Use:   "show",
		Short: "Print when the worker signing secret was made and rotated",
		Long: `Prints when the worker signing secret was made and last rotated, and until when the secret before it still
signs (previous_expires_at, null when only one signs). It never prints the secret. Without a secret it exits 5:
make one with "strait workers signing-secret rotate".`,
		Example: "  strait workers signing-secret show\n  strait workers signing-secret show --env production",
		Args:    usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, err := state.newAPIClient()
			if err != nil {
				return err
			}
			res, err := client.GetWorkerSigningSecretWithResponse(cmd.Context(), &gen.GetWorkerSigningSecretParams{Environment: api.Ptr(env)})
			if err != nil {
				return workerSecretError(err, true)
			}
			dates, err := need(res.JSON200, "get-worker-signing-secret")
			if err != nil {
				return err
			}
			return printData(state, workerSecretDates(env, dates.CreatedAt, dates.RotatedAt, dates.PreviousExpiresAt))
		},
	}
	addWorkerEnvFlag(cmd, &env)
	return cmd
}

func newWorkerSecretRotateCommand(state *appState) *cobra.Command {
	var (
		env   string
		grace time.Duration
	)
	cmd := &cobra.Command{
		Use:   "rotate",
		Short: "Make or rotate the worker signing secret, and print it once",
		Long: `Makes a new worker signing secret and prints it. This is the one time it is shown: set it as
` + workerSecretVariable + ` on your workers. The first rotate makes the secret.

After a rotation, calls are signed with the old secret too until the grace period ends, so workers can restart with
the new one. --grace is 24h when left out, 168h (7 days) at most, and 0 ends the old secret at once.

With --quiet only the secret is printed, for a secret store:

  strait workers signing-secret rotate --env production -q | <your secret store>`,
		Example: "  strait workers signing-secret rotate\n" +
			"  strait workers signing-secret rotate --env production --grace 48h\n" +
			"  strait workers signing-secret rotate --env staging --grace 0 -q",
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			body, err := rotateBody(cmd, grace)
			if err != nil {
				return err
			}
			client, err := state.newAPIClient()
			if err != nil {
				return err
			}
			res, err := client.RotateWorkerSigningSecretWithResponse(cmd.Context(), &gen.RotateWorkerSigningSecretParams{Environment: api.Ptr(env)}, body)
			if err != nil {
				return workerSecretError(err, false)
			}
			rotated, err := need(res.JSON200, "rotate-worker-signing-secret")
			if err != nil {
				return err
			}
			return printRotatedSecret(state, env, rotated)
		},
	}
	addWorkerEnvFlag(cmd, &env)
	cmd.Flags().DurationVar(&grace, "grace", defaultWorkerSecretGrace, "how long the old secret still signs: 0 to 168h")
	return cmd
}

// rotateBody is the body of a rotation: the grace period, sent only when --grace was given.
func rotateBody(cmd *cobra.Command, grace time.Duration) (gen.RotateWorkerSigningSecretRequest, error) {
	if !cmd.Flags().Changed("grace") {
		return gen.RotateWorkerSigningSecretRequest{}, nil
	}
	if grace < 0 || grace > maxWorkerSecretGrace {
		return gen.RotateWorkerSigningSecretRequest{}, &api.UsageError{
			Message: fmt.Sprintf("--grace must be between 0 and 168h, not %s", grace),
			Field:   "grace", Hint: "use --grace 24h, or --grace 0 to end the old secret at once",
		}
	}
	secs := int64(grace / time.Second)
	return gen.RotateWorkerSigningSecretRequest{GracePeriodSecs: &secs}, nil
}

// printRotatedSecret prints the new secret, the one time it is shown. It is the only output of the CLI that is not
// redacted: the secret is the answer. A note on stderr names the variable of the workers.
func printRotatedSecret(state *appState, env string, rotated *gen.RotatedWorkerSigningSecret) error {
	if state.opts.quiet {
		_, err := fmt.Fprintln(state.out(), rotated.Secret)
		return err
	}
	out := workerSecretDates(env, rotated.CreatedAt, rotated.RotatedAt, rotated.PreviousExpiresAt)
	out["secret"] = rotated.Secret
	out["variable"] = workerSecretVariable
	state.reveal = true
	err := printData(state, out)
	state.reveal = false
	if err != nil {
		return err
	}
	if isTTYRich(state) {
		fmt.Fprintf(state.errOut(), "Set it as %s on your workers. It is not shown again.\n", workerSecretVariable)
	}
	return nil
}

func newWorkerSecretDeleteCommand(state *appState) *cobra.Command {
	var (
		env string
		yes bool
	)
	cmd := &cobra.Command{
		Use:   "delete",
		Short: "Delete the worker signing secret",
		Long: `Deletes the worker signing secret, and the one before it, at once. Workflow calls to your workers are not
signed from then on, so a worker that has ` + workerSecretVariable + ` set refuses them. Remove the variable from your
workers, or make a new secret with rotate.

On a terminal the command asks first; without a terminal it refuses unless --yes is given (exit 3, with the hint).`,
		Example: "  strait workers signing-secret delete --env production --yes",
		Args:    usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := requireConfirmation(state, deleteQuestion(env), yes); err != nil {
				return err
			}
			client, err := state.newAPIClient()
			if err != nil {
				return err
			}
			if _, err := client.DeleteWorkerSigningSecretWithResponse(cmd.Context(), &gen.DeleteWorkerSigningSecretParams{Environment: api.Ptr(env)}); err != nil {
				return workerSecretError(err, true)
			}
			out := map[string]any{"deleted": true}
			if env != "" {
				out[fieldEnvironment] = env
			}
			return printData(state, out)
		},
	}
	addWorkerEnvFlag(cmd, &env)
	cmd.Flags().BoolVar(&yes, "yes", false, "confirm the delete without asking")
	return cmd
}

func deleteQuestion(env string) string {
	scope := "of your key's environment"
	if env != "" {
		scope = "of environment " + env
	}
	return "delete the worker signing secret " + scope + "? Workers that have " + workerSecretVariable +
		" set refuse workflow calls from then on"
}

// workerSecretDates is the output of show, and the dates of rotate.
func workerSecretDates(env string, created time.Time, rotated, previousExpires *time.Time) map[string]any {
	out := map[string]any{fieldCreatedAt: created, "rotated_at": rotated, "previous_expires_at": previousExpires}
	if env != "" {
		out[fieldEnvironment] = env
	}
	return out
}

// workerSecretError says so when the server has no routes for the worker signing secret: Strait 2.0.1 and older
// answer 404 "route not found" or 405. Any other error is the server's, with a hint for a missing secret when the
// command reads one.
func workerSecretError(err error, readsSecret bool) error {
	apiErr, ok := errors.AsType[*api.Error](err)
	if !ok {
		return err
	}
	switch {
	case apiErr.Status == http.StatusMethodNotAllowed,
		apiErr.Status == http.StatusNotFound && apiErr.Message == routeNotFound:
		return &api.Error{
			Code:      "unsupported_server",
			Message:   "this server has no worker signing secret: it needs a Strait server newer than 2.0.1",
			Hint:      "upgrade the server, or check the server URL with `strait context current`",
			RequestID: apiErr.RequestID,
		}
	case readsSecret && apiErr.Status == http.StatusNotFound:
		apiErr.Hint = "make one with `strait workers signing-secret rotate`, or check --env"
	}
	return apiErr
}
