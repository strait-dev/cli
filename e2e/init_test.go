//go:build e2e

// Package e2e holds end-to-end tests that need tools outside this repository.
package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/strait-dev/cli/internal/scaffold"
)

const (
	// straitTSPackageEnv names the @strait/ts to install: the path of a packed
	// tarball (npm pack, bun pm pack) or a version or range such as 0.7.0.
	straitTSPackageEnv = "STRAIT_TS_PACKAGE"
	straitTSDependency = "@strait/ts"
	stepTimeout        = 10 * time.Minute
)

// TestE2EInitTemplatesTypecheck writes each host template, installs its
// dependencies, and runs its typecheck and test scripts. It needs @strait/ts
// 0.7.0, which is not published yet, so it skips unless STRAIT_TS_PACKAGE is set.
func TestE2EInitTemplatesTypecheck(t *testing.T) {
	pkg := os.Getenv(straitTSPackageEnv)
	if pkg == "" {
		t.Skipf("%s is not set: pass a tarball path or a version of @strait/ts 0.7.0 "+
			"(for example %s=/path/to/strait-ts-0.7.0.tgz) to run this test", straitTSPackageEnv, straitTSPackageEnv)
	}
	if _, err := exec.LookPath("npm"); err != nil {
		t.Skipf("npm is not on PATH: %v", err)
	}
	spec, err := dependencySpec(pkg)
	if err != nil {
		t.Fatalf("%s: %v", straitTSPackageEnv, err)
	}

	for _, host := range scaffold.Hosts() {
		t.Run(host, func(t *testing.T) {
			dest := t.TempDir()
			if _, err := scaffold.Write(dest, scaffold.Options{Host: host, ProjectName: "e2e-" + host}); err != nil {
				t.Fatalf("scaffold.Write: %v", err)
			}
			if err := pinStraitTS(filepath.Join(dest, "package.json"), spec); err != nil {
				t.Fatalf("pin %s: %v", straitTSDependency, err)
			}

			runStep(t, dest, nil, "npm", "install", "--no-audit", "--no-fund")
			runStep(t, dest, nil, "npm", "run", "typecheck")
			runStep(t, dest, []string{"STRAIT_TEST=1"}, "npm", "test")
		})
	}
}

// dependencySpec turns the environment value into a package.json dependency
// value: file:<absolute path> for a tarball, the value itself otherwise.
func dependencySpec(value string) (string, error) {
	if _, err := os.Stat(value); err == nil {
		abs, err := filepath.Abs(value)
		if err != nil {
			return "", fmt.Errorf("resolve %s: %w", value, err)
		}
		return "file:" + abs, nil
	}
	return value, nil
}

// pinStraitTS rewrites the @strait/ts dependency in a package.json.
func pinStraitTS(path, spec string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	deps, ok := doc["dependencies"].(map[string]any)
	if !ok {
		return fmt.Errorf("%s has no dependencies", path)
	}
	deps[straitTSDependency] = spec
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("encode %s: %w", path, err)
	}
	if err := os.WriteFile(path, out, 0o600); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

func runStep(t *testing.T, dir string, env []string, name string, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), stepTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v failed: %v\n%s", name, args, err, out)
	}
}
