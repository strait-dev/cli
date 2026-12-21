//go:build windows

package app

import (
	"context"
	"os"
	"time"
)

// Start is not supported on Windows: the script would not outlive this process.
func (App) Start(context.Context, string, []string, *os.File, string) (int, error) {
	return 0, ErrDetachUnsupported
}

// GroupAlive is false on Windows, where Start never starts anything.
func GroupAlive(context.Context, int) bool { return false }

// StopGroup does nothing on Windows, where Start never starts anything.
func StopGroup(context.Context, int, time.Duration) error { return nil }
