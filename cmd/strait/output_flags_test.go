package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// outputFake answers a page of two runs, one run and a trigger, for the output tests.
func outputFake(t *testing.T) *v2Fake {
	t.Helper()
	f := triggerFake(t, []any{wfDoc("wf_01A", "hello", "")}, nil)
	f.handle(t, "GET /v2/runs", 200, func(*http.Request) any {
		return page([]any{runDoc("run_1", "failed", nil), runDoc("run_2", "succeeded", nil)}, "")
	})
	f.handle(t, "GET /v2/runs/{run_id}", 200, func(r *http.Request) any { return runDoc(r.PathValue("run_id"), "succeeded", nil) })
	return f
}

// TestBadOutputOptionsAreUsageErrors proves a format, template or JSONPath that cannot be used exits 3 with a
// hint that names the formats, whether it comes from a flag, the environment or the config file.
func TestBadOutputOptionsAreUsageErrors(t *testing.T) {
	t.Parallel()
	f := outputFake(t)
	tests := []struct {
		name string
		args []string
		vars map[string]string
	}{
		{"unknown format flag", []string{"runs", "list", "--format", "xml"}, nil},
		{"unknown format in the environment", []string{"runs", "list"}, map[string]string{"STRAIT_FORMAT": "xml"}},
		{"go-template without a template", []string{"runs", "list", "--format", "go-template"}, nil},
		{"jsonpath without an expression", []string{"runs", "list", "--format", "jsonpath"}, nil},
		{"template that does not parse", []string{"runs", "list", "--format", "go-template", "--output-template", "{{.id"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			vars := map[string]string{"STRAIT_SERVER": f.url, "STRAIT_API_KEY": oncallKey}
			maps.Copy(vars, tt.vars)
			r := runCLIEnv(t, vars, tt.args...)
			wantExit(t, r, ExitConfigError)
			if !strings.Contains(r.stdout+r.stderr, "go-template needs --output-template") {
				t.Errorf("the hint must name the formats: %s%s", r.stdout, r.stderr)
			}
		})
	}

	t.Run("an unknown format off a terminal answers a JSON error", func(t *testing.T) {
		t.Parallel()
		r := f.cli(t, "runs", "list", "--format", "xml")
		wantExit(t, r, ExitConfigError)
		if code := errorCode(t, r); code == "" {
			t.Errorf("stdout must be the JSON error: %s", r.stdout)
		}
	})

	t.Run("unknown format in the config file", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("format: xml\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		r := runWithConfig(t, path, map[string]string{"STRAIT_SERVER": f.url, "STRAIT_API_KEY": oncallKey}, "runs", "list")
		wantExit(t, r, ExitConfigError)
		if fixed := runWithConfig(t, path, nil, "config", "path"); fixed.code != 0 {
			t.Errorf("a bad format in the config must not stop `strait config path`: exit %d %s", fixed.code, fixed.stdout)
		}
	})
}

// TestQuietPrintsOnlyIDs proves --quiet prints the id of each thing, one per line, for typed answers, single
// objects and the pages of `strait api`.
func TestQuietPrintsOnlyIDs(t *testing.T) {
	t.Parallel()
	f := outputFake(t)
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"a list", []string{"runs", "list", "-q"}, "run_1\nrun_2\n"},
		{"one run", []string{"runs", "get", "run_1", "-q"}, "run_1\n"},
		{"a trigger", []string{"trigger", "hello", "-q"}, "run_wf\n"},
		{"a page from api", []string{"api", "call", "list-runs", "-q"}, "run_1\nrun_2\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := f.cli(t, tt.args...)
			wantExit(t, r, 0)
			if r.stdout != tt.want {
				t.Errorf("stdout = %q, want %q", r.stdout, tt.want)
			}
		})
	}
}

// TestListsInLineFormatsPrintItems proves csv and jsonl print the items of a list, not the page around them.
func TestListsInLineFormatsPrintItems(t *testing.T) {
	t.Parallel()
	f := outputFake(t)

	jsonl := f.cli(t, "runs", "list", "--format", "jsonl")
	wantExit(t, jsonl, 0)
	lines := strings.Split(strings.TrimSpace(jsonl.stdout), "\n")
	if len(lines) != 2 {
		t.Fatalf("jsonl lines = %d, want one per run:\n%s", len(lines), jsonl.stdout)
	}
	for i, line := range lines {
		var run map[string]any
		if err := json.Unmarshal([]byte(line), &run); err != nil || run["id"] == nil {
			t.Errorf("line %d is not a run: %s", i, line)
		}
	}

	csv := f.cli(t, "runs", "list", "--format", "csv")
	wantExit(t, csv, 0)
	rows := strings.Split(strings.TrimSpace(csv.stdout), "\n")
	if len(rows) != 3 || !strings.Contains(rows[0], "id") || strings.Contains(rows[0], "has_more") {
		t.Errorf("csv must be a header and one row per run:\n%s", csv.stdout)
	}
}

// TestNamedTableFormatIsHonoredOffATerminal proves --format table and STRAIT_FORMAT=table print a table when
// stdout is not a terminal, while a table from the config still becomes JSON there.
func TestNamedTableFormatIsHonoredOffATerminal(t *testing.T) {
	t.Parallel()
	f := outputFake(t)

	for _, r := range []result{
		f.cli(t, "runs", "list", "--format", "table"),
		runCLIEnv(t, map[string]string{"STRAIT_SERVER": f.url, "STRAIT_API_KEY": oncallKey, "STRAIT_FORMAT": "table"}, "runs", "list"),
	} {
		wantExit(t, r, 0)
		if strings.HasPrefix(strings.TrimSpace(r.stdout), "{") || !strings.Contains(r.stdout, "run_1") {
			t.Errorf("a named table must print a table, got %s", r.stdout)
		}
	}

	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("format: table\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := runWithConfig(t, path, map[string]string{"STRAIT_SERVER": f.url, "STRAIT_API_KEY": oncallKey}, "runs", "list")
	wantExit(t, r, 0)
	if !strings.HasPrefix(strings.TrimSpace(r.stdout), "{") {
		t.Errorf("a table from the config must be JSON off a terminal, got %s", r.stdout)
	}
}

// TestRootVersionAndHelpHint proves `strait --version` prints the version and a bad root flag names
// `strait --help`, not `strait strait --help`.
func TestRootVersionAndHelpHint(t *testing.T) {
	t.Parallel()
	v := runCLI(t, "--version")
	wantExit(t, v, 0)
	if !strings.HasPrefix(v.stdout, "strait version "+version) {
		t.Errorf("--version = %q", v.stdout)
	}

	bad := runCLI(t, "--no-such-flag")
	wantExit(t, bad, ExitConfigError)
	if strings.Contains(bad.stdout, strings.Repeat("strait ", 2)) || !strings.Contains(bad.stdout, "strait --help") {
		t.Errorf("hint = %s", bad.stdout)
	}
}
