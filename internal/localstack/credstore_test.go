package localstack_test

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/strait-dev/cli/internal/credentials"
	"github.com/strait-dev/cli/internal/localstack"
)

// mapKeyring is an in-memory OS keychain. A set err makes every call fail with it.
type mapKeyring struct {
	mu   sync.Mutex
	data map[string]string
	err  error
}

func (k *mapKeyring) Get(_, user string) (string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.err != nil {
		return "", k.err
	}
	v, ok := k.data[user]
	if !ok {
		return "", credentials.ErrNotFound
	}
	return v, nil
}

func (k *mapKeyring) Set(_, user, secret string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.err != nil {
		return k.err
	}
	if k.data == nil {
		k.data = map[string]string{}
	}
	k.data[user] = secret
	return nil
}

func (k *mapKeyring) Delete(_, user string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.err != nil {
		return k.err
	}
	delete(k.data, user)
	return nil
}

func (k *mapKeyring) names() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Collect(maps.Keys(k.data))
}

func TestCredentialSecretsKeepDevJSONFreeOfSecrets(t *testing.T) {
	t.Parallel()
	const userKey = "strait_userkeyfromtheenvironment0000"
	tests := []struct {
		name     string
		keyring  *mapKeyring
		wantFile bool
	}{
		{"keychain", &mapKeyring{}, false},
		{"file when the keychain is unavailable", &mapKeyring{err: credentials.ErrUnavailable}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			configDir := t.TempDir()
			// STRAIT_API_KEY is set: it must never answer for the key of the stack.
			store := localstack.NewCredentialSecrets(credentials.Options{
				Getenv:    func(name string) string { return map[string]string{credentials.EnvVar: userKey}[name] },
				Keyring:   tt.keyring,
				ConfigDir: configDir,
			})
			opts := baseOptions(t, &fakeRunner{})
			opts.Secrets = store
			stack, err := localstack.Start(t.Context(), opts)
			if err != nil {
				t.Fatalf("Start: %v", err)
			}

			raw, err := os.ReadFile(filepath.Join(opts.StateDir, "dev.json"))
			if err != nil {
				t.Fatal(err)
			}
			for _, secret := range []string{stack.Key.Reveal(), stack.SigningSecret.Reveal(), userKey} {
				if strings.Contains(string(raw), secret) {
					t.Fatalf("dev.json holds a secret: %s", raw)
				}
			}
			if !tt.wantFile {
				if names := tt.keyring.names(); len(names) != 1 || names[0] != "dev:t1" {
					t.Errorf("keychain entries = %v, want [dev:t1]", names)
				}
			} else if runtime.GOOS != "windows" {
				info, err := os.Stat(filepath.Join(configDir, "strait", "credentials"))
				if err != nil {
					t.Fatalf("the 0600 file fallback is missing: %v", err)
				}
				if info.Mode().Perm() != 0o600 {
					t.Errorf("credentials file mode = %o, want 600", info.Mode().Perm())
				}
			}

			loaded, err := localstack.Load(t.Context(), opts.StateDir, localstack.WithRunner(&fakeRunner{}), localstack.WithSecretStore(store))
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if loaded.Key.Reveal() != stack.Key.Reveal() || loaded.SigningSecret.Reveal() != stack.SigningSecret.Reveal() {
				t.Error("Load did not read the key and the signing secret from the store")
			}
			if loaded.Key.Reveal() == userKey {
				t.Error("the key of the environment answered for the stack")
			}

			if err := loaded.Stop(t.Context()); err != nil {
				t.Fatalf("Stop: %v", err)
			}
			if _, _, err := store.Load(t.Context(), "t1"); err == nil {
				t.Error("Stop must delete the stored secrets")
			}
		})
	}
}

func TestCredentialSecretsMissingEntryHasACode(t *testing.T) {
	t.Parallel()
	store := localstack.NewCredentialSecrets(credentials.Options{
		Getenv: func(string) string { return "" }, Keyring: &mapKeyring{}, ConfigDir: t.TempDir(),
	})
	_, _, err := store.Load(t.Context(), "gone")
	var le *localstack.Error
	if !errors.As(err, &le) || le.Code != localstack.CodeNoSecrets || le.Hint == "" {
		t.Fatalf("err = %v, want code %s with a hint", err, localstack.CodeNoSecrets)
	}
}
