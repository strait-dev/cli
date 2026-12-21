package credentials

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
)

const (
	dirMode      = 0o700
	fileMode     = 0o600
	fileDirName  = "strait"
	fileBaseName = "credentials"

	// goosWindows is runtime.GOOS on Windows, where file modes do not apply.
	goosWindows = "windows"
)

// fileStore keeps keys of named contexts in one JSON file.
type fileStore struct {
	path string
}

func newFileStore(configDir string) fileStore {
	return fileStore{path: filepath.Join(configDir, fileDirName, fileBaseName)}
}

// read returns the contexts of the file. A missing file is an empty map. With
// checkMode, a file looser than 0600 is refused on Unix.
func (f fileStore) read(checkMode bool) (map[string]string, error) {
	info, err := os.Stat(f.path)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("stat credentials file: %w", err)
	}
	if checkMode && runtime.GOOS != goosWindows && info.Mode().Perm()&^fileMode != 0 {
		return nil, &Error{
			code:    CodeFileMode,
			message: fmt.Sprintf("credentials file %s has mode %04o, want 0600", f.path, info.Mode().Perm()),
			hint:    fmt.Sprintf("run `chmod 600 %s`", f.path),
		}
	}
	data, err := os.ReadFile(f.path)
	if err != nil {
		return nil, fmt.Errorf("read credentials file: %w", err)
	}
	out := map[string]string{}
	if len(data) == 0 {
		return out, nil
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, &Error{
			code:    CodeCredentialsWrite,
			message: fmt.Sprintf("credentials file %s is not valid", f.path),
			hint:    "remove the file and run `strait login`",
			cause:   err,
		}
	}
	return out, nil
}

// write replaces the file atomically with mode 0600 in a 0700 folder.
func (f fileStore) write(contexts map[string]string) error {
	dir := filepath.Dir(f.path)
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return fmt.Errorf("create credentials folder: %w", err)
	}
	if err := os.Chmod(dir, dirMode); err != nil && runtime.GOOS != goosWindows { //nolint:gosec // G302: a folder needs the execute bit; 0700 is owner only
		return fmt.Errorf("restrict credentials folder: %w", err)
	}
	data, err := json.Marshal(contexts)
	if err != nil {
		return fmt.Errorf("encode credentials: %w", err)
	}
	tmp, err := os.CreateTemp(dir, fileBaseName+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temporary credentials file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if err := tmp.Chmod(fileMode); err != nil && runtime.GOOS != goosWindows {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("restrict credentials file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("write credentials file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("sync credentials file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("close credentials file: %w", err)
	}
	if err := os.Rename(tmpName, f.path); err != nil {
		cleanup()
		return fmt.Errorf("replace credentials file: %w", err)
	}
	return nil
}

// get returns the key of a context, and whether the file holds one.
func (f fileStore) get(name string) (key string, found bool, err error) {
	m, err := f.read(true)
	if err != nil {
		return "", false, err
	}
	key, ok := m[name]
	return key, ok && key != "", nil
}

func (f fileStore) set(name, raw string) error {
	m, err := f.read(false)
	if err != nil {
		return err
	}
	m[name] = raw
	return f.write(m)
}

func (f fileStore) remove(name string) error {
	m, err := f.read(false)
	if err != nil {
		return err
	}
	if _, ok := m[name]; !ok {
		return nil
	}
	delete(m, name)
	if len(m) == 0 {
		if err := os.Remove(f.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove credentials file: %w", err)
		}
		return nil
	}
	return f.write(m)
}
