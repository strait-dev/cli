// Package cmdinfo describes a cobra command tree as data, for `strait commands
// --json`: every command with its path, text, positional arguments, flags (type,
// default, required) and whether it needs an API key. It reads the tree only;
// it makes no network call and runs no command.
package cmdinfo

import (
	"sort"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const (
	// annotationNeedsKey marks a command that calls the API with a key.
	annotationNeedsKey = "strait/needs-key"
	annotationTrue     = "true"
)

// NeedsKey marks cmd, and every command below it, as one that needs an API key,
// and returns cmd so a constructor can end with it.
func NeedsKey(cmd *cobra.Command) *cobra.Command {
	if cmd.Annotations == nil {
		cmd.Annotations = map[string]string{}
	}
	cmd.Annotations[annotationNeedsKey] = annotationTrue
	return cmd
}

// Tree is the machine description of a CLI.
type Tree struct {
	// Name is the name of the binary.
	Name string `json:"name"`
	// GlobalFlags are the flags every command takes.
	GlobalFlags []Flag `json:"global_flags"`
	// Commands lists every runnable command and every group, sorted by path.
	Commands []Command `json:"commands"`
	// ExitCodes is filled by the caller: the tree does not know them.
	ExitCodes any `json:"exit_codes,omitempty"`
}

// Command is one command of the tree.
type Command struct {
	// Path is the full command, such as "strait runs list".
	Path    string   `json:"path"`
	Short   string   `json:"short"`
	Long    string   `json:"long,omitempty"`
	Example string   `json:"example,omitempty"`
	Aliases []string `json:"aliases,omitempty"`
	// Runnable is false for a group that only holds subcommands.
	Runnable bool  `json:"runnable"`
	Args     []Arg `json:"args"`
	// Flags are the flags of this command, including those it passes to its subcommands; GlobalFlags of the tree apply too.
	Flags []Flag `json:"flags"`
	// NeedsKey reports that the command calls the API with an API key.
	NeedsKey bool `json:"needs_key"`
}

// Arg is a positional argument, read from the Use line of the command.
type Arg struct {
	Name     string `json:"name"`
	Required bool   `json:"required"`
	Variadic bool   `json:"variadic,omitempty"`
}

// Flag is one flag.
type Flag struct {
	Name      string `json:"name"`
	Shorthand string `json:"shorthand,omitempty"`
	Type      string `json:"type"`
	Default   string `json:"default"`
	Required  bool   `json:"required"`
	Usage     string `json:"usage"`
}

// Describe reads the command tree under root. Hidden commands and the generated
// help command are left out.
func Describe(root *cobra.Command) Tree {
	tree := Tree{Name: root.Name(), GlobalFlags: flags(root.PersistentFlags(), nil), Commands: []Command{}}
	global := map[string]bool{}
	for _, f := range tree.GlobalFlags {
		global[f.Name] = true
	}
	var walk func(cmd *cobra.Command, needsKey bool)
	walk = func(cmd *cobra.Command, inherited bool) {
		needs := inherited || cmd.Annotations[annotationNeedsKey] == annotationTrue
		tree.Commands = append(tree.Commands, describe(cmd, needs, cmd == root, global))
		for _, child := range cmd.Commands() {
			if child.Hidden || child.Name() == "help" {
				continue
			}
			walk(child, needs)
		}
	}
	walk(root, false)
	sort.SliceStable(tree.Commands, func(i, j int) bool { return tree.Commands[i].Path < tree.Commands[j].Path })
	return tree
}

func describe(cmd *cobra.Command, needsKey, isRoot bool, global map[string]bool) Command {
	skip := global
	if !isRoot {
		skip = nil
	}
	return Command{
		Path:     cmd.CommandPath(),
		Short:    cmd.Short,
		Long:     strings.TrimSpace(cmd.Long),
		Example:  strings.TrimRight(cmd.Example, "\n"),
		Aliases:  cmd.Aliases,
		Runnable: cmd.Runnable(),
		Args:     args(cmd.Use),
		Flags:    flags(cmd.NonInheritedFlags(), skip),
		NeedsKey: needsKey,
	}
}

// args reads the positional arguments from a Use line: "get <run-id>" has one
// required argument, "list [filter...]" one optional and variadic.
func args(use string) []Arg {
	out := []Arg{}
	fields := strings.Fields(use)
	if len(fields) == 0 {
		return out
	}
	for _, field := range fields[1:] {
		variadic := strings.Contains(field, "...")
		field = strings.ReplaceAll(field, "...", "")
		switch {
		case strings.HasPrefix(field, "<") && strings.HasSuffix(field, ">"):
			out = append(out, Arg{Name: strings.Trim(field, "<>"), Required: true, Variadic: variadic})
		case strings.HasPrefix(field, "[") && strings.HasSuffix(field, "]"):
			name := strings.Trim(field, "[]")
			if name == "flags" || name == "command" {
				continue
			}
			out = append(out, Arg{Name: name, Variadic: variadic})
		}
	}
	return out
}

func flags(set *pflag.FlagSet, skip map[string]bool) []Flag {
	out := []Flag{}
	set.VisitAll(func(f *pflag.Flag) {
		if f.Hidden || f.Name == "help" || skip[f.Name] {
			return
		}
		out = append(out, Flag{
			Name:      f.Name,
			Shorthand: f.Shorthand,
			Type:      f.Value.Type(),
			Default:   f.DefValue,
			Required:  isRequired(f),
			Usage:     f.Usage,
		})
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func isRequired(f *pflag.Flag) bool {
	values := f.Annotations[cobra.BashCompOneRequiredFlag]
	return len(values) > 0 && values[0] == annotationTrue
}
