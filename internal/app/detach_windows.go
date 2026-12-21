//go:build windows

package app

import (
	"os"
	"time"
)

// Start is not supported on Windows: the script would not outlive this process.
func (App) Start(string, []string, *os.File, string) (int, error) {
	return 0, ErrDetachUnsupported
}

// GroupAlive is false on Windows, where Start never starts anything.
func GroupAlive(int) bool { return false }

// StopGroup does nothing on Windows, where Start never starts anything.
func StopGroup(int, time.Duration) error { return nil }
