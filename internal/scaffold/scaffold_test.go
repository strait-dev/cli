package scaffold_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/strait-dev/cli/internal/scaffold"
)

// expectedFiles lists, per host, the files every project must have. The files
// common to all hosts are added by commonFiles.
var expectedFiles = map[string][]string{
	"vercel":     {"app/api/strait/route.ts", "app/layout.tsx", "app/page.tsx", "next.config.mjs"},
	"cloudflare": {"src/index.ts", "wrangler.jsonc"},
	"express":    {"src/server.ts"},
	"lambda":     {"src/handler.ts", "src/dev.ts"},
	"netlify":    {"netlify/functions/strait.ts", "netlify.toml", "public/index.html"},
}

var commonFiles = []string{
	"package.json",
	"tsconfig.json",
	".gitignore",
	"AGENTS.md",
	".claude/skills/strait/SKILL.md",
	"src/workflows/hello.ts",
	"src/workflows/hello.test.ts",
}

func TestHosts(t *testing.T) {
	t.Parallel()

	want := []string{"cloudflare", "express", "lambda", "netlify", "vercel"}
	if got := scaffold.Hosts(); !slices.Equal(got, want) {
		t.Fatalf("Hosts() = %v, want %v", got, want)
	}
}

func TestInitEmptyFolder(t *testing.T) {
	t.Parallel()

	for _, host := range scaffold.Hosts() {
		t.Run(host, func(t *testing.T) {
			t.Parallel()
			dest := filepath.Join(t.TempDir(), "My App")

			report, err := scaffold.Write(dest, scaffold.Options{Host: host, ProjectName: "My App"})
			if err != nil {
				t.Fatalf("Write: %v", err)
			}

			for _, rel := range append(slices.Clone(commonFiles), expectedFiles[host]...) {
				if _, err := os.Stat(filepath.Join(dest, filepath.FromSlash(rel))); err != nil {
					t.Errorf("file %s missing: %v", rel, err)
				}
				if !slices.Contains(report.Created, rel) {
					t.Errorf("report.Created does not list %s", rel)
				}
			}
			if len(report.Skipped) != 0 || len(report.Updated) != 0 {
				t.Errorf("empty folder: skipped=%v updated=%v, want none", report.Skipped, report.Updated)
			}
			if report.ProjectName != "my-app" {
				t.Errorf("ProjectName = %q, want my-app", report.ProjectName)
			}

			assertPackageJSON(t, dest, "my-app")
			assertNoPlaceholders(t, dest)
		})
	}
}

func assertPackageJSON(t *testing.T, dest, name string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dest, "package.json"))
	if err != nil {
		t.Fatalf("read package.json: %v", err)
	}
	var pkg struct {
		Name    string            `json:"name"`
		Scripts map[string]string `json:"scripts"`
	}
	if err := json.Unmarshal(raw, &pkg); err != nil {
		t.Fatalf("package.json is not valid JSON: %v\n%s", err, raw)
	}
	if pkg.Name != name {
		t.Errorf("package name = %q, want %q", pkg.Name, name)
	}
	for _, script := range []string{"dev", "test", "build", "typecheck"} {
		if pkg.Scripts[script] == "" {
			t.Errorf("package.json has no %q script", script)
		}
	}
}

