// Command genapi regenerates internal/api/gen from the embedded OpenAPI file:
// it lowers the 3.1 document to 3.0, then runs oapi-codegen (a Go tool of this
// module) on the result. Run it with `make generate`.
package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"

	"github.com/strait-dev/cli/internal/api/lower"
)

const (
	specPath   = "internal/spec/openapi.json"
	configPath = "internal/api/gen/cfg.yaml"
	filePerm   = 0o600

	loweredName = "openapi30.json"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := run(ctx)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "genapi:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	doc, err := os.ReadFile(specPath)
	if err != nil {
		return fmt.Errorf("read %s: %w", specPath, err)
	}
	out, err := lower.Lower(doc)
	if err != nil {
		return fmt.Errorf("lower %s: %w", specPath, err)
	}
	dir, err := os.MkdirTemp("", "genapi-")
	if err != nil {
		return fmt.Errorf("make temp dir: %w", err)
	}
	defer os.RemoveAll(dir)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("open temp dir: %w", err)
	}
	defer root.Close()
	if err := root.WriteFile(loweredName, out, filePerm); err != nil {
		return fmt.Errorf("write lowered document: %w", err)
	}
	cmd := exec.CommandContext(ctx, "go", "tool", "oapi-codegen", "-config", configPath, filepath.Join(root.Name(), loweredName)) //nolint:gosec // fixed arguments
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("oapi-codegen: %w", err)
	}
	return nil
}
