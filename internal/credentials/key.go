package credentials

import (
	"fmt"
	"io"
	"log/slog"
)

const (
	maskedShort = "****"
	maskedTail  = 4
	// maskMinLen is the shortest key that shows its last characters, so a
	// short key is never mostly visible.
	maskMinLen = 12
)

// Key is an API key that never prints itself. Every formatting path (fmt
// verbs, JSON, text, slog) gives the masked form; only Reveal returns the raw
// value, for the authorization header.
//
// The value sits behind a pointer so that a struct holding a Key in an
// unexported field still prints an address, not the secret, under %v.
type Key struct {
	secret *string
}

// NewKey wraps a raw key. An empty value gives the zero Key.
func NewKey(raw string) Key {
	if raw == "" {
		return Key{}
	}
	return Key{secret: &raw}
}

// Reveal returns the raw key. Use it only to build the auth header.
func (k Key) Reveal() string {
	if k.secret == nil {
		return ""
	}
	return *k.secret
}

// IsZero reports whether the key is empty.
func (k Key) IsZero() bool { return k.secret == nil || *k.secret == "" }

// String returns the masked form.
func (k Key) String() string {
	raw := k.Reveal()
	if raw == "" {
		return ""
	}
	if len(raw) < maskMinLen {
		return maskedShort
	}
	return "..." + raw[len(raw)-maskedTail:]
}

// GoString returns the masked form for %#v.
func (k Key) GoString() string { return k.String() }

// Format writes the masked form for every fmt verb.
func (k Key) Format(f fmt.State, _ rune) {
	_, _ = io.WriteString(f, k.String())
}

// MarshalJSON encodes the masked form.
func (k Key) MarshalJSON() ([]byte, error) {
	return []byte(`"` + k.String() + `"`), nil
}

// MarshalText encodes the masked form.
func (k Key) MarshalText() ([]byte, error) {
	return []byte(k.String()), nil
}

// LogValue gives slog the masked form.
func (k Key) LogValue() slog.Value { return slog.StringValue(k.String()) }
