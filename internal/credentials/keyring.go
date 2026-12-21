package credentials

import (
	"errors"
	"fmt"

	"github.com/zalando/go-keyring"
)

const keyringService = "strait"

// Keyring is the OS keychain seam. Get and Delete return ErrNotFound for a
// missing entry; every method returns an error wrapping ErrUnavailable when
// the keychain cannot be reached.
type Keyring interface {
	Get(service, user string) (string, error)
	Set(service, user, secret string) error
	Delete(service, user string) error
}

// OSKeyring is the go-keyring adapter. Any failure other than a missing entry
// is reported as unavailable: go-keyring surfaces a missing secret service as
// a raw D-Bus or exec error with no typed value to match.
type OSKeyring struct{}

// Get reads a secret.
func (OSKeyring) Get(service, user string) (string, error) {
	v, err := keyring.Get(service, user)
	return v, mapKeyringErr(err)
}

// Set stores a secret.
func (OSKeyring) Set(service, user, secret string) error {
	return mapKeyringErr(keyring.Set(service, user, secret))
}

// Delete removes a secret.
func (OSKeyring) Delete(service, user string) error {
	return mapKeyringErr(keyring.Delete(service, user))
}

func mapKeyringErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, keyring.ErrNotFound):
		return ErrNotFound
	default:
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
}
