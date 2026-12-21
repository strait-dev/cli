package main

import (
	_ "embed" // The guide is part of the binary.
	"fmt"

	"github.com/spf13/cobra"
)

//go:embed guide.md
var guideText string

func newGuideCommand(state *appState) *cobra.Command {
	return &cobra.Command{
		Use:   "guide",
		Short: "Print the guide for coding agents: what Strait is and how to drive this CLI",
		Long: `Prints a markdown guide written for coding agents: what Strait is, the loop to build a project, how
to discover every command and API operation, the exit codes and the shape of an error. It is embedded in
the CLI, so it needs no network. With --format json it prints {"guide": "<markdown>"}.`,
		Example: "  strait guide\n  strait guide > AGENTS.md",
		Args:    usageArgs(cobra.NoArgs),
		RunE: func(_ *cobra.Command, _ []string) error {
			if state.opts.outputFormat == formatJSON {
				return printData(state, map[string]string{"guide": guideText})
			}
			_, err := fmt.Fprint(state.out(), guideText)
			return err
		},
	}
}
