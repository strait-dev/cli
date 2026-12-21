package runwatch_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/strait-dev/cli/internal/api/gen"
	"github.com/strait-dev/cli/internal/runwatch"
)

// fakeClock advances only when Sleep is called.
type fakeClock struct {
	now    time.Time
	sleeps []time.Duration
}

func (c *fakeClock) Now() time.Time { return c.now }

func (c *fakeClock) Sleep(_ context.Context, d time.Duration) error {
	c.sleeps = append(c.sleeps, d)
	c.now = c.now.Add(d)
	return nil
}

// scripted answers one status per poll and repeats the last.
type scripted struct {
	statuses []gen.RunStatus
	polls    int
	err      error
}

func (s *scripted) Run(_ context.Context, id string) (*gen.Run, error) {
	if s.err != nil {
		return nil, s.err
	}
	i := min(s.polls, len(s.statuses)-1)
	s.polls++
	return &gen.Run{Id: id, Status: s.statuses[i]}, nil
}

func TestFinalAndFailed(t *testing.T) {
	t.Parallel()
	tests := []struct {
		status        gen.RunStatus
		final, failed bool
	}{
		{gen.RunStatusScheduled, false, false},
		{gen.RunStatusQueued, false, false},
		{gen.RunStatusRunning, false, false},
		{gen.RunStatusWaiting, false, false},
		{gen.RunStatusPaused, false, false},
		{gen.RunStatusCompleted, true, false},
		{gen.RunStatusFailed, true, true},
		{gen.RunStatusTimedOut, true, true},
		{gen.RunStatusExpired, true, true},
		{gen.RunStatusCanceled, true, true},
		{gen.RunStatusDeadLetter, true, true},
	}
	for _, tt := range tests {
		t.Run(string(tt.status), func(t *testing.T) {
			t.Parallel()
			if got := runwatch.Final(tt.status); got != tt.final {
				t.Errorf("Final = %v, want %v", got, tt.final)
			}
			if got := runwatch.Failed(tt.status); got != tt.failed {
				t.Errorf("Failed = %v, want %v", got, tt.failed)
			}
		})
	}
}

func TestWatchStopsAtFinalStatus(t *testing.T) {
	t.Parallel()
	clock := &fakeClock{now: time.Unix(0, 0)}
	src := &scripted{statuses: []gen.RunStatus{gen.RunStatusQueued, gen.RunStatusRunning, gen.RunStatusFailed}}
	var seen []gen.RunStatus
	run, err := runwatch.Watch(t.Context(), src, "run_1", runwatch.Options{
		Interval: time.Second, Clock: clock,
		OnPoll: func(_ context.Context, r *gen.Run) error { seen = append(seen, r.Status); return nil },
	})
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}
	if run.Status != gen.RunStatusFailed || src.polls != 3 {
		t.Errorf("status %s after %d polls", run.Status, src.polls)
	}
	if len(seen) != 3 || len(clock.sleeps) != 2 {
		t.Errorf("OnPoll saw %v, slept %v", seen, clock.sleeps)
	}
}

func TestWatchTimeout(t *testing.T) {
	t.Parallel()
	clock := &fakeClock{now: time.Unix(0, 0)}
	src := &scripted{statuses: []gen.RunStatus{gen.RunStatusRunning}}
	run, err := runwatch.Watch(t.Context(), src, "run_1", runwatch.Options{
		Interval: 4 * time.Second, Timeout: 10 * time.Second, Clock: clock,
	})
	if !errors.Is(err, runwatch.ErrTimeout) {
		t.Fatalf("err = %v, want ErrTimeout", err)
	}
	if run == nil || run.Status != gen.RunStatusRunning {
		t.Errorf("run = %+v, want the last run read", run)
	}
	// 4s, 4s, then the 2s that are left: the wait never overshoots.
	want := []time.Duration{4 * time.Second, 4 * time.Second, 2 * time.Second}
	if len(clock.sleeps) != len(want) {
		t.Fatalf("sleeps %v, want %v", clock.sleeps, want)
	}
	for i := range want {
		if clock.sleeps[i] != want[i] {
			t.Errorf("sleep %d = %s, want %s", i, clock.sleeps[i], want[i])
		}
	}
}

func TestWatchSourceError(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	_, err := runwatch.Watch(t.Context(), &scripted{err: boom}, "run_1", runwatch.Options{Clock: &fakeClock{}})
	if !errors.Is(err, boom) {
		t.Errorf("err = %v, want boom wrapped", err)
	}
}

func TestWatchOnPollErrorStops(t *testing.T) {
	t.Parallel()
	stop := errors.New("stop")
	src := &scripted{statuses: []gen.RunStatus{gen.RunStatusRunning}}
	_, err := runwatch.Watch(t.Context(), src, "run_1", runwatch.Options{
		Clock:  &fakeClock{},
		OnPoll: func(context.Context, *gen.Run) error { return stop },
	})
	if !errors.Is(err, stop) || src.polls != 1 {
		t.Errorf("err = %v after %d polls", err, src.polls)
	}
}