// assertNoPlaceholders fails when a template directive survived rendering.
func assertNoPlaceholders(t *testing.T, dest string) {
	t.Helper()
	err := filepath.WalkDir(dest, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if strings.Contains(string(raw), "{{.") || strings.HasSuffix(p, ".tmpl") {
			t.Errorf("%s still holds a template directive", p)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
}

// TestAgentFilesPointToTheGuide keeps the loop in one place, `strait guide`: AGENTS.md carries the
// layout and the rules for workflow code and points to the guide, and the skill points to both.
func TestAgentFilesPointToTheGuide(t *testing.T) {
	t.Parallel()

	dest := t.TempDir()
	if _, err := scaffold.Write(dest, scaffold.Options{Host: "express", ProjectName: "demo"}); err != nil {
		t.Fatalf("Write: %v", err)
	}
	want := map[string][]string{
		"AGENTS.md":                      {"## Strait", "run `strait guide` and follow its loop", "done when", "step.run", "deterministic", "@strait/ts/serve"},
		".claude/skills/strait/SKILL.md": {"name: strait", "`## Strait` section of `AGENTS.md`", "`strait guide`", "done when"},
	}
	for rel, phrases := range want {
		raw, err := os.ReadFile(filepath.Join(dest, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		for _, phrase := range phrases {
			if !strings.Contains(string(raw), phrase) {
				t.Errorf("%s does not hold %q", rel, phrase)
			}
		}
	}
}

func TestInitTwiceChangesNothing(t *testing.T) {
	t.Parallel()

	for _, host := range scaffold.Hosts() {
		t.Run(host, func(t *testing.T) {
			t.Parallel()
			dest := t.TempDir()
			opts := scaffold.Options{Host: host, ProjectName: "demo"}

			first, err := scaffold.Write(dest, opts)
			if err != nil {
				t.Fatalf("first Write: %v", err)
			}
			before := snapshot(t, dest)

			second, err := scaffold.Write(dest, opts)
			if err != nil {
				t.Fatalf("second Write: %v", err)
			}
			after := snapshot(t, dest)

			if len(second.Created) != 0 || len(second.Updated) != 0 {
				t.Errorf("second run created=%v updated=%v, want none", second.Created, second.Updated)
			}
			wantSkipped := append(slices.Clone(first.Created), first.Updated...)
			slices.Sort(wantSkipped)
			gotSkipped := slices.Clone(second.Skipped)
			slices.Sort(gotSkipped)
			if !slices.Equal(gotSkipped, wantSkipped) {
				t.Errorf("second run skipped %v, want %v", gotSkipped, wantSkipped)
			}
			if !mapsEqual(before, after) {
				t.Errorf("second run changed the folder")
			}
		})
	}
}

func TestInitNeverOverwrites(t *testing.T) {
	t.Parallel()

	for _, host := range scaffold.Hosts() {
		t.Run(host, func(t *testing.T) {
			t.Parallel()
			dest := t.TempDir()
			mine := map[string]string{
				"package.json":                   `{"name":"mine"}`,
				"tsconfig.json":                  "mine tsconfig",
				".gitignore":                     "mine\n",
				"src/workflows/hello.ts":         "mine hello",
				".claude/skills/strait/SKILL.md": "mine skill",
			}
			for rel, content := range mine {
				writeFile(t, dest, rel, content)
			}

			report, err := scaffold.Write(dest, scaffold.Options{Host: host, ProjectName: "demo"})
			if err != nil {
				t.Fatalf("Write: %v", err)
			}

			for rel, content := range mine {
				if got := readFile(t, dest, rel); got != content {
					t.Errorf("%s was changed to %q, want %q", rel, got, content)
				}
				if !slices.Contains(report.Skipped, rel) {
					t.Errorf("report.Skipped does not list %s", rel)
				}
			}
			// The files that were missing are still added.
			if _, err := os.Stat(filepath.Join(dest, "src", "workflows", "hello.test.ts")); err != nil {
				t.Errorf("missing file was not added: %v", err)
			}
		})
	}
}

func TestAgentsSectionAppendedOnce(t *testing.T) {
	t.Parallel()

	dest := t.TempDir()
	const existing = "# My project\n\nRules I wrote.\n"
	writeFile(t, dest, "AGENTS.md", existing)
	opts := scaffold.Options{Host: "vercel", ProjectName: "demo"}

	first, err := scaffold.Write(dest, opts)
	if err != nil {
		t.Fatalf("first Write: %v", err)
	}
	if !slices.Contains(first.Updated, "AGENTS.md") {
		t.Errorf("first run Updated = %v, want AGENTS.md", first.Updated)
	}
	got := readFile(t, dest, "AGENTS.md")
	if !strings.HasPrefix(got, existing) {
		t.Errorf("existing AGENTS.md text was not kept at the top:\n%s", got)
	}

	second, err := scaffold.Write(dest, opts)
	if err != nil {
		t.Fatalf("second Write: %v", err)
	}
	if slices.Contains(second.Updated, "AGENTS.md") || !slices.Contains(second.Skipped, "AGENTS.md") {
		t.Errorf("second run updated=%v skipped=%v, want AGENTS.md skipped", second.Updated, second.Skipped)
	}
	final := readFile(t, dest, "AGENTS.md")
	if final != got {
		t.Errorf("second run changed AGENTS.md")
	}
	if n := strings.Count(final, "<!-- strait:begin -->"); n != 1 {
		t.Errorf("begin marker appears %d times, want 1", n)
	}
	if n := strings.Count(final, "<!-- strait:end -->"); n != 1 {
		t.Errorf("end marker appears %d times, want 1", n)
	}
}

func TestAgentsSectionAddedWithoutTrailingNewline(t *testing.T) {
	t.Parallel()

	dest := t.TempDir()
	writeFile(t, dest, "AGENTS.md", "no newline at end")
	if _, err := scaffold.Write(dest, scaffold.Options{Host: "lambda", ProjectName: "demo"}); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if got := readFile(t, dest, "AGENTS.md"); !strings.Contains(got, "no newline at end\n\n<!-- strait:begin -->") {
		t.Errorf("section is not separated by a blank line:\n%s", got)
	}
}

func TestUnknownHost(t *testing.T) {
	t.Parallel()

	dest := filepath.Join(t.TempDir(), "never")
	_, err := scaffold.Write(dest, scaffold.Options{Host: "heroku", ProjectName: "demo"})
	if !errors.Is(err, scaffold.ErrUnknownHost) {
		t.Fatalf("err = %v, want ErrUnknownHost", err)
	}
	for _, host := range scaffold.Hosts() {
		if !strings.Contains(err.Error(), host) {
			t.Errorf("error %q does not list host %q", err, host)
		}
	}
	if _, statErr := os.Stat(dest); !os.IsNotExist(statErr) {
		t.Errorf("an unknown host created %s", dest)
	}
}

func TestProjectName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		option  string
		folder  string
		want    string
		wantErr bool
	}{
		{name: "plain", option: "demo", folder: "x", want: "demo"},
		{name: "spaces and caps", option: "My Cool App", folder: "x", want: "my-cool-app"},
		{name: "from folder", option: "", folder: "Order Flow", want: "order-flow"},
		{name: "trims dashes", option: "--demo--", folder: "x", want: "demo"},
		{name: "nothing usable", option: "!!!", folder: "x", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dest := filepath.Join(t.TempDir(), tt.folder)
			report, err := scaffold.Write(dest, scaffold.Options{Host: "express", ProjectName: tt.option})
			if tt.wantErr {
				if !errors.Is(err, scaffold.ErrInvalidProjectName) {
					t.Fatalf("err = %v, want ErrInvalidProjectName", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Write: %v", err)
			}
			if report.ProjectName != tt.want {
				t.Errorf("ProjectName = %q, want %q", report.ProjectName, tt.want)
			}
		})
	}
}

func TestReportJSON(t *testing.T) {
	t.Parallel()

	dest := t.TempDir()
	opts := scaffold.Options{Host: "netlify", ProjectName: "demo"}
	if _, err := scaffold.Write(dest, opts); err != nil {
		t.Fatalf("Write: %v", err)
	}
	report, err := scaffold.Write(dest, opts)
	if err != nil {
		t.Fatalf("second Write: %v", err)
	}
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	for _, key := range []string{"host", "project_name", "created", "updated", "skipped"} {
		if _, ok := decoded[key]; !ok {
			t.Errorf("JSON has no %q key: %s", key, raw)
		}
	}
	if decoded["created"] == nil || decoded["updated"] == nil {
		t.Errorf("empty lists must be arrays, not null: %s", raw)
	}
}

func writeFile(t *testing.T, dest, rel, content string) {
	t.Helper()
	p := filepath.Join(dest, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
}

func readFile(t *testing.T, dest, rel string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dest, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(raw)
}

// snapshot maps every file under dest to its content.
func snapshot(t *testing.T, dest string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dest, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		out[p] = string(raw)
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	return out
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
