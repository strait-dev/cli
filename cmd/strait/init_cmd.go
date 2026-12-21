package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/strait-dev/cli/internal/api"
	"github.com/strait-dev/cli/internal/scaffold"
	"github.com/strait-dev/cli/internal/styles"
)

func newInitCommand(state *appState) *cobra.Command {
	var host, name string
	cmd := &cobra.Command{
		Use:   "init [dir]",
		Short: "Write a Strait TypeScript project: one workflow, one test and the scripts",
		Long: `Writes a project for a host into dir (default: the current folder): a workflow, a test, a package.json with
the dev and test scripts, an AGENTS.md section and a skill file for coding agents. It never overwrites: a file
that exists is skipped, and an existing AGENTS.md only gets the Strait section appended once. Running it twice
changes nothing.

Hosts: ` + strings.Join(scaffold.Hosts(), ", ") + `.
Without --host, a terminal is asked; without a terminal the command exits 3 and lists the hosts.

The answer lists the files created, updated and skipped. The next step is ` + "`strait dev`" + `.`,
		Example: "  strait init --host vercel\n  strait init ./my-app --host express --name my-app",
		Args:    usageArgs(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			chosen, err := state.chooseHost(host)
			if err != nil {
				return err
			}
			dest, err := state.initDest(args)
			if err != nil {
				return err
			}
			report, err := scaffold.Write(dest, scaffold.Options{Host: chosen, ProjectName: name})
			switch {
			case errors.Is(err, scaffold.ErrUnknownHost):
				return hostUsage(chosen)
			case errors.Is(err, scaffold.ErrInvalidProjectName):
				return api.Usagef("pass --name with lowercase letters, digits and dashes", "%v", err)
			case err != nil:
				return fmt.Errorf("init: %w", err)
			}
			data, err := asMap(report)
			if err != nil {
				return err
			}
			data["next"] = "install the dependencies, then run `strait dev`"
			if isTTYRich(state) {
				styles.Fprintln(state.errOut(), styles.Muted("next: install the dependencies, then run `strait dev`"))
			}
			return printData(state, data)
		},
	}
	cmd.Flags().StringVar(&host, "host", "", "where the code runs: "+strings.Join(scaffold.Hosts(), ", "))
	cmd.Flags().StringVar(&name, "name", "", "package name (default: the name of the folder)")
	_ = cmd.RegisterFlagCompletionFunc("host", func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		return scaffold.Hosts(), cobra.ShellCompDirectiveNoFileComp
	})
	return cmd
}

func hostUsage(got string) error {
	return api.Usagef("pass --host "+strings.Join(scaffold.Hosts(), "|"), "unknown host %q: the hosts are %s", got, strings.Join(scaffold.Hosts(), ", "))
}

func (s *appState) initDest(args []string) (string, error) {
	if len(args) == 1 {
		return args[0], nil
	}
	return s.dev.projectDir()
}

// canPrompt reports whether a person can answer: stdin and stdout are terminals.
func (s *appState) canPrompt() bool {
	if s.ttyFn != nil {
		return s.ttyFn()
	}
	return s.stdoutIsTTY() && term.IsTerminal(int(os.Stdin.Fd()))
}

// chooseHost returns the host of the flag, or asks on a terminal. Without a terminal
// and without the flag it is a usage error that lists the hosts: no prompt, ever.
func (s *appState) chooseHost(flag string) (string, error) {
	hosts := scaffold.Hosts()
	if flag != "" {
		if !slices.Contains(hosts, flag) {
			return "", hostUsage(flag)
		}
		return flag, nil
	}
	if !s.canPrompt() {
		return "", api.Usagef("pass --host "+strings.Join(hosts, "|"), "--host is required when there is no terminal: the hosts are %s", strings.Join(hosts, ", "))
	}
	w := s.errOut()
	fmt.Fprintln(w, "Where will the code run?")
	for i, h := range hosts {
		fmt.Fprintf(w, "  %d) %s\n", i+1, h)
	}
	fmt.Fprint(w, "Host (name or number): ")
	line, err := bufio.NewReader(s.in()).ReadString('\n')
	answer := strings.TrimSpace(line)
	if answer == "" && err != nil {
		return "", api.Usagef("pass --host "+strings.Join(hosts, "|"), "no answer was read")
	}
	if n, convErr := strconv.Atoi(answer); convErr == nil && n >= 1 && n <= len(hosts) {
		return hosts[n-1], nil
	}
	if slices.Contains(hosts, answer) {
		return answer, nil
	}
	return "", hostUsage(answer)
}
