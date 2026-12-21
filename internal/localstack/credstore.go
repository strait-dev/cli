package localstack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/strait-dev/cli/internal/credentials"
)

// secretEntryPrefix names the credential entry of a stack: dev:<name>. It cannot be the name of a
// context a person logs in with, so the key of a stack never collides with the key of a login.
const secretEntryPrefix = "dev:"

// credentialSecrets keeps the key and signing secret of a stack in the credential store, under
// its own entry, so dev.json holds no secret.
type credentialSecrets struct {
	store *credentials.Store
}

// storedSecrets is the value of the entry: one JSON object, so both secrets move together.
type storedSecrets struct {
	Key           string `json:"key"`
	SigningSecret string `json:"signing_secret"`
}

// NewCredentialSecrets returns a SecretStore over internal/credentials: the OS keychain, else the
// 0600 file, as for the key of a login. Unlike a login key, STRAIT_API_KEY never answers for a stack:
// the variable is hidden from the store, because the key of the local stack is its own.
func NewCredentialSecrets(opts credentials.Options) SecretStore {
	getenv := opts.Getenv
	opts.Getenv = func(name string) string {
		if name == credentials.EnvVar {
			return ""
		}
		if getenv != nil {
			return getenv(name)
		}
		return osGetenv(name)
	}
	return &credentialSecrets{store: credentials.New(opts)}
}

func entryName(name string) string { return secretEntryPrefix + name }

// Save implements SecretStore.
func (c *credentialSecrets) Save(ctx context.Context, name string, key, signingSecret Secret) error {
	raw, err := json.Marshal(storedSecrets{Key: key.Reveal(), SigningSecret: signingSecret.Reveal()})
	if err != nil {
		return fmt.Errorf("encode the stack secrets: %w", err)
	}
	if _, err := c.store.Save(ctx, entryName(name), credentials.NewKey(string(raw))); err != nil {
		return fmt.Errorf("save the secrets of stack %s: %w", name, err)
	}
	return nil
}

// Load implements SecretStore.
func (c *credentialSecrets) Load(ctx context.Context, name string) (key, signingSecret Secret, err error) {
	stored, _, err := c.store.Load(ctx, entryName(name))
	if err != nil {
		if errors.Is(err, credentials.ErrNoKey) {
			return Secret{}, Secret{}, &Error{
				Code:    CodeNoSecrets,
				Message: "the key of the local stack " + name + " is not in the credential store",
				Hint:    "run `strait dev stop`, then `strait dev --detach` again",
				Err:     err,
			}
		}
		return Secret{}, Secret{}, fmt.Errorf("load the secrets of stack %s: %w", name, err)
	}
	var s storedSecrets
	if err := json.Unmarshal([]byte(stored.Reveal()), &s); err != nil {
		return Secret{}, Secret{}, fmt.Errorf("decode the secrets of stack %s: %w", name, err)
	}
	return NewSecret(s.Key), NewSecret(s.SigningSecret), nil
}

// Delete implements SecretStore.
func (c *credentialSecrets) Delete(ctx context.Context, name string) error {
	if err := c.store.Delete(ctx, entryName(name)); err != nil {
		return fmt.Errorf("delete the secrets of stack %s: %w", name, err)
	}
	return nil
}
