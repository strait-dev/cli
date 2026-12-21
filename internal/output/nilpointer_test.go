package output

import (
	"strings"
	"testing"
	"time"
)

// stringerValue has String on a pointer receiver, so a nil *stringerValue panics when String is called.
type stringerValue struct{ n int }

func (s *stringerValue) String() string { return strings.Repeat("x", s.n) }

type nilPointerRow struct {
	ID      string         `json:"id"`
	EndedAt *time.Time     `json:"ended_at"`
	Label   *stringerValue `json:"label"`
	Plain   *int           `json:"plain"`
}

func TestNilPointerRendersEmpty(t *testing.T) {
	t.Parallel()

	ended := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	rows := []nilPointerRow{
		{ID: "run_1"},
		{ID: "run_2", EndedAt: &ended, Label: &stringerValue{n: 3}},
	}
	asMapRow := []map[string]any{{"id": "run_3", "ended_at": (*time.Time)(nil), "label": (*stringerValue)(nil)}}

	for _, format := range []string{"table", "csv"} {
		for name, data := range map[string]any{"struct rows": rows, "map rows": asMapRow, "one struct": &rows[0]} {
			t.Run(format+" "+name, func(t *testing.T) {
				t.Parallel()
				out, err := RenderToString(data, Options{Format: format, TTY: true})
				if err != nil {
					t.Fatalf("render: %v", err)
				}
				if strings.Contains(out, "null") || strings.Contains(out, "<nil>") {
					t.Errorf("a nil pointer printed a placeholder: %q", out)
				}
				if !strings.Contains(out, "run_") {
					t.Errorf("the row is missing: %q", out)
				}
			})
		}
	}

	out, err := RenderToString(rows, Options{Format: "csv"})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 3 {
		t.Fatalf("csv lines = %q", lines)
	}
	if !strings.Contains(lines[2], "xxx") || !strings.Contains(lines[2], "2026-12-21") {
		t.Errorf("a set pointer lost its value: %q", lines[2])
	}
}
