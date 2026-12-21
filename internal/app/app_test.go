package app_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/strait-dev/cli/internal/app"
)

// fixture writes files, keyed by path under the returned folder.
func fixture(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

const basePackage = `{"name":"demo","scripts":{"dev":"node server.js","test":"vitest run","build":"tsc"}}`

func TestDetectPackageManager(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		files map[string]string
		want  app.PackageManager
	}{
		{"pnpm lockfile", map[string]string{"package.json": basePackage, "pnpm-lock.yaml": ""}, app.PNPM},
		{"yarn lockfile", map[string]string{"package.json": basePackage, "yarn.lock": ""}, app.Yarn},
		{"bun text lockfile", map[string]string{"package.json": basePackage, "bun.lock": ""}, app.Bun},
		{"bun binary lockfile", map[string]string{"package.json": basePackage, "bun.lockb": ""}, app.Bun},
		{"npm lockfile", map[string]string{"package.json": basePackage, "package-lock.json": "{}"}, app.NPM},
		{"two lockfiles, bun first", map[string]string{"package.json": basePackage, "package-lock.json": "{}", "bun.lock": ""}, app.Bun},
		{"no lockfile, packageManager field", map[string]string{"package.json": `{"packageManager":"pnpm@9.1.0"}`}, app.PNPM},
		{"lockfile beats the field", map[string]string{"package.json": `{"packageManager":"pnpm@9.1.0"}`, "yarn.lock": ""}, app.Yarn},
		{"nothing says", map[string]string{"package.json": basePackage}, app.NPM},
		{"unknown field value", map[string]string{"package.json": `{"packageManager":"deno@2"}`}, app.NPM},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := app.Detect(fixture(t, tt.files))
			if err != nil {
				t.Fatal(err)
			}
			if got.PackageManager != tt.want {
				t.Errorf("PackageManager = %q, want %q", got.PackageManager, tt.want)
			}
		})
	}
}

func TestDetectHost(t *testing.T) {
	t.Parallel()
	pkg := func(deps string) string { return `{"name":"x","dependencies":{` + deps + `}}` }
	tests := []struct {
		name  string
		files map[string]string
		want  app.Host
	}{
		{"vercel.json", map[string]string{"package.json": pkg(""), "vercel.json": "{}"}, app.HostVercel},
		{"vercel dependency", map[string]string{"package.json": pkg(`"@vercel/node":"^5"`)}, app.HostVercel},
		{"wrangler.toml", map[string]string{"package.json": pkg(""), "wrangler.toml": ""}, app.HostCloudflare},
		{"wrangler.jsonc", map[string]string{"package.json": pkg(""), "wrangler.jsonc": "{}"}, app.HostCloudflare},
		{"cloudflare dependency", map[string]string{"package.json": `{"devDependencies":{"wrangler":"^4"}}`}, app.HostCloudflare},
		{"netlify.toml", map[string]string{"package.json": pkg(""), "netlify.toml": ""}, app.HostNetlify},
		{"netlify dependency", map[string]string{"package.json": pkg(`"@netlify/functions":"^3"`)}, app.HostNetlify},
		{"serverless.yml", map[string]string{"package.json": pkg(""), "serverless.yml": ""}, app.HostLambda},
		{"aws-lambda types", map[string]string{"package.json": `{"devDependencies":{"@types/aws-lambda":"^8"}}`}, app.HostLambda},
		{"express dependency", map[string]string{"package.json": pkg(`"express":"^5"`)}, app.HostExpress},
		{"vercel beats express", map[string]string{"package.json": pkg(`"express":"^5"`), "vercel.json": "{}"}, app.HostVercel},
		{"config file beats a dependency", map[string]string{"package.json": pkg(`"@vercel/node":"^5"`), "netlify.toml": ""}, app.HostNetlify},
		{"unknown", map[string]string{"package.json": pkg(`"left-pad":"1"`)}, app.HostUnknown},
		{"similar name is not a match", map[string]string{"package.json": pkg(`"vercel-ish":"1"`)}, app.HostUnknown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := app.Detect(fixture(t, tt.files))
			if err != nil {
				t.Fatal(err)
			}
			if got.Host != tt.want {
				t.Errorf("Host = %q, want %q", got.Host, tt.want)
			}
		})
	}
}

func TestDetectScripts(t *testing.T) {
	t.Parallel()
	dir := fixture(t, map[string]string{"package.json": basePackage})
	got, err := app.Detect(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "demo" || got.Dir != dir {
		t.Errorf("Name/Dir = %q %q", got.Name, got.Dir)
	}
	if got.Scripts["dev"] != "node server.js" || !got.HasScript("test") || got.HasScript("deploy") {
		t.Errorf("Scripts = %v", got.Scripts)
	}
	if want := []string{"build", "dev", "test"}; !slices.Equal(got.ScriptNames(), want) {
		t.Errorf("ScriptNames = %v, want %v", got.ScriptNames(), want)
	}
}

func TestDetectErrors(t *testing.T) {
	t.Parallel()
	if _, err := app.Detect(t.TempDir()); !errors.Is(err, app.ErrNoPackageJSON) {
		t.Errorf("empty folder: err = %v, want ErrNoPackageJSON", err)
	}
	if _, err := app.Detect(fixture(t, map[string]string{"package.json": "{not json"})); err == nil {
		t.Error("broken package.json: want an error")
	}
}
