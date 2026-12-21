package auth

import (
	"testing"

	"github.com/zalando/go-keyring"
)

func TestKeyName(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{name: "empty returns default", input: "", expected: "default"},
		{name: "whitespace only returns default", input: "   ", expected: "default"},
		{name: "simple name", input: "production", expected: "production"},
		{name: "trimmed name", input: "  staging  ", expected: "staging"},
		{name: "name with special chars", input: "my-context", expected: "my-context"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := KeyName(tt.input)
			if got != tt.expected {
				t.Fatalf("KeyName(%q) = %q, want %q", tt.input, got, tt.expected)
			}
		})
	}
}

func TestSaveAPIKey_EmptyKey(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		key  string
	}{
		{name: "empty string", key: ""},
		{name: "whitespace only", key: "   "},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := SaveAPIKey("test", tt.key)
			if err == nil {
				t.Fatal("expected error for empty API key")
			}
		})
	}
}

func TestSaveLoadDeleteAPIKey(t *testing.T) {
	keyring.MockInit()

	if err := SaveAPIKey("staging", "sk_test_123"); err != nil {
		t.Fatalf("SaveAPIKey: %v", err)
	}

	got, err := LoadAPIKey("staging")
	if err != nil {
		t.Fatalf("LoadAPIKey: %v", err)
	}
	if got != "sk_test_123" {
		t.Fatalf("expected sk_test_123, got %q", got)
	}

	if err := DeleteAPIKey("staging"); err != nil {
		t.Fatalf("DeleteAPIKey: %v", err)
	}

	_, err = LoadAPIKey("staging")
	if err == nil {
		t.Fatal("expected error for deleted key")
	}
}

func TestDeleteAPIKey_NotFound(t *testing.T) {
	keyring.MockInit()

	if err := DeleteAPIKey("missing"); err != nil {
		t.Fatalf("DeleteAPIKey should ignore not found: %v", err)
	}
}
