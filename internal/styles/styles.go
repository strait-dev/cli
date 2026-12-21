// Package styles provides a rich visual style system for CLI output.
// Inspired by github.com/leonardomso/gone's UI patterns: colored badges,
// detail panels with box-drawing borders, semantic message prefixes,
// and structured formatting.
//
// All styled output is gated behind IsTTYRich() which returns false for
// --json, --yaml, --csv, --quiet, --no-color, and non-TTY environments.
package styles

import (
	"fmt"
	"image/color"
	"io"
	"strings"
	"sync/atomic"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

const (
	hoursPerDay = 24

	// minBoxWidth is the narrowest DetailBox.
	minBoxWidth = 50
	// boxLinePad is the room a content line needs beside its text: the border and a space on each side.
	boxLinePad = 4
	// boxTitlePad is the room a title needs: the corner, the rule, and the spaces around it.
	boxTitlePad = 6
	// boxTopPad is what the title and its frame take of the top border.
	boxTopPad = 4
)

// Color palette.
var (
	PrimaryColor   = lipgloss.Color("39")  // Bright blue (Strait brand)
	SecondaryColor = lipgloss.Color("241") // Gray
	SuccessColor   = lipgloss.Color("82")  // Green
	ErrorColor     = lipgloss.Color("196") // Red
	WarningColor   = lipgloss.Color("214") // Orange
	InfoColor      = lipgloss.Color("75")  // Light blue
	MutedColor     = lipgloss.Color("245") // Dimmed
	AccentColor    = lipgloss.Color("213") // Pink
)

// Text styles.
var (
	TitleStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(PrimaryColor)

	HeaderStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("252"))

	LabelStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(SecondaryColor)

	ValueStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("252"))

	MutedStyle = lipgloss.NewStyle().
			Foreground(MutedColor)

	SelectedStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(PrimaryColor)

	// Legacy aliases for backwards compatibility.
	Green  = lipgloss.NewStyle().Foreground(SuccessColor)
	Red    = lipgloss.NewStyle().Foreground(ErrorColor)
	Yellow = lipgloss.NewStyle().Foreground(WarningColor)
	Blue   = lipgloss.NewStyle().Foreground(InfoColor)
	Gray   = MutedStyle
	Bold   = lipgloss.NewStyle().Bold(true)
)

// Badge styles with colored backgrounds.
var (
	BadgeOK = lipgloss.NewStyle().
		Foreground(lipgloss.Color("255")).
		Background(SuccessColor).
		Padding(0, 1).
		Bold(true)

	BadgeFail = lipgloss.NewStyle().
			Foreground(lipgloss.Color("255")).
			Background(ErrorColor).
			Padding(0, 1).
			Bold(true)

	BadgeWarn = lipgloss.NewStyle().
			Foreground(lipgloss.Color("0")).
			Background(WarningColor).
			Padding(0, 1).
			Bold(true)

	BadgeRunning = lipgloss.NewStyle().
			Foreground(lipgloss.Color("0")).
			Background(lipgloss.Color("226")). // Bright yellow
			Padding(0, 1).
			Bold(true)

	BadgeQueued = lipgloss.NewStyle().
			Foreground(lipgloss.Color("255")).
			Background(InfoColor).
			Padding(0, 1).
			Bold(true)

	BadgePending = lipgloss.NewStyle().
			Foreground(lipgloss.Color("255")).
			Background(SecondaryColor).
			Padding(0, 1).
			Bold(true)

	BadgeCanceled = lipgloss.NewStyle().
			Foreground(lipgloss.Color("255")).
			Background(MutedColor).
			Padding(0, 1).
			Bold(true)
)

