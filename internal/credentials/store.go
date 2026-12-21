// Package credentials loads and stores the API key of a named context: the
// STRAIT_API_KEY variable first, then the OS keychain, then a 0600 file used
// only when the keychain is unavailable.
package credentials

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// EnvVar is the variable that always wins over stored keys.
const EnvVar = "STRAIT_API_KEY"

const defaultContext = "default"

// Source says where a key came from or went to.
type Source string

// Sources of a key.
const (
	SourceEnv      Source = "env"
	SourceKeychain Source = "keychain"
	SourceFile     Source = "file"
)

// Options configures a Store. Every field has a working default.
type Options struct {
	// Getenv reads the environment. Default os.Getenv.
	Getenv func(string) string
	// Keyring is the OS keychain. Default OSKeyring.
	Keyring Keyring
	// ConfigDir is the user config folder (the parent of "strait"). Default
	// XDG_CONFIG_HOME, else ~/.config; on Windows the user config dir.
	ConfigDir string
	// Warn receives the one-line warning when the file is used because the
	// keychain is unavailable. Default io.Discard.
	Warn io.Writer
}

// Store reads and writes keys.
type Store struct {
	getenv  func(string) string
	keyring Keyring
	file    fileStore
	warn    io.Writer
}

// New builds a Store.
func New(opts Options) *Store {
	s := &Store{getenv: opts.Getenv, keyring: opts.Keyring, warn: opts.Warn}
	if s.getenv == nil {
		s.getenv = os.Getenv //nolint:forbidigo // the one place the real environment is read; tests inject Options.Getenv
	}
	if s.keyring == nil {
		s.keyring = OSKeyring{}
	}
	if s.warn == nil {
		s.warn = io.Discard
	}
	dir := opts.ConfigDir
	if dir == "" {
		dir = defaultConfigDir(s.getenv)
	}
	s.file = newFileStore(dir)
	return s
}

func defaultConfigDir(getenv func(string) string) string {
	if runtime.GOOS == goosWindows {
		if dir, err := os.UserConfigDir(); err == nil {
			return dir
		}
	}
	if x := getenv("XDG_CONFIG_HOME"); x != "" {
		return x
	}
	if home := getenv("HOME"); home != "" {
		return filepath.Join(home, ".config")
	}
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, ".config")
	}
	return ".config"
}

func keyName(contextName string) string {
	if name := strings.TrimSpace(contextName); name != "" {
		return name
	}
	return defaultContext
}

// FilePath returns the credentials file path, for messages.
func (s *Store) FilePath() string { return s.file.path }

// Load returns the key of a context: STRAIT_API_KEY, then the keychain, then
// the file. It returns ErrNoKey when none holds one.
func (s *Store) Load(_ context.Context, contextName string) (Key, Source, error) {
	if raw := strings.TrimSpace(s.getenv(EnvVar)); raw != "" {
		return NewKey(raw), SourceEnv, nil
	}
	name := keyName(contextName)
	raw, err := s.keyring.Get(keyringService, name)
	unavailable := false
	switch {
	case err == nil && raw != "":
		return NewKey(raw), SourceKeychain, nil
	case err == nil, errors.Is(err, ErrNotFound):
	case errors.Is(err, ErrUnavailable):
		unavailable = true
	default:
		return Key{}, "", fmt.Errorf("read keychain: %w", err)
	}
	fileKey, ok, err := s.file.get(name)
	if err != nil {
		return Key{}, "", err
	}
	if !ok {
		return Key{}, "", ErrNoKey
	}
	if unavailable {
		s.warnFallback()
	}
	return NewKey(fileKey), SourceFile, nil
}

// Save stores the key in the keychain, or in the file when the keychain is
// unavailable (with a warning). It never stores the STRAIT_API_KEY value.
func (s *Store) Save(_ context.Context, contextName string, key Key) (Source, error) {
	if key.IsZero() {
		return "", errors.New("api key cannot be empty")
	}
	name := keyName(contextName)
	err := s.keyring.Set(keyringService, name, key.Reveal())
	if err == nil {
		return SourceKeychain, nil
	}
	if !errors.Is(err, ErrUnavailable) {
		return "", fmt.Errorf("write keychain: %w", err)
	}
	if err := s.file.set(name, key.Reveal()); err != nil {
		return "", fmt.Errorf("save key to file: %w", err)
	}
	s.warnFallback()
	return SourceFile, nil
}

// Delete removes the key of a context from the keychain and the file. A key
// that is not there is not an error.
func (s *Store) Delete(_ context.Context, contextName string) error {
	name := keyName(contextName)
	if err := s.keyring.Delete(keyringService, name); err != nil &&
		!errors.Is(err, ErrNotFound) && !errors.Is(err, ErrUnavailable) {
		return fmt.Errorf("delete keychain entry: %w", err)
	}
	if err := s.file.remove(name); err != nil {
		return fmt.Errorf("delete key from file: %w", err)
	}
	return nil
}

func (s *Store) warnFallback() {
	_, _ = fmt.Fprintf(s.warn, "warning: the OS keychain is unavailable, using %s (mode 0600)\n", s.file.path)
}
