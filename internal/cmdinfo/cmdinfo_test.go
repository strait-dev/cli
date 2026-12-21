package cmdinfo_test

import (
	"encoding/json"
	"testing"

	"github.com/spf13/cobra"

	"github.com/strait-dev/cli/internal/cmdinfo"
)

func sampleTree() *cobra.Command {
	root := &cobra.Command{Use: "demo", Short: "Demo CLI"}
	root.PersistentFlags().StringP("format", "o", "table", "output format")
	root.PersistentFlags().Bool("quiet", false, "quiet")

	runs := &cobra.Command{Use: "runs", Short: "Runs"}
	cmdinfo.NeedsKey(runs)
	get := &cobra.Command{
		Use: "get <run-id> [field...]", Short: "Get a run", Long: "  Gets one run.  ", Example: "  demo runs get run_1\n",
		Aliases: []string{"show"}, Run: func(*cobra.Command, []string) {},
	}
	get.Flags().Int("limit", 50, "page size")
	get.Flags().String("status", "", "status filter")
	if err := get.MarkFlagRequired("status"); err != nil {
		panic(err)
	}
	runs.AddCommand(get)

	free := &cobra.Command{Use: "version [flags]", Short: "Version", Run: func(*cobra.Command, []string) {}}
	hidden := &cobra.Command{Use: "secret", Short: "Hidden", Hidden: true, Run: func(*cobra.Command, []string) {}}
	root.AddCommand(runs, free, hidden)
	return root
}

func find(t *testing.T, tree cmdinfo.Tree, path string) cmdinfo.Command {
	t.Helper()
	for i := range tree.Commands {
		if tree.Commands[i].Path == path {
			return tree.Commands[i]
		}
	}
	t.Fatalf("command %q not in tree: %+v", path, tree.Commands)
	return cmdinfo.Command{}
}

func TestDescribeCommandsArgsAndFlags(t *testing.T) {
	t.Parallel()
	tree := cmdinfo.Describe(sampleTree())
	if tree.Name != "demo" {
		t.Errorf("Name = %q", tree.Name)
	}
	get := find(t, tree, "demo runs get")
	if get.Short != "Get a run" || get.Long != "Gets one run." || get.Example != "  demo runs get run_1" || len(get.Aliases) != 1 || !get.Runnable {
		t.Errorf("get = %+v", get)
	}
	if len(get.Args) != 2 || get.Args[0] != (cmdinfo.Arg{Name: "run-id", Required: true}) || get.Args[1] != (cmdinfo.Arg{Name: "field", Variadic: true}) {
		t.Errorf("args = %+v", get.Args)
	}
	byName := map[string]cmdinfo.Flag{}
	for _, f := range get.Flags {
		byName[f.Name] = f
	}
	if f := byName["limit"]; f.Type != "int" || f.Default != "50" || f.Required || f.Usage != "page size" {
		t.Errorf("limit = %+v", f)
	}
	if f := byName["status"]; f.Type != "string" || !f.Required {
		t.Errorf("status = %+v", f)
	}
	if _, ok := byName["format"]; ok {
		t.Error("a global flag was listed on the command")
	}
}

func TestDescribeGlobalFlagsAndGroups(t *testing.T) {
	t.Parallel()
	tree := cmdinfo.Describe(sampleTree())
	names := make([]string, 0, len(tree.GlobalFlags))
	for _, f := range tree.GlobalFlags {
		names = append(names, f.Name)
		if f.Name == "format" && (f.Shorthand != "o" || f.Default != "table") {
			t.Errorf("format = %+v", f)
		}
	}
	if len(names) != 2 || names[0] != "format" || names[1] != "quiet" {
		t.Errorf("global flags = %v", names)
	}
	if runs := find(t, tree, "demo runs"); runs.Runnable || len(runs.Args) != 0 {
		t.Errorf("a group should not be runnable: %+v", runs)
	}
}

func TestDescribeNeedsKeyIsInheritedAndHiddenIsSkipped(t *testing.T) {
	t.Parallel()
	tree := cmdinfo.Describe(sampleTree())
	if !find(t, tree, "demo runs").NeedsKey || !find(t, tree, "demo runs get").NeedsKey {
		t.Error("needs_key should apply to the group and its subcommands")
	}
	if find(t, tree, "demo version").NeedsKey || find(t, tree, "demo").NeedsKey {
		t.Error("needs_key leaked to commands that do not call the API")
	}
	for _, c := range tree.Commands {
		if c.Path == "demo secret" || c.Path == "demo help" {
			t.Errorf("%q should not be listed", c.Path)
		}
	}
	// The optional [flags] token of a Use line is no argument.
	if v := find(t, tree, "demo version"); len(v.Args) != 0 {
		t.Errorf("version args = %+v", v.Args)
	}
}

func TestTreeJSONShapeIsStable(t *testing.T) {
	t.Parallel()
	tree := cmdinfo.Describe(sampleTree())
	tree.ExitCodes = []map[string]any{{"code": 0}}
	data, err := json.Marshal(tree)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"name", "global_flags", "commands", "exit_codes"} {
		if _, ok := got[key]; !ok {
			t.Errorf("tree has no %q key: %s", key, data)
		}
	}
	first := got["commands"].([]any)[0].(map[string]any)
	for _, key := range []string{"path", "short", "runnable", "args", "flags", "needs_key"} {
		if _, ok := first[key]; !ok {
			t.Errorf("command has no %q key: %v", key, first)
		}
	}
	// args and flags are arrays, never null, so a consumer needs no nil check.
	if _, ok := first["args"].([]any); !ok {
		t.Errorf("args = %v, want an array", first["args"])
	}
}