// SafeText sanitizes a server-supplied string for safe rendering on a TTY.
//
// It strips ESC (0x1B), BEL (0x07), and other C0/DEL control characters that a
// hostile or compromised server could embed to move the cursor, change the
// terminal title, clear the screen, or trigger paste-injection sequences.
// Tab and newline are preserved because they're benign in normal output. The
// replacement character is U+FFFD so the offending bytes remain visible to
// the operator rather than vanishing silently.
func SafeText(s string) string {
	if s == "" {
		return ""
	}
	if !needsSanitize(s) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\t' || r == '\n':
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f:
			b.WriteRune('�')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func needsSanitize(s string) bool {
	for i := range len(s) {
		c := s[i]
		if c == '\t' || c == '\n' {
			continue
		}
		if c < 0x20 || c == 0x7f {
			return true
		}
	}
	return false
}

// StatusBadge returns a colored badge for a run/workflow/deployment status.
func StatusBadge(status string) string {
	status = SafeText(status)
	switch strings.ToLower(status) {
	case "completed", "ok", "pass", "promoted", "true":
		return render(&BadgeOK, "OK")
	case "failed", "system_failed", "crashed", "dead_letter", "fail", "false":
		return render(&BadgeFail, "FAIL")
	case "executing", "running":
		return render(&BadgeRunning, "RUN")
	case "queued", "dequeued":
		return render(&BadgeQueued, "QUEUE")
	case "delayed", "waiting", "pending":
		return render(&BadgePending, "PEND")
	case "canceled", "expired", "timed_out", "rolled_back":
		return render(&BadgeCanceled, "CANC")
	case "warn", "warning":
		return render(&BadgeWarn, "WARN")
	default:
		return render(&BadgePending, strings.ToUpper(status))
	}
}

// Status colorizes a status string with foreground color (for inline use in tables).
func Status(s string) string {
	s = SafeText(s)
	switch s {
	case "completed":
		return render(&Green, s)
	case "failed", "system_failed", "crashed", "dead_letter":
		return render(&Red, s)
	case "executing", "queued", "dequeued":
		return render(&Yellow, s)
	case "delayed", "waiting":
		return render(&Blue, s)
	case "canceled", "expired", "timed_out":
		return render(&Gray, s)
	default:
		return s
	}
}

// Enabled returns a colored badge for boolean enabled/disabled states.
func Enabled(enabled bool) string {
	if enabled {
		return render(&BadgeOK, "OK")
	}
	return render(&MutedStyle, "--")
}

// Muted renders text dimmed.
func Muted(text string) string {
	return render(&MutedStyle, SafeText(text))
}

// Semantic message prefixes.

// Success returns a green success message with checkmark.
func Success(msg string) string {
	return renderColor(SuccessColor, "\u2713") + " " + SafeText(msg)
}

// Warn returns an orange warning message.
func Warn(msg string) string {
	return renderColor(WarningColor, "\u26a0") + " " + SafeText(msg)
}

// Err returns a red error message.
func Err(msg string) string {
	return renderColor(ErrorColor, "\u2717") + " " + SafeText(msg)
}

// Info returns a blue informational message.
func Info(msg string) string {
	return renderColor(InfoColor, "\u25cf") + " " + SafeText(msg)
}

// LogLevel colorizes a log level string.
func LogLevel(level string) string {
	level = SafeText(level)
	switch strings.ToLower(level) {
	case "debug":
		return render(&MutedStyle, level)
	case "info":
		return renderColor(InfoColor, level)
	case "warn", "warning":
		return renderColor(WarningColor, level)
	case "error", "fatal":
		return renderColor(ErrorColor, level)
	default:
		return level
	}
}

// Layout helpers.

// KeyValue renders a labeled value with dimmed key.
func KeyValue(key, value string) string {
	return render(&LabelStyle, fmt.Sprintf("  %-14s", SafeText(key)+":")) + " " + SafeText(value)
}

// SectionHeader renders a bold section header with optional count.
func SectionHeader(title string, count int) string {
	title = SafeText(title)
	if count >= 0 {
		return render(&HeaderStyle, fmt.Sprintf("=== %s (%d) ===", title, count))
	}
	return render(&HeaderStyle, title)
}

// Summary renders a colored summary line: "8 passed | 2 warnings | 1 failed".
func Summary(passed, warned, failed int) string {
	parts := []string{
		renderColor(SuccessColor, fmt.Sprintf("\u2713 %d passed", passed)),
		renderColor(WarningColor, fmt.Sprintf("\u26a0 %d warnings", warned)),
		renderColor(ErrorColor, fmt.Sprintf("\u2717 %d failed", failed)),
	}
	return strings.Join(parts, " | ")
}

// Divider renders a dimmed horizontal line.
func Divider() string {
	return render(&MutedStyle, "\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500")
}

// Timestamp renders a dimmed timestamp.
func Timestamp(t time.Time) string {
	if t.IsZero() {
		return render(&MutedStyle, "--")
	}
	return render(&MutedStyle, t.Format("15:04:05"))
}

// TimestampFull renders a dimmed full timestamp.
func TimestampFull(t time.Time) string {
	if t.IsZero() {
		return render(&MutedStyle, "--")
	}
	return render(&MutedStyle, t.Format(time.RFC3339))
}

// RelativeTime renders a human-friendly relative time like "2m ago" or "3d ago".
func RelativeTime(t time.Time) string {
	if t.IsZero() {
		return render(&MutedStyle, "--")
	}
	d := time.Since(t)
	var s string
	switch {
	case d < time.Minute:
		s = fmt.Sprintf("%ds ago", int(d.Seconds()))
	case d < time.Hour:
		s = fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < hoursPerDay*time.Hour:
		s = fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		s = fmt.Sprintf("%dd ago", int(d.Hours()/hoursPerDay))
	}
	return render(&MutedStyle, s)
}

// Duration renders a human-friendly duration like "4.2s" or "1m30s".
func Duration(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	if d < time.Minute {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	return d.Round(time.Second).String()
}

// FilePath renders a dimmed file path.
func FilePath(path string) string {
	return render(&MutedStyle, SafeText(path))
}

// ResourceKind renders a colored resource type label.
func ResourceKind(kind string) string {
	return render(&kindStyle, SafeText(kind))
}

// Detail panel with box-drawing borders.

// DetailBox renders a bordered detail panel.
func DetailBox(title string, lines []string) string {
	width := minBoxWidth
	for _, line := range lines {
		if len(line)+boxLinePad > width {
			width = len(line) + boxLinePad
		}
	}
	if len(title)+boxTitlePad > width {
		width = len(title) + boxTitlePad
	}

	border := func(text string) string { return render(&MutedStyle, text) }
	var b strings.Builder

	// Top border
	b.WriteString(border("\u250c\u2500 "))
	b.WriteString(render(&HeaderStyle, title))
	b.WriteString(border(" "))
	remaining := width - len(title) - boxTopPad
	if remaining > 0 {
		b.WriteString(border(strings.Repeat("\u2500", remaining)))
	}
	b.WriteString("\n")

	// Content lines
	for _, line := range lines {
		if line == "" {
			b.WriteString(border("\u2502") + "\n")
		} else {
			b.WriteString(border("\u2502") + " " + line + "\n")
		}
	}

	// Bottom border
	b.WriteString(border("\u2514" + strings.Repeat("\u2500", width)))
	b.WriteString("\n")

	return b.String()
}

// DetailLine renders a label: value pair for use inside DetailBox.
func DetailLine(label, value string) string {
	return render(&LabelStyle, fmt.Sprintf("%-12s", SafeText(label)+":")) + " " + SafeText(value)
}

var noColor atomic.Bool

// kindStyle is the style of ResourceKind.
var kindStyle = lipgloss.NewStyle().Foreground(AccentColor).Bold(true)

// renderColor draws text in a foreground color.
func renderColor(c color.Color, text string) string {
	style := lipgloss.NewStyle().Foreground(c)
	return render(&style, text)
}

// render draws text with style, without any escape sequence after ForceNoColor.
func render(style *lipgloss.Style, text string) string {
	out := style.Render(text)
	if noColor.Load() {
		return ansi.Strip(out)
	}
	return out
}

// ForceNoColor makes every function of this package return plain text.
func ForceNoColor() {
	noColor.Store(true)
}

// Fprintln writes line to w, downsampling the colors to what the terminal of w
// supports and dropping them when w is no terminal or NO_COLOR is set.
func Fprintln(w io.Writer, line string) {
	if noColor.Load() {
		line = ansi.Strip(line)
	}
	_, _ = lipgloss.Fprintln(w, line)
}
