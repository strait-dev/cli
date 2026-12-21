package credentials_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/strait-dev/cli/internal/credentials"
)

const rawKey = "strait_live_0123456789abcdefSECRET"

type fakeKeyring struct {
	data map[string]string
	err  error
}

func (f *fakeKeyring) Get(_, user string) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	v, ok := f.data[user]
	if !ok {
		return "", credentials.ErrNotFound
	}
	return v, nil
}

func (f *fakeKeyring) Set(_, user, secret string) error {
	if f.err != nil {
		return f.err
	}
	if f.data == nil {
		f.data = map[string]string{}
	}
	f.data[user] = secret
	return nil
}

func (f *fakeKeyring) Delete(_, user string) error {
	if f.err != nil {
		return f.err
	}
	if _, ok := f.data[user]; !ok {
		return credentials.ErrNotFound
	}
	delete(f.data, user)
	return nil
}

func unavailable() *fakeKeyring {
	return &fakeKeyring{err: fmt.Errorf("%w: no secret service", credentials.ErrUnavailable)}
}

func envOf(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestEnvKeyWins(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	kr := &fakeKeyring{data: map[string]string{"work": "from-keychain-key-0000"}}
	s := credentials.New(credentials.Options{
		Getenv:    envOf(map[string]string{credentials.EnvVar: rawKey}),
		Keyring:   kr,
		ConfigDir: dir,
	})
	key, src, err := s.Load(context.Background(), "work")
	if err != nil {
		t.Fatal(err)
	}
	if src != credentials.SourceEnv || key.Reveal() != rawKey {
		t.Fatalf("got %q from %q", key.Reveal(), src)
	}
	if _, err := os.Stat(filepath.Join(dir, "strait")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("env key must store nothing, stat err = %v", err)
	}
}

func TestLoadOrderKeychainThenNoKey(t *testing.T) {
	t.Parallel()
	kr := &fakeKeyring{}
	s := credentials.New(credentials.Options{Getenv: envOf(nil), Keyring: kr, ConfigDir: t.TempDir()})
	ctx := context.Background()
	_, _, err := s.Load(ctx, "work")
	if !errors.Is(err, credentials.ErrNoKey) {
		t.Fatalf("want ErrNoKey, got %v", err)
	}
	var ce *credentials.Error
	if !errors.As(err, &ce) || !strings.Contains(ce.Hint(), "strait login") || !strings.Contains(ce.Hint(), "STRAIT_API_KEY") {
		t.Fatalf("hint = %v", err)
	}
	src, err := s.Save(ctx, "work", credentials.NewKey(rawKey))
	if err != nil || src != credentials.SourceKeychain {
		t.Fatalf("save: %v %v", src, err)
	}
	key, src, err := s.Load(ctx, "work")
	if err != nil || src != credentials.SourceKeychain || key.Reveal() != rawKey {
		t.Fatalf("load: %v %v %v", key, src, err)
	}
}

func TestFileMode0600(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("unix modes")
	}
	dir := t.TempDir()
	var warn bytes.Buffer
	s := credentials.New(credentials.Options{Getenv: envOf(nil), Keyring: unavailable(), ConfigDir: dir, Warn: &warn})
	ctx := context.Background()
	if _, err := s.Save(ctx, "a", credentials.NewKey(rawKey)); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "strait", "credentials")
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("file mode = %v", fi.Mode().Perm())
	}
	di, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if di.Mode().Perm() != 0o700 {
		t.Fatalf("folder mode = %v", di.Mode().Perm())
	}
	// Replacing keeps the modes, leaves no temporary file and keeps other contexts.
	if _, err := s.Save(ctx, "b", credentials.NewKey(rawKey+"2")); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("folder has %d entries, want 1", len(entries))
	}
	fi, _ = os.Stat(path)
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("file mode after replace = %v", fi.Mode().Perm())
	}
	for name, want := range map[string]string{"a": rawKey, "b": rawKey + "2"} {
		key, src, err := s.Load(ctx, name)
		if err != nil || src != credentials.SourceFile || key.Reveal() != want {
			t.Fatalf("load %s: %v %v %v", name, key, src, err)
		}
	}
}

