package output_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/strait-dev/cli/internal/output"
)

var (
	apiKey     = "strait_" + strings.Repeat("ab12", 16)
	supportKey = "strait_support_" + strings.Repeat("0f", 24)
	whsec      = "whsec_" + strings.Repeat("Zy9", 8)
	jwt        = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dBjftJeZ4CVPmB92K27uhbUJU1p1r"
)

func secretData() map[string]any {
	return map[string]any{
		"id":      "key_01",
		"api_key": apiKey,
		"nested":  map[string]any{"support": supportKey, "hook": whsec},
		"note":    "Authorization: Bearer abcdefghijklmnop0123456789",
		"jwt":     jwt,
	}
}

// TestOutputHasNoSecret covers SEC-045: no format prints a key or a secret.
func TestOutputHasNoSecret(t *testing.T) {
	t.Parallel()
	formats := []output.Options{
		{Format: "json"},
		{Format: "yaml"},
		{Format: "table"},
		{Format: "wide"},
		{Format: "csv"},
		{Format: "jsonl"},
		{Format: "compact"},
		{Format: "go-template", Template: "{{.api_key}} {{.nested}} {{.note}} {{.jwt}}"},
		{Format: "jsonpath", JSONPath: "$.api_key"},
	}
	for _, opts := range formats {
		t.Run(opts.Format, func(t *testing.T) {
			t.Parallel()
			var buf bytes.Buffer
			if err := output.Render(&buf, secretData(), opts); err != nil {
				t.Fatalf("Render: %v", err)
			}
			got := buf.String()
			for _, secret := range []string{apiKey, supportKey, whsec, jwt, "abcdefghijklmnop0123456789"} {
				if strings.Contains(got, secret) {
					t.Errorf("%s output holds %q:\n%s", opts.Format, secret, got)
				}
			}
			if !strings.Contains(got, output.Redacted) {
				t.Errorf("%s output was not redacted:\n%s", opts.Format, got)
			}
		})
	}
}

func TestRedactedJSONStaysValid(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	if err := output.Render(&buf, secretData(), output.Options{Format: "json"}); err != nil {
		t.Fatal(err)
	}
	var back map[string]any
	if err := json.Unmarshal(buf.Bytes(), &back); err != nil {
		t.Fatalf("redacted JSON is not JSON: %v\n%s", err, buf.String())
	}
	if back["api_key"] != output.Redacted || back["id"] != "key_01" {
		t.Errorf("back = %v", back)
	}
}

func TestRevealKeepsTheKey(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	if err := output.Render(&buf, secretData(), output.Options{Format: "json", Reveal: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), apiKey) {
		t.Errorf("Reveal dropped the key:\n%s", buf.String())
	}
}

func TestRedactExtraSecretsAndShortOnes(t *testing.T) {
	t.Parallel()
	custom := "my-own-token-value-123"
	got := output.Redact("token="+custom+" word=in", custom, "in")
	if strings.Contains(got, custom) || !strings.Contains(got, "word=in") {
		t.Errorf("Redact = %q, want the custom secret gone and short secrets ignored", got)
	}
}

func TestRedactPrivateKeyBlockInJSONString(t *testing.T) {
	t.Parallel()
	doc := `{"pem":"-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEA0Z3VS5JJcds3xfn\n-----END RSA PRIVATE KEY-----","after":"kept"}`
	got := output.Redact(doc)
	var back map[string]string
	if err := json.Unmarshal([]byte(got), &back); err != nil || back["after"] != "kept" || strings.Contains(got, "MIIEow") {
		t.Errorf("Redact = %s (%v)", got, err)
	}
	truncated := `{"pem":"-----BEGIN PRIVATE KEY-----\nMIIEow","after":"kept"}`
	got = output.Redact(truncated)
	if err := json.Unmarshal([]byte(got), &back); err != nil || back["after"] != "kept" {
		t.Errorf("a PEM without its end line broke the document: %s (%v)", got, err)
	}
}

func TestHoldsSecret(t *testing.T) {
	t.Parallel()
	if !output.HoldsSecret("x "+apiKey) || output.HoldsSecret("strait_ is the prefix of a key") || output.HoldsSecret("run_01H") {
		t.Error("HoldsSecret misjudged a value")
	}
}
