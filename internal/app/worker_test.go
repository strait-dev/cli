package app_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/strait-dev/cli/internal/app"
)

// TestRunsOnWorker proves a project is a worker app only when it imports the worker and no serve entry,
// and that dependencies and build output do not count.
func TestRunsOnWorker(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		files map[string]string
		want  bool
	}{
		{"worker only", map[string]string{"src/worker.ts": `import { createWorker } from "@strait/ts/worker";`}, true},
		{"serve only", map[string]string{"src/server.ts": `import { toExpressHandler } from "@strait/ts/serve/express";`}, false},
		{"serve and worker", map[string]string{
			"src/worker.ts": `import { createWorker } from "@strait/ts/worker";`,
			"src/route.ts":  `import { serve } from "@strait/ts/serve";`,
		}, false},
		{"no SDK import", map[string]string{"src/index.ts": `export const a = 1;`}, false},
		{"worker only in node_modules", map[string]string{
			"node_modules/x/index.js": `require("@strait/ts/worker")`,
			"src/index.ts":            `export const a = 1;`,
		}, false},
		{"serve only in build output", map[string]string{
			"src/worker.mts":  `import { createWorker } from "@strait/ts/worker";`,
			"dist/server.js":  `import { serve } from "@strait/ts/serve";`,
			"README.md":       "@strait/ts/serve",
			"notes/serve.txt": "@strait/ts/serve",
		}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			for name, body := range tt.files {
				path := filepath.Join(dir, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			got, err := app.RunsOnWorker(dir)
			if err != nil {
				t.Fatalf("RunsOnWorker: %v", err)
			}
			if got != tt.want {
				t.Fatalf("RunsOnWorker = %v, want %v", got, tt.want)
			}
		})
	}
}
