package main

import (
	"github.com/spf13/cobra"

	"github.com/strait-dev/cli/internal/api"
	"github.com/strait-dev/cli/internal/api/gen"
)

func newEventsCommand(state *appState) *cobra.Command {
	cmd := groupCommand("events", "Send events to Strait")
	cmd.AddCommand(newEventsSendCommand(state))
	return needsKey(cmd)
}

func newEventsSendCommand(state *appState) *cobra.Command {
	var (
		source    string
		key       string
		dedupeKey string
		pl        payloadFlags
	)
	cmd := &cobra.Command{
		Use:   "send",
		Short: "Send an event to an event source, to the waits on a key, or both",
		Long: `Sends one event. --source names the event source whose triggers see it; --key also sends it to every wait on that key
(a run that stopped to wait for an event). At least one of the two is needed.

The payload is --payload (JSON, or - for stdin) and/or -f name=value fields. --dedupe-key names the event for 24
hours: a second event with the same key does again only what failed.`,
		Example: "  strait events send --source orders --payload '{\"order_id\":42}'\n  strait events send --key order-42 -f approved=true --dedupe-key order-42-approved",
		Args:    usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if source == "" && key == "" {
				return &api.UsageError{Message: "an event needs --source or --key", Field: "source", Hint: "name the event source with --source, or the wait with --key"}
			}
			payload, hasPayload, err := pl.build(state, "payload")
			if err != nil {
				return err
			}
			client, err := state.newAPIClient()
			if err != nil {
				return err
			}
			body := gen.SendEventJSONRequestBody{Source: api.Ptr(source), Key: api.Ptr(key), DedupeKey: api.Ptr(dedupeKey)}
			if hasPayload {
				body.Payload = payload
			}
			res, err := client.SendEventWithResponse(cmd.Context(), body)
			if err != nil {
				return err
			}
			answer, err := need(res.JSON201, "send-event")
			if err != nil {
				return err
			}
			return printData(state, answer)
		},
	}
	cmd.Flags().StringVar(&source, "source", "", "the event source")
	cmd.Flags().StringVar(&key, "key", "", "also send the event to every wait on this key")
	cmd.Flags().StringVar(&dedupeKey, "dedupe-key", "", "name the event for 24 hours so a repeat does not do the work twice")
	pl.add(cmd, "payload", false)
	return cmd
}
