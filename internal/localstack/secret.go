package localstack

import (
	"fmt"
	"io"
	"log/slog"
)

const redacted = "[redacted]"

// Secret holds a key or a secret of the local stack. It prints as [redacted]
// through every fmt verb, JSON, text marshaling and slog, so a log line or an
// error never carries it. Reveal returns the value for the one place that
// needs it: the environment of the app, or the Authorization header.
type Secret struct {
	value string
}

// NewSecret wraps a value.
func NewSecret(value string) Secret {
	return Secret{value: value}
}

// Reveal returns the value.
func (s Secret) Reveal() string {
	return s.value
}

// IsZero reports whether the secret is empty.
func (s Secret) IsZero() bool {
	return s.value == ""
}

// String implements fmt.Stringer.
func (Secret) String() string {
	return redacted
}

// GoString implements fmt.GoStringer.
func (Secret) GoString() string {
	return redacted
}

// Format implements fmt.Formatter, so %v, %+v, %s, %q, %x and %#v all print the mask.
func (Secret) Format(f fmt.State, _ rune) {
	_, _ = io.WriteString(f, redacted)
}

// MarshalJSON implements json.Marshaler.
func (Secret) MarshalJSON() ([]byte, error) {
	return []byte(`"` + redacted + `"`), nil
}

// MarshalText implements encoding.TextMarshaler.
func (Secret) MarshalText() ([]byte, error) {
	return []byte(redacted), nil
}

// LogValue implements slog.LogValuer.
func (Secret) LogValue() slog.Value {
	return slog.StringValue(redacted)
}
