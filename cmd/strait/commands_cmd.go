package main

import (
	"github.com/spf13/cobra"

	"github.com/strait-dev/cli/internal/api"
	"github.com/strait-dev/cli/internal/cmdinfo"
	"github.com/strait-dev/cli/internal/output"
)

// commandRow is one line of `strait commands` without --json.
type commandRow struct {
	Path     string `json:"path"`
	Short    string `json:"short"`
	NeedsKey bool   `json:"needs_key"`
}

func newCommandsCommand(state *appState) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "commands",
		Short: "Describe every command, flag and exit code of the CLI",
		Long: `Describes the CLI as data, with no network call: every command with its path, text, positional
arguments, flags (type, default, required), whether it needs an API key, and the exit codes.

--json prints the whole tree. Without it the output is one line per command.`,
		Example: "  strait commands --json\n  strait commands --json | jq '.commands[] | select(.needs_key) | .path'",
		Args:    usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			tree := cmdinfo.Describe(cmd.Root())
			tree.ExitCodes = api.ExitCodes()
			if asJSON || state.opts.outputFormat == formatJSON {
				return output.Render(state.out(), tree, output.Options{Format: "json", Reveal: true})
			}
			rows := make([]commandRow, 0, len(tree.Commands))
			for i := range tree.Commands {
				c := &tree.Commands[i]
				rows = append(rows, commandRow{Path: c.Path, Short: c.Short, NeedsKey: c.NeedsKey})
			}
			return printData(state, rows)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the whole tree as JSON")
	return cmd
}
