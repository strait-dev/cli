package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/strait-dev/cli/internal/api"
	cliconfig "github.com/strait-dev/cli/internal/config"
	"github.com/strait-dev/cli/internal/styles"
)

const (
	configDirMode  = 0o700
	configFileMode = 0o600
)

func newConfigCommand(state *appState) *cobra.Command {
	cmd := groupCommand("config", "Manage the CLI configuration file")

	cmd.AddCommand(newConfigEditCommand(state))
	cmd.AddCommand(newConfigPathCommand(state))

	return cmd
}

func newConfigEditCommand(state *appState) *cobra.Command {
	var editor string

	cmd := &cobra.Command{
		Use:   "edit",
		Short: "Open config file in your editor",
		Long: `Opens the CLI configuration file in your preferred editor.

Uses --editor flag, then $EDITOR environment variable, then falls back to vi.
After saving, validates the config file is still loadable.`,
		Example: `  strait config edit
  strait config edit --editor nano
  EDITOR=code strait config edit`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !stdinIsTerminal() {
				return api.Usagef("print the path with `strait config path` and edit the file yourself", "config edit needs a terminal")
			}
			configPath, err := state.configFilePath()
			if err != nil {
				return err
			}
			if err := ensureConfigFile(configPath); err != nil {
				return err
			}
			if err := state.runEditor(cmd.Context(), state.editorCommand(editor), configPath); err != nil {
				return err
			}

			// Validate the config after editing.
			if _, loadErr := cliconfig.Load(configPath); loadErr != nil {
				styles.Fprintln(state.errOut(), styles.Warn("Config file has errors after editing: "+loadErr.Error()))
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&editor, "editor", "", "editor command (default: $EDITOR or vi)")

	return cmd
}

func newConfigPathCommand(state *appState) *cobra.Command {
	return &cobra.Command{
		Use:   "path",
		Short: "Print the config file path",
		RunE: func(_ *cobra.Command, _ []string) error {
			configPath, err := state.configFilePath()
			if err != nil {
				return err
			}
			fmt.Fprintln(state.out(), configPath)
			return nil
		},
	}
}

// configFilePath is the path of the config file in use, or the home one when none was loaded.
func (s *appState) configFilePath() (string, error) {
	if s.configPath != "" {
		return s.configPath, nil
	}
	homePath, err := cliconfig.HomePath()
	if err != nil {
		return "", fmt.Errorf("resolve config path: %w", err)
	}
	return homePath, nil
}

// ensureConfigFile creates the config file, and its folder, when it does not exist.
func ensureConfigFile(path string) error {
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), configDirMode); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}
	if err := os.WriteFile(path, []byte("# Strait CLI configuration\n"), configFileMode); err != nil {
		return fmt.Errorf("create config file: %w", err)
	}
	return nil
}

// editorCommand picks the editor: the --editor flag, then $EDITOR, then vi.
func (s *appState) editorCommand(flag string) string {
	editor := strings.TrimSpace(flag)
	if editor == "" && s.env.Getenv != nil {
		editor = strings.TrimSpace(s.env.Getenv("EDITOR"))
	}
	if editor == "" {
		editor = "vi"
	}
	return editor
}

// runEditor runs editor on path with the terminal of the process.
func (s *appState) runEditor(ctx context.Context, editor, path string) error {
	cmd := exec.CommandContext(ctx, editor, path)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout // printdata-ok: interactive editor inherits the terminal
	cmd.Stderr = s.errOut()
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("editor exited with error: %w", err)
	}
	return nil
}
