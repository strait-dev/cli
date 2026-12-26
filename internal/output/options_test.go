package output

import (
	"errors"
	"strings"
	"testing"
)

func TestCheckOptions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		opts Options
		bad  bool
	}{
		{"no format", Options{}, false},
		{"every known format", Options{Format: "csv"}, false},
		{"unknown format", Options{Format: "xml"}, true},
		{"go-template without a template", Options{Format: "go-template"}, true},
		{"go-template with a template", Options{Format: "go-template", Template: "{{.id}}"}, false},
		{"jsonpath without an expression", Options{Format: "jsonpath"}, true},
		{"jsonpath with an expression", Options{Format: "jsonpath", JSONPath: "$.id"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := CheckOptions(tt.opts)
			var optErr *OptionError
			if tt.bad != errors.As(err, &optErr) {
				t.Fatalf("CheckOptions(%+v) = %v, want bad=%v", tt.opts, err, tt.bad)
			}
		})
	}
}

func TestBadExpressionsAreOptionErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		opts Options
	}{
		{"template that does not parse", Options{Format: "go-template", Template: "{{.id"}},
		{"jsonpath that does not parse", Options{Format: "jsonpath", JSONPath: "$.["}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := RenderToString(map[string]any{"id": "1"}, tt.opts)
			if _, ok := errors.AsType[*OptionError](err); !ok {
				t.Fatalf("err = %v, want an OptionError", err)
			}
		})
	}
}

type typedRun struct {
	RunID    string `json:"run_id"`
	Attempts int64  `json:"attempts"`
}

// TestYAMLUsesJSONNames proves YAML shows a struct with its JSON keys and exact integers, like JSON does.
func TestYAMLUsesJSONNames(t *testing.T) {
	t.Parallel()
	out, err := RenderToString(typedRun{RunID: "run_1", Attempts: 12345678901}, Options{Format: "yaml"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"run_id: run_1", "attempts: 12345678901"} {
		if !strings.Contains(out, want) {
			t.Errorf("yaml lacks %q:\n%s", want, out)
		}
	}
}

func TestGenericKeepsIntegersExact(t *testing.T) {
	t.Parallel()
	got, err := Generic([]typedRun{{RunID: "run_1", Attempts: 9007199254740993}})
	if err != nil {
		t.Fatal(err)
	}
	rows, ok := got.([]any)
	if !ok || len(rows) != 1 {
		t.Fatalf("Generic = %#v", got)
	}
	row, ok := rows[0].(map[string]any)
	if !ok || row["attempts"] != int64(9007199254740993) || row["run_id"] != "run_1" {
		t.Fatalf("row = %#v", rows[0])
	}
}
