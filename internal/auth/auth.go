package auth

import (
	"errors"
	"fmt"
	"strings"

	"github.com/zalando/go-keyring"
)

const serviceName = "strait"

func KeyName(contextName string) string {
	name := strings.TrimSpace(contextName)
	if name == "" {
		return "default"
	}
	return name
}

func SaveAPIKey(contextName, apiKey string) error {
	if strings.TrimSpace(apiKey) == "" {
		return fmt.Errorf("api key cannot be empty")
	}
	return keyring.Set(serviceName, KeyName(contextName), apiKey)
}

func LoadAPIKey(contextName string) (string, error) {
	return keyring.Get(serviceName, KeyName(contextName))
}

func DeleteAPIKey(contextName string) error {
	err := keyring.Delete(serviceName, KeyName(contextName))
	if errors.Is(err, keyring.ErrNotFound) {
		return nil
	}
	return err
}

// DashboardURL derives the dashboard URL from a server URL.
func DashboardURL(serverURL string) string {
	base := strings.TrimRight(strings.TrimSpace(serverURL), "/")
	if base == "" {
		return ""
	}
	// Replace common API subdomains/ports with dashboard equivalents
	base = strings.Replace(base, ":8080", ":5173", 1)
	base = strings.Replace(base, "api.", "app.", 1)
	return base
}

// MaskAPIKey masks an API key showing only the last 4 characters.
func MaskAPIKey(key string) string {
	if len(key) <= 4 {
		return "***"
	}
	return "..." + key[len(key)-4:]
}
