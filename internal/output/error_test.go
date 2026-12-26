package output_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/strait-dev/cli/internal/output"
	"github.com/strait-dev/cli/internal/styles"
)

func init() { styles.ForceNoColor() }

func TestErrorsAsJSON(t *testing.T) {
	t.Parallel()
	cases := []struct {
		format string
		tty    bool
		want   bool
	}{
		{"", false, true},
		{"", true, false},
		{"json", true, true},
		{"jsonl", true, true},
		{"compact", true, true},
		{"table", false, false},
		{"yaml", false, false},
		{"xml", false, true},
		{"xml", true, false},
	}
	for _, tc := range cases {
		if got := output.ErrorsAsJSON(tc.format, tc.tty); got != tc.want {
			t.Errorf("ErrorsAsJSON(%q, tty=%v) = %v, want %v", tc.format, tc.tty, got, tc.want)
		}
	}
}

func TestWriteErrorJSONShape(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	err := output.WriteError(&stdout, &stderr, output.ErrorBody{
		Code: "validation_failed", Message: "required field is missing", Field: "slug",
		Hint: "read the schema with `strait api describe create-job`", RequestID: "req_1",
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want nothing in JSON mode", stderr.String())
	}
	var got map[string]map[string]string
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, stdout.String())
	}
	e := got["error"]
	want := map[string]string{
		"code": "validation_failed", "message": "required field is missing", "field": "slug",
		"hint": "read the schema with `strait api describe create-job`", "request_id": "req_1",
	}
	if len(got) != 1 || len(e) != len(want) {
		t.Fatalf("shape = %v, want only error with %d keys", got, len(want))
	}
	for k, v := range want {
		if e[k] != v {
			t.Errorf("error.%s = %q, want %q", k, e[k], v)
		}
	}
}

func TestWriteErrorOmitsEmptyOptionalKeys(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if err := output.WriteError(&stdout, &stderr, output.ErrorBody{Message: "boom"}, true); err != nil {
		t.Fatal(err)
	}
	var got map[string]map[string]string
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["error"]["code"] != "error" || got["error"]["message"] != "boom" || len(got["error"]) != 2 {
		t.Errorf("error = %v, want code error and message only", got["error"])
	}
}

func TestWriteErrorStyledLineGoesToStderr(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	err := output.WriteError(&stdout, &stderr, output.ErrorBody{
		Code: "not_found", Message: "run not found\nsecond line", Hint: "run `strait runs list`", RequestID: "req_9",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSuffix(stderr.String(), "\n")
	if stdout.Len() != 0 || strings.Contains(line, "\n") {
		t.Fatalf("stdout = %q, stderr = %q; want nothing on stdout and one line on stderr", stdout.String(), stderr.String())
	}
	for _, want := range []string{"run not found second line", "hint: run `strait runs list`", "req_9"} {
		if !strings.Contains(line, want) {
			t.Errorf("line %q lacks %q", line, want)
		}
	}
}

func TestWriteErrorRedactsSecrets(t *testing.T) {
	t.Parallel()
	for _, asJSON := range []bool{true, false} {
		var stdout, stderr bytes.Buffer
		_ = output.WriteError(&stdout, &stderr, output.ErrorBody{
			Message: "bad key " + apiKey, Hint: "my-custom-secret-value was refused",
		}, asJSON, "my-custom-secret-value")
		all := stdout.String() + stderr.String()
		if strings.Contains(all, apiKey) || strings.Contains(all, "my-custom-secret-value") || !strings.Contains(all, output.Redacted) {
			t.Errorf("asJSON=%v printed a secret: %s", asJSON, all)
		}
	}
}
