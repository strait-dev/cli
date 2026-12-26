package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/strait-dev/cli/internal/api"
	"github.com/strait-dev/cli/internal/api/gen"
	"github.com/strait-dev/cli/internal/styles"
)

const (
	// maxBundleBytes is the size the server accepts for a bundle.
	maxBundleBytes = 1 << 20
	applyKeyPrefix = "apply_"
	applyKeyHexLen = 32
	actionCreate   = "CREATE"
	actionUpdate   = "UPDATE"
)

// defaultBundleFiles are tried in order in the current folder.
var defaultBundleFiles = []string{"strait.bundle.yaml", "strait.bundle.yml", "strait.bundle.json"}

// bundleRow is one line of the diff.
type bundleRow struct {
	Action       string   `json:"action"`
	ResourceType string   `json:"resource_type"`
	Slug         string   `json:"slug"`
	Path         string   `json:"path"`
	Fields       []string `json:"fields"`
	Details      string   `json:"details,omitempty"`
}

// bundleOutput is what `strait diff` and `strait apply` print.
type bundleOutput struct {
	File        string      `json:"file"`
	Environment string      `json:"environment,omitempty"`
	Checksum    string      `json:"checksum"`
	Applied     bool        `json:"applied"`
	Created     int64       `json:"created"`
	Updated     int64       `json:"updated"`
	Skipped     int64       `json:"skipped"`
	Failed      int64       `json:"failed"`
	Diff        []bundleRow `json:"diff"`
	Written     []string    `json:"written,omitempty"`
}

func newDiffCommand(state *appState) *cobra.Command {
	var env string
	cmd := &cobra.Command{
		Use:   "diff [bundle-file]",
		Short: "Show what apply would change, and the problems of the bundle, without writing anything",
		Long: `Reads a bundle file (YAML or JSON; by default strait.bundle.yaml, then .yml, then .json in this folder),
asks the server to check it against the project, and prints what an apply would CREATE, UPDATE or SKIP,
with the fields that change. A problem in the bundle is named with its path, such as resources.jobs[2].slug.
Nothing is written. The result carries a checksum that apply sends back.`,
		Example: "  strait diff\n  strait diff ops/strait.bundle.yaml --env production",
		Args:    usageArgs(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runBundle(cmd.Context(), state, args, env, false, false)
		},
	}
	addEnvFlag(cmd, &env)
	return needsKey(cmd)
}

func newApplyCommand(state *appState) *cobra.Command {
	var (
		env string
		yes bool
	)
	cmd := &cobra.Command{
		Use:   "apply [bundle-file]",
		Short: "Apply the project's configuration bundle: jobs, workflows, pipelines, schedules, environments and more",
		Long: `Checks the bundle (as "strait diff" does), prints the diff, then applies exactly that diff: it sends the
checksum of the check, and the server refuses with 409 if the project or the bundle changed since. Nothing is
deleted. The bundle is applied all or none.

Without a terminal it needs --yes, and exits 3 without it. An apply that would change nothing writes nothing.`,
		Example: "  strait apply --env production --yes\n  strait apply ops/strait.bundle.yaml --yes",
		Args:    usageArgs(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runBundle(cmd.Context(), state, args, env, true, yes)
		},
	}
	addEnvFlag(cmd, &env)
	cmd.Flags().BoolVar(&yes, "yes", false, "apply without asking (required when there is no terminal)")
	return needsKey(cmd)
}

func addEnvFlag(cmd *cobra.Command, env *string) {
	cmd.Flags().StringVar(env, "env", "", "the environment you mean, such as production; it is named in the output (the bundle API is project-wide)")
}

func runBundle(ctx context.Context, state *appState, args []string, env string, doApply, yes bool) error {
	name, text, err := readBundle(".", args)
	if err != nil {
		return err
	}
	client, err := state.newAPIClient()
	if err != nil {
		return err
	}
	checked, err := client.CheckBundleWithResponse(ctx, gen.CheckBundleRequest{Bundle: text})
	if err != nil {
		return bundleFailure(ctx, client, err, name)
	}
	res := checked.JSON200
	if res == nil {
		return &api.Error{Code: api.CodeUnexpected, Message: "the server's check answered no result", Hint: "run `strait version --check-server`"}
	}
	out := newBundleOutput(name, env, res)
	if err := printBundle(state, out, !doApply); err != nil || !doApply {
		return err
	}
	if out.Created+out.Updated == 0 {
		styles.Fprintln(state.errOut(), "nothing to apply: the project already matches the bundle")
		return printApplied(state, out)
	}
	if err := requireConfirmation(state, fmt.Sprintf("apply %d create and %d update from %s", out.Created, out.Updated, name), yes); err != nil {
		return err
	}
	done, err := applyBundle(ctx, client, name, env, text, res.Checksum)
	if err != nil {
		return err
	}
	return printApplied(state, done)
}

