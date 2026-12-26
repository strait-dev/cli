package app

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"strings"
)

// Imports of the SDK that tell how Strait reaches the code.
const (
	importServe  = "@strait/ts/serve"
	importWorker = "@strait/ts/worker"
)

// maxScannedFiles bounds the walk of RunsOnWorker, so a huge folder costs little.
const maxScannedFiles = 5000

// errScanDone ends the walk early.
var errScanDone = errors.New("scan done")

// skippedDirs hold dependencies and build output, never the project's own code.
var skippedDirs = map[string]bool{
	"node_modules": true, ".git": true, "dist": true, "build": true, "out": true, "coverage": true,
	".next": true, ".netlify": true, ".vercel": true, ".wrangler": true, ".turbo": true, ".svelte-kit": true,
}

// sourceExts are the files that can import the SDK.
var sourceExts = map[string]bool{".ts": true, ".tsx": true, ".mts": true, ".cts": true, ".js": true, ".jsx": true, ".mjs": true, ".cjs": true}

// RunsOnWorker reports whether the project in dir runs its code on a worker only: a source file imports
// @strait/ts/worker and none imports @strait/ts/serve. Such an app opens no URL for Strait to call; the
// worker connects to Strait itself. A project with a serve entry is not a worker app, even when it has a
// worker too. The walk stays inside dir: a link out of it is not followed.
func RunsOnWorker(dir string) (bool, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false, fmt.Errorf("open %s: %w", dir, err)
	}
	defer func() { _ = root.Close() }()
	scan := importScan{fsys: root.FS()}
	if err := fs.WalkDir(scan.fsys, ".", scan.visit); err != nil && !errors.Is(err, errScanDone) {
		return false, fmt.Errorf("look for the SDK imports in %s: %w", dir, err)
	}
	return scan.worker && !scan.serve, nil
}

// importScan records which SDK entry points the files of a project import.
type importScan struct {
	fsys    fs.FS
	serve   bool
	worker  bool
	scanned int
}

// visit is the fs.WalkDirFunc of the scan. It ends the walk once a serve import is found.
func (s *importScan) visit(name string, d fs.DirEntry, err error) error {
	switch {
	case err != nil:
		return err
	case d.IsDir():
		if name != "." && skippedDirs[d.Name()] {
			return fs.SkipDir
		}
		return nil
	case !sourceExts[strings.ToLower(path.Ext(name))]:
		return nil
	}
	s.scanned++
	if s.scanned > maxScannedFiles {
		return errScanDone
	}
	raw, err := fs.ReadFile(s.fsys, name)
	if err != nil {
		return fmt.Errorf("read %s: %w", name, err)
	}
	s.serve = s.serve || bytes.Contains(raw, []byte(importServe))
	s.worker = s.worker || bytes.Contains(raw, []byte(importWorker))
	if s.serve {
		return errScanDone
	}
	return nil
}
