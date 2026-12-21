package localstack

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

const (
	stateFileName = "dev.json"
	stateVersion  = 1
	stateFileMode = 0o600
	stateDirMode  = 0o700
)

// state is the content of dev.json. It never holds a password of the
// database or the internal secret. It holds the local API key and signing
// secret only when no SecretStore is given: see Options.Secrets.
type state struct {
	Version       int       `json:"version"`
	Name          string    `json:"name"`
	Image         string    `json:"image"`
	APIPort       int       `json:"api_port"`
	WorkerPort    int       `json:"worker_port"`
	ProjectID     string    `json:"project_id,omitempty"`
	DrainSeconds  int       `json:"drain_seconds"`
	CreatedAt     time.Time `json:"created_at"`
	Key           string    `json:"key,omitempty"`
	SigningSecret string    `json:"signing_secret,omitempty"`
}

func statePath(dir string) string {
	return filepath.Join(dir, stateFileName)
}

// readState returns fs.ErrNotExist when there is no file.
func readState(dir string) (state, error) {
	raw, err := os.ReadFile(statePath(dir)) //nolint:gosec // the path is the state dir of the caller plus a fixed name
	if err != nil {
		return state{}, err //nolint:wrapcheck // the caller matches fs.ErrNotExist
	}
	var st state
	if err := json.Unmarshal(raw, &st); err != nil {
		return state{}, fmt.Errorf("read %s: %w", statePath(dir), err)
	}
	if st.Version != stateVersion {
		return state{}, fmt.Errorf("read %s: unknown version %d", statePath(dir), st.Version)
	}
	return st, nil
}

// writeState writes the file with mode 0600 in a folder of mode 0700, through
// a temporary file and a rename so a reader never sees half of it.
func writeState(dir string, st state) error {
	if err := os.MkdirAll(dir, stateDirMode); err != nil {
		return fmt.Errorf("create the state folder: %w", err)
	}
	st.Version = stateVersion
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the state: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".dev-*.tmp")
	if err != nil {
		return fmt.Errorf("write the state: %w", err)
	}
	tmpName := tmp.Name()
	if err := tmp.Chmod(stateFileMode); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("write the state: %w", err)
	}
	if _, err := tmp.Write(append(raw, '\n')); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("write the state: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("write the state: %w", err)
	}
	if err := os.Rename(tmpName, statePath(dir)); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("write the state: %w", err)
	}
	return nil
}

func removeState(dir string) error {
	if err := os.Remove(statePath(dir)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove the state: %w", err)
	}
	return nil
}

// SecretStore keeps the local API key and signing secret outside the state
// file, for example in the credential store.
type SecretStore interface {
	Save(name string, key, signingSecret Secret) error
	Load(name string) (key, signingSecret Secret, err error)
	Delete(name string) error
}
