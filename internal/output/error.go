package output

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/samber/lo"

	"github.com/strait-dev/cli/internal/styles"
)

// ErrorBody is the error every command prints. The JSON form is
// {"error": {"code", "message", "field", "hint", "request_id"}}; code and
// message are always there, the others only when they have a value.
type ErrorBody struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Field     string `json:"field,omitempty"`
	Hint      string `json:"hint,omitempty"`
	RequestID string `json:"request_id,omitempty"`
}

type errorEnvelope struct {
	Error ErrorBody `json:"error"`
}

// ErrorsAsJSON reports whether errors go to stdout as JSON: with --format json
// (or jsonl, compact), and when no format, or one Render does not know, is named
// and stdout is not a terminal. Otherwise they are one styled line on stderr.
func ErrorsAsJSON(format string, stdoutIsTerminal bool) bool {
	switch strings.TrimSpace(format) {
	case formatJSON, formatJSONL, formatCompact:
		return true
	case "":
		return !stdoutIsTerminal
	default:
		return !stdoutIsTerminal && !lo.Contains(Formats, strings.TrimSpace(format))
	}
}

// WriteError prints e. In JSON mode it writes the JSON error to stdout and
// nothing to stderr; otherwise it writes one styled line to stderr and nothing
// to stdout. Keys and secrets are redacted from both, with the extra exact
// values in secrets.
func WriteError(stdout, stderr io.Writer, e ErrorBody, asJSON bool, secrets ...string) error {
	e.Message = Redact(e.Message, secrets...)
	e.Hint = Redact(e.Hint, secrets...)
	e.Field = Redact(e.Field, secrets...)
	if e.Code == "" {
		e.Code = "error"
	}
	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(errorEnvelope{Error: e}); err != nil {
			return fmt.Errorf("write error: %w", err)
		}
		return nil
	}
	styles.Fprintln(stderr, ErrorLine(e))
	return nil
}

// ErrorLine is the styled one-line form of e.
func ErrorLine(e ErrorBody) string {
	line := styles.Err(oneLine(e.Message))
	if e.Field != "" {
		line += " " + styles.Muted("(field "+oneLine(e.Field)+")")
	}
	if e.Hint != "" {
		line += " " + styles.Muted("hint: "+oneLine(e.Hint))
	}
	if e.RequestID != "" {
		line += " " + styles.Muted("request "+oneLine(e.RequestID))
	}
	return line
}
