package output

import (
	"bytes"
	"regexp"
	"strings"
)

// Redacted replaces what Redact removes.
const Redacted = "[redacted]"

// secretShapes are the formats of keys and secrets: the ones Strait mints
// (strait_ keys, support keys, whsec_ webhook secrets, esec_ endpoint secrets)
// and the ones a project's own secrets commonly are. They follow the server's
// list in apps/strait/internal/crypto/secret_shapes.go.
var secretShapes = []*regexp.Regexp{
	regexp.MustCompile(`\bstrait_support_[a-f0-9]{40,}\b`),
	regexp.MustCompile(`\bstrait_[a-f0-9]{40,}\b`),
	regexp.MustCompile(`\bwhsec_[A-Za-z0-9]{16,}\b`),
	regexp.MustCompile(`\besec_[a-f0-9]{64}\b`),
	regexp.MustCompile(`\b[sr]k_(live|test)_[A-Za-z0-9]{16,}\b`),
	regexp.MustCompile(`\b(gh[opsur]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,})\b`),
	regexp.MustCompile(`\b(xox[abeoprs]|xapp)-[A-Za-z0-9-]{20,}\b`),
	regexp.MustCompile(`\bey[A-Za-z0-9_-]{20,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b`),
	regexp.MustCompile(`\bA[KS]IA[0-9A-Z]{16}\b`),
	regexp.MustCompile(`\bsk-(ant|proj|svcacct|admin)-[A-Za-z0-9_-]{20,}`),
	regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`),
	regexp.MustCompile(`(?i)\bBearer [A-Za-z0-9._~+/=-]{16,}`),
	// A PEM block, also inside a JSON string where its line breaks are \n: the
	// body stops at the first character a key never holds, so a missing end
	// line cannot swallow the rest of the text.
	regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY( BLOCK)?-----[A-Za-z0-9+/=\s\\]*(-----END [A-Z ]*PRIVATE KEY( BLOCK)?-----)?`),
	regexp.MustCompile(`\bhooks\.slack\.com/(services|workflows|triggers)/[A-Za-z0-9/_-]{16,}`),
}

// minSecret is the shortest exact secret worth redacting: a shorter one would
// blank ordinary words.
const minSecret = 8

// Redact replaces every key and secret in s with Redacted: the known shapes,
// and each value of extra that is at least 8 bytes long.
func Redact(s string, extra ...string) string {
	return string(RedactBytes([]byte(s), extra...))
}

// RedactBytes is Redact for bytes.
func RedactBytes(b []byte, extra ...string) []byte {
	for _, secret := range extra {
		if len(secret) >= minSecret {
			b = bytes.ReplaceAll(b, []byte(secret), []byte(Redacted))
		}
	}
	for _, shape := range secretShapes {
		if shape.Match(b) {
			b = shape.ReplaceAll(b, []byte(Redacted))
		}
	}
	return b
}

// HoldsSecret reports whether s holds anything Redact would replace.
func HoldsSecret(s string) bool {
	for _, shape := range secretShapes {
		if shape.MatchString(s) {
			return true
		}
	}
	return false
}

// oneLine collapses the white space of s, so that a message is one line.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
