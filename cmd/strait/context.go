package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/strait-dev/cli/internal/api"
	cliconfig "github.com/strait-dev/cli/internal/config"
	"github.com/strait-dev/cli/internal/credentials"
	"github.com/strait-dev/cli/internal/output"
	"github.com/strait-dev/cli/internal/styles"
)

func newContextCommand(state *appState) *cobra.Command {
	cmd := groupCommand("context", "Manage contexts: a server, a project and a format under a name")

	cmd.AddCommand(newContextCreateCommand(state))
	cmd.AddCommand(newContextUseCommand(state))
	cmd.AddCommand(newContextListCommand(state))
	cmd.AddCommand(newContextCurrentCommand(state))

	return cmd
}

func newContextCreateCommand(state *appState) *cobra.Command {
	var server string
	var project string
	var format string
	var apiKey string

	cmd := &cobra.Command{
		Use:   "create <name>",
		Short: "Create or update a context",
		Args:  usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			cfg, path, err := loadConfigForWrite(state)
			if err != nil {
				return err
			}
			ctx := upsertContext(cfg, name, server, project, format, state.opts.serverURL)
			if err := cliconfig.Save(path, cfg); err != nil {
				return err
			}
			if err := state.saveContextKey(cmd.Context(), name, apiKey); err != nil {
				return err
			}

			if isTTYRich(state) {
				styles.Fprintln(state.errOut(), styles.Success("Created context "+styles.Bold.Render(name)))
				return nil
			}
			return printData(state, contextRow(name, ctx, cfg.ActiveContext == name))
		},
	}

	cmd.Flags().StringVar(&server, "server", "", "context server URL")
	cmd.Flags().StringVar(&project, "project", "", "default project for context")
	cmd.Flags().StringVar(&format, "format", "", "default output format for context")
	cmd.Flags().StringVar(&apiKey, "api-key", "", "API key to store in keychain for this context")

	return cmd
}

// upsertContext sets the fields given on context name, creating it when it is new, and makes it the
// active one when none is. A new context without a server takes defaultServer.
func upsertContext(cfg *cliconfig.File, name, server, project, format, defaultServer string) cliconfig.Context {
	ctx := cfg.Contexts[name]
	if server != "" {
		ctx.Server = server
	} else if ctx.Server == "" {
		ctx.Server = defaultServer
	}
	if project != "" {
		ctx.Project = project
	}
	if format != "" {
		ctx.Format = format
	}
	cfg.Contexts[name] = ctx
	if cfg.ActiveContext == "" {
		cfg.ActiveContext = name
	}
	return ctx
}

// saveContextKey stores apiKey for context name; an empty key stores nothing.
func (s *appState) saveContextKey(ctx context.Context, name, apiKey string) error {
	if apiKey == "" {
		return nil
	}
	if s.env.Credentials == nil {
		return errors.New("no credential store available")
	}
	if _, err := s.env.Credentials.Save(ctx, name, credentials.NewKey(apiKey)); err != nil {
		return fmt.Errorf("save api key: %w", err)
	}
	return nil
}

// contextRow is the machine form of one context.
func contextRow(name string, ctx cliconfig.Context, active bool) map[string]any {
	return map[string]any{
		fieldName:    name,
		fieldServer:  ctx.Server,
		fieldProject: ctx.Project,
		fieldFormat:  ctx.Format,
		"active":     active,
	}
}

func newContextUseCommand(state *appState) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "use <name>",
		Short: "Set active context",
		Args:  usageArgs(cobra.ExactArgs(1)),
		RunE: func(_ *cobra.Command, args []string) error {
			name := args[0]
			cfg, path, err := loadConfigForWrite(state)
			if err != nil {
				return err
			}
			if _, ok := cfg.Contexts[name]; !ok {
				return api.Usagef("list them with `strait context list`", "context %q does not exist", name)
			}
			cfg.ActiveContext = name
			if err := cliconfig.Save(path, cfg); err != nil {
				return err
			}

			if isTTYRich(state) {
				styles.Fprintln(state.errOut(), styles.Success("Switched to context "+styles.Bold.Render(name)))
				return nil
			}
			return printData(state, map[string]any{"active_context": name})
		},
	}

	return cmd
}

func newContextListCommand(state *appState) *cobra.Command {
	cmd := &cobra.Command{
		Use:   verbList,
		Short: "List all contexts",
		RunE: func(_ *cobra.Command, _ []string) error {
			cfg := state.config
			if cfg == nil {
				cfg = &cliconfig.File{}
			}

			if isTTYRich(state) {
				styles.Fprintln(state.errOut(), styles.SectionHeader("Contexts", len(cfg.Contexts)))
				for name, ctx := range cfg.Contexts {
					marker := "  "
					displayName := name
					if cfg.ActiveContext == name {
						marker = "* "
						displayName = styles.SelectedStyle.Render(name)
					}
					fmt.Fprintf(state.errOut(), "  %s%s  server=%s  project=%s\n",
						marker,
						displayName,
						styles.MutedStyle.Render(ctx.Server),
						styles.MutedStyle.Render(ctx.Project),
					)
				}
				return nil
			}
			rows := make([]map[string]any, 0, len(cfg.Contexts))
			for name, ctx := range cfg.Contexts {
				rows = append(rows, contextRow(name, ctx, cfg.ActiveContext == name))
			}
			return printData(state, rows)
		},
	}

	return cmd
}