func TestKeychainUnavailableFallsBackToFileWithWarning(t *testing.T) {
	t.Parallel()
	var warn bytes.Buffer
	s := credentials.New(credentials.Options{Getenv: envOf(nil), Keyring: unavailable(), ConfigDir: t.TempDir(), Warn: &warn})
	ctx := context.Background()
	src, err := s.Save(ctx, "work", credentials.NewKey(rawKey))
	if err != nil || src != credentials.SourceFile {
		t.Fatalf("save: %v %v", src, err)
	}
	if strings.Count(warn.String(), "\n") != 1 || !strings.Contains(warn.String(), "keychain") {
		t.Fatalf("warning = %q", warn.String())
	}
	if strings.Contains(warn.String(), rawKey) {
		t.Fatal("warning leaks the key")
	}
	warn.Reset()
	key, src, err := s.Load(ctx, "work")
	if err != nil || src != credentials.SourceFile || key.Reveal() != rawKey {
		t.Fatalf("load: %v %v %v", key, src, err)
	}
	if strings.Count(warn.String(), "\n") != 1 {
		t.Fatalf("load warning = %q", warn.String())
	}
}

func TestLooseFileModeRefused(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("unix modes")
	}
	dir := t.TempDir()
	s := credentials.New(credentials.Options{Getenv: envOf(nil), Keyring: unavailable(), ConfigDir: dir})
	ctx := context.Background()
	if _, err := s.Save(ctx, "work", credentials.NewKey(rawKey)); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "strait", "credentials")
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, err := s.Load(ctx, "work")
	if !errors.Is(err, credentials.ErrFileMode) {
		t.Fatalf("want ErrFileMode, got %v", err)
	}
	var ce *credentials.Error
	if !errors.As(err, &ce) || ce.Hint() != "run `chmod 600 "+path+"`" {
		t.Fatalf("hint = %v", err)
	}
	if strings.Contains(err.Error(), rawKey) {
		t.Fatal("error leaks the key")
	}
}

func TestDeleteRemovesFromBoth(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	kr := &fakeKeyring{data: map[string]string{"work": rawKey}}
	s := credentials.New(credentials.Options{Getenv: envOf(nil), Keyring: kr, ConfigDir: dir})
	ctx := context.Background()
	// Seed the file through an unavailable keychain.
	fileOnly := credentials.New(credentials.Options{Getenv: envOf(nil), Keyring: unavailable(), ConfigDir: dir})
	if _, err := fileOnly.Save(ctx, "work", credentials.NewKey(rawKey)); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, "work"); err != nil {
		t.Fatal(err)
	}
	if _, ok := kr.data["work"]; ok {
		t.Fatal("keychain entry remains")
	}
	if _, _, err := fileOnly.Load(ctx, "work"); !errors.Is(err, credentials.ErrNoKey) {
		t.Fatalf("file entry remains: %v", err)
	}
	if err := s.Delete(ctx, "work"); err != nil {
		t.Fatalf("deleting a missing key must not fail: %v", err)
	}
}

type holder struct {
	Name string          `json:"name"`
	Key  credentials.Key `json:"key"`
	priv credentials.Key
}

func TestKeyNeverPrinted(t *testing.T) {
	t.Parallel()
	key := credentials.NewKey(rawKey)
	h := holder{Name: "x", Key: key, priv: key}
	var logBuf bytes.Buffer
	slog.New(slog.NewJSONHandler(&logBuf, nil)).Info("login", "key", key, "holder", h)
	jsonOut, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	textOut, err := key.MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	outputs := append(formattings(key, h), logBuf.String(), string(jsonOut), string(textOut))
	for i, out := range outputs {
		if strings.Contains(out, rawKey) || strings.Contains(out, "SECRET") {
			t.Errorf("output %d leaks the key: %s", i, out)
		}
	}
	if key.Reveal() != rawKey {
		t.Fatal("Reveal must return the raw key")
	}
	if got := key.String(); got != "...CRET" {
		t.Fatalf("mask = %q", got)
	}
	if got := credentials.NewKey("short").String(); got != "****" {
		t.Fatalf("short mask = %q", got)
	}
}

// formattings renders key and h with every formatting verb a caller could reach for.
//
//nolint:gocritic // redundantSprint: the test checks every formatting path of Key, not the idiomatic one
func formattings(key credentials.Key, h holder) []string {
	return []string{
		fmt.Sprint(key), fmt.Sprintf("%v", key), fmt.Sprintf("%+v", key), fmt.Sprintf("%#v", key),
		fmt.Sprintf("%s", key), fmt.Sprintf("%q", key), fmt.Sprintf("%x", key), fmt.Sprintf("%d", key),
		fmt.Sprintf("%v", &key), fmt.Sprintf("%+v", h), fmt.Sprintf("%#v", h), fmt.Sprintf("%v", []credentials.Key{key}),
		fmt.Sprintf("%v", map[string]credentials.Key{"k": key}),
	}
}