// applyBundle applies the bundle the check read, under an idempotency key made from its checksum.
func applyBundle(ctx context.Context, client *api.Client, name, env, text, checksum string) (bundleOutput, error) {
	applyCtx := api.WithIdempotencyKey(ctx, applyKey(checksum))
	applied, err := client.ApplyBundleWithResponse(applyCtx, gen.ApplyBundleRequest{Bundle: text, Checksum: checksum})
	if err != nil {
		return bundleOutput{}, bundleFailure(ctx, client, err, name)
	}
	if applied.JSON200 == nil {
		return bundleOutput{}, &api.Error{Code: api.CodeUnexpected, Message: "the server's apply answered no result", Hint: "run `strait diff` to see what changed"}
	}
	done := newBundleOutput(name, env, applied.JSON200)
	done.Applied = true
	if applied.JSON200.Applied != nil {
		for _, a := range *applied.JSON200.Applied {
			done.Written = append(done.Written, strings.ToUpper(a.Action)+" "+a.ResourceType+" "+a.Slug)
		}
	}
	return done, nil
}

func applyKey(checksum string) string {
	sum := sha256.Sum256([]byte(checksum))
	return applyKeyPrefix + hex.EncodeToString(sum[:])[:applyKeyHexLen]
}

// readBundle reads the file named by args, or the first default file of the folder.
func readBundle(dir string, args []string) (name, text string, err error) {
	var candidates []string
	if len(args) == 1 {
		candidates = args
	} else {
		for _, f := range defaultBundleFiles {
			candidates = append(candidates, filepath.Join(dir, f))
		}
	}
	for _, c := range candidates {
		data, rerr := os.ReadFile(c)
		if errors.Is(rerr, os.ErrNotExist) && len(args) == 0 {
			continue
		}
		if rerr != nil {
			return "", "", api.Usagef("check the path of the bundle file", "read the bundle %s: %v", c, errors.Unwrap(rerr))
		}
		if len(data) > maxBundleBytes {
			return "", "", &api.Error{
				Code: api.CodeValidation, Message: fmt.Sprintf("the bundle %s is over 1 MiB", c), Hint: "split it: the server accepts at most 1 MiB and 1000 resources",
			}
		}
		if strings.TrimSpace(string(data)) == "" {
			return "", "", api.Usagef("write the bundle, or pass another file", "the bundle %s is empty", c)
		}
		return filepath.Base(c), string(data), nil
	}
	return "", "", api.Usagef("pass a bundle file: `strait diff ops/strait.bundle.yaml`, or create "+defaultBundleFiles[0],
		"no bundle file found (looked for %s)", strings.Join(defaultBundleFiles, ", "))
}

func newBundleOutput(file, env string, res *gen.BundleResult) bundleOutput {
	out := bundleOutput{
		File: file, Environment: env, Checksum: res.Checksum,
		Created: res.Created, Updated: res.Updated, Skipped: res.Skipped, Failed: res.Failed, Diff: []bundleRow{},
	}
	if res.Diff == nil {
		return out
	}
	for _, e := range *res.Diff {
		row := bundleRow{Action: e.Action, ResourceType: e.ResourceType, Slug: e.Slug, Path: e.Path, Fields: []string{}}
		if e.Fields != nil {
			row.Fields = *e.Fields
		}
		if e.Details != nil {
			row.Details = *e.Details
		}
		out.Diff = append(out.Diff, row)
	}
	return out
}

func (o bundleOutput) lines() []string {
	lines := make([]string, 0, len(o.Diff)+2)
	for _, r := range o.Diff {
		line := fmt.Sprintf("%-6s %s %s (%s)", r.Action, r.ResourceType, r.Slug, r.Path)
		if len(r.Fields) > 0 {
			line += ": " + strings.Join(r.Fields, ", ")
		}
		if r.Details != "" {
			line += " - " + r.Details
		}
		lines = append(lines, line)
	}
	return append(lines, fmt.Sprintf("%d to create, %d to update, %d unchanged", o.Created, o.Updated, o.Skipped))
}

// printBundle prints a diff. A diff is the final output of `strait diff`; in `strait apply` it
// goes to stderr as lines and the result that follows is the machine output.
func printBundle(state *appState, out bundleOutput, final bool) error {
	if final && !isTTYRich(state) {
		return printData(state, out)
	}
	for _, l := range out.lines() {
		styles.Fprintln(state.errOut(), l)
	}
	return nil
}

func printApplied(state *appState, out bundleOutput) error {
	if isTTYRich(state) {
		for _, w := range out.Written {
			styles.Fprintln(state.errOut(), styles.Success(w))
		}
		return nil
	}
	return printData(state, out)
}

// bundleFailure shapes a refusal: a bundle with problems names each path, a changed project says to diff again.
func bundleFailure(ctx context.Context, client *api.Client, err error, file string) error {
	var apiErr *api.Error
	if !errors.As(err, &apiErr) {
		return err
	}
	out := *apiErr
	switch {
	case apiErr.Status == http.StatusUnprocessableEntity && len(apiErr.Details) > 0:
		out.Message = fmt.Sprintf("the bundle %s has %d problem(s): %s", file, len(apiErr.Details), strings.Join(apiErr.Details, "; "))
		out.Field = problemPath(apiErr.Details[0])
		out.Hint = "fix the paths named above in " + file + ", then run `strait diff` again"
		return &out
	case apiErr.Status == http.StatusConflict:
		out.Hint = "the project or the bundle changed since the check: run `strait diff`, read it, then `strait apply` again"
		return &out
	}
	return explainFailure(ctx, client, err)
}

// problemPath is the path at the start of a problem such as "resources.jobs[0].slug (line 4): is required".
func problemPath(problem string) string {
	if i := strings.IndexAny(problem, " :"); i > 0 {
		return problem[:i]
	}
	return problem
}