func newContextCurrentCommand(state *appState) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "current",
		Short: "Show active context",
		RunE: func(_ *cobra.Command, _ []string) error {
			cfg := state.config
			if cfg == nil || cfg.ActiveContext == "" {
				if isTTYRich(state) {
					styles.Fprintln(state.errOut(), styles.Info("No active context"))
					return nil
				}
				return printData(state, map[string]any{"active_context": ""})
			}

			ctx := cfg.Contexts[cfg.ActiveContext]
			if isTTYRich(state) {
				styles.Fprintln(state.errOut(), styles.DetailBox("Current Context", []string{
					styles.DetailLine("Name", styles.Bold.Render(cfg.ActiveContext)),
					styles.DetailLine("Server", ctx.Server),
					styles.DetailLine("Project", ctx.Project),
					styles.DetailLine("Format", ctx.Format),
				}))
				return nil
			}
			row := contextRow(cfg.ActiveContext, ctx, true)
			delete(row, "active")
			return printData(state, row)
		},
	}

	return cmd
}

func printData(state *appState, data any) error {
	return printDataColumns(state, data, nil)
}

// printDataColumns renders data like printData but restricts table/wide output
// to the given columns (in order). Other formats and --quiet are unaffected.
// Pass nil columns for the default "show every field" behaviour.
func printDataColumns(state *appState, data any, columns []string) error {
	// Commands that pass raw server JSON (json.RawMessage) must be decoded into a
	// generic value first. Otherwise the renderers see a []byte and only
	// --format json is correct — table/yaml/csv/jsonpath/go-template/compact and
	// --quiet all mishandle the raw bytes. An empty payload becomes an empty
	// list so list commands render "[]" rather than "null".
	if raw, ok := data.(json.RawMessage); ok {
		if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 {
			var decoded any
			if err := json.Unmarshal(trimmed, &decoded); err != nil {
				return fmt.Errorf("decode response payload: %w", err)
			}
			data = decoded
		} else {
			data = []any{}
		}
	}

	if state.opts.quiet {
		return printQuietIDs(state, data)
	}

	tty := state.stdoutIsTTY()
	err := output.Render(state.out(), data, output.Options{
		Format:    state.renderFormat(),
		NoHeaders: state.opts.noHeaders,
		Template:  state.opts.outputTpl,
		JSONPath:  state.opts.outputPath,
		TTY:       tty,
		Columns:   columns,
		Reveal:    state.reveal,
		Secrets:   state.secrets(),
	})
	return formatUsage(err)
}

// renderFormat is the format output is printed in: the one asked for, or a table. A table that only the
// config or a context asked for becomes JSON when stdout is not a terminal, so a script reads JSON;
// --format table and STRAIT_FORMAT=table print a table anywhere.
func (s *appState) renderFormat() string {
	format := s.opts.outputFormat
	if format == "" {
		format = formatTable
	}
	if format == formatTable && !s.opts.formatNamed && !s.stdoutIsTTY() {
		return formatJSON
	}
	return format
}

// formatUsage turns a format, template or JSONPath that cannot be used into a usage error (exit 3).
func formatUsage(err error) error {
	if optErr, ok := errors.AsType[*output.OptionError](err); ok {
		return &api.UsageError{
			Message: optErr.Message,
			Hint:    "--format takes one of: " + strings.Join(output.Formats, ", ") + "; go-template needs --output-template and jsonpath needs --output-jsonpath",
		}
	}
	return err
}

// printQuietIDs prints only the id of each row, one per line: the "id" field, else "run_id". It takes
// typed values, maps and decoded JSON alike, and a page ({"data": [...], "has_more": ...}) prints the ids
// of its items.
func printQuietIDs(state *appState, data any) error {
	generic, err := output.Generic(data)
	if err != nil {
		return err
	}
	if page, ok := generic.(map[string]any); ok {
		if items, isList := page["data"].([]any); isList {
			if _, isPage := page["has_more"]; isPage {
				generic = items
			}
		}
	}
	switch v := generic.(type) {
	case []any:
		for _, row := range v {
			if m, ok := row.(map[string]any); ok {
				printRowID(state, m)
			}
		}
	case map[string]any:
		printRowID(state, v)
	default:
		return output.Render(state.out(), data, output.Options{Format: formatJSON})
	}
	return nil
}

// printRowID prints the "id" of a row, else its "run_id", when it has one.
func printRowID(state *appState, row map[string]any) {
	for _, key := range []string{"id", fieldRunID} {
		if id, ok := row[key]; ok && id != nil && id != "" {
			fmt.Fprintln(state.out(), id)
			return
		}
	}
}
