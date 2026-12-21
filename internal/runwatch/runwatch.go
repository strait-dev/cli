// Package runwatch waits for a run to reach a final status.
//
// A run moves through 11 statuses and ends in one of six. Watch polls the run
// through a Source, tells the caller of every poll, and stops when the run is
// final or when the wait runs out. The clock is a parameter, so a test advances
// time without sleeping.
package runwatch

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/strait-dev/cli/internal/api/gen"
)

// DefaultInterval is how long Watch waits between two polls when Options.Interval is zero.
const DefaultInterval = 2 * time.Second

// ErrTimeout is returned, wrapped, by Watch when the wait ended before the run did.
var ErrTimeout = errors.New("wait timed out before the run ended")

// Source reads a run. The API client adapts to it, and a test fakes it.
type Source interface {
	// Run reads the run with this id.
	Run(ctx context.Context, id string) (*gen.Run, error)
}

// Clock tells the time and waits. The zero Options use the real one.
type Clock interface {
	// Now is the current time.
	Now() time.Time
	// Sleep waits for d, or returns the error of ctx when it ends first.
	Sleep(ctx context.Context, d time.Duration) error
}

// Options tunes Watch.
type Options struct {
	// Interval is the wait between polls: zero means DefaultInterval.
	Interval time.Duration
	// Timeout ends the wait after this long: zero means no limit.
	Timeout time.Duration
	// OnPoll is called after every poll, the last one included, with the run as read. An error stops Watch.
	OnPoll func(ctx context.Context, run *gen.Run) error
	// Clock is the time source: nil means the real clock.
	Clock Clock
}

// Final reports whether status is one a run never leaves.
func Final(status gen.RunStatus) bool {
	switch status {
	case gen.RunStatusCompleted, gen.RunStatusFailed, gen.RunStatusTimedOut,
		gen.RunStatusExpired, gen.RunStatusCanceled, gen.RunStatusDeadLetter:
		return true
	default:
		return false
	}
}

// Failed reports whether status is a final status that is not a success.
func Failed(status gen.RunStatus) bool {
	return Final(status) && status != gen.RunStatusCompleted
}

// Watch polls run id until it is final and returns it. When Options.Timeout passes first it returns the last
// run read and an error that wraps ErrTimeout. A failed poll returns the error of the source.
func Watch(ctx context.Context, src Source, id string, opts Options) (*gen.Run, error) {
	clock := opts.Clock
	if clock == nil {
		clock = realClock{}
	}
	interval := opts.Interval
	if interval <= 0 {
		interval = DefaultInterval
	}
	var deadline time.Time
	if opts.Timeout > 0 {
		deadline = clock.Now().Add(opts.Timeout)
	}
	for {
		run, done, err := pollOnce(ctx, src, id, opts.OnPoll)
		if err != nil || done {
			return run, err
		}
		wait, ok := nextWait(clock, deadline, interval)
		if !ok {
			return run, fmt.Errorf("run %s is still %s after %s: %w", id, run.Status, opts.Timeout, ErrTimeout)
		}
		if err := clock.Sleep(ctx, wait); err != nil {
			return run, fmt.Errorf("wait for run %s: %w", id, err)
		}
	}
}

// pollOnce reads the run and tells onPoll, when it is set. done reports a final run.
func pollOnce(ctx context.Context, src Source, id string, onPoll func(ctx context.Context, run *gen.Run) error) (run *gen.Run, done bool, err error) {
	run, err = src.Run(ctx, id)
	if err != nil {
		return nil, false, fmt.Errorf("read run %s: %w", id, err)
	}
	if onPoll != nil {
		if err := onPoll(ctx, run); err != nil {
			return run, false, err
		}
	}
	return run, Final(run.Status), nil
}

// nextWait is how long to sleep before the next poll: the interval, cut short at
// a deadline. ok is false when the deadline has passed. A zero deadline is none.
func nextWait(clock Clock, deadline time.Time, interval time.Duration) (wait time.Duration, ok bool) {
	if deadline.IsZero() {
		return interval, true
	}
	left := deadline.Sub(clock.Now())
	if left <= 0 {
		return 0, false
	}
	return min(interval, left), true
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

func (realClock) Sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return fmt.Errorf("sleep: %w", ctx.Err())
	case <-timer.C:
		return nil
	}
}
