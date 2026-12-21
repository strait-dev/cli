// Package login runs the device-code login against the v2 server: it asks for
// a code, shows it with the dashboard URL, polls until a person approves it
// and returns the key once.
package login

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/strait-dev/cli/internal/credentials"
)

const (
	// slowDownStep is added to the interval on slow_down (RFC 8628).
	slowDownStep    = 5 * time.Second
	defaultInterval = 5 * time.Second
	defaultExpires  = 900 * time.Second
)

// DeviceCode is the server's answer to a device code request.
type DeviceCode struct {
	DeviceCode string
	UserCode   string
	// VerificationURL is a path such as /cli/authorize, or an absolute URL.
	VerificationURL string
	ExpiresIn       time.Duration
	Interval        time.Duration
}

// Token is the approved exchange. The key is returned once.
type Token struct {
	Key       credentials.Key
	ProjectID string
	Scopes    []string
	// ExpiresAt is the key expiry when the server returns it.
	ExpiresAt *time.Time
}

// DeviceAPI is the seam to the server.
type DeviceAPI interface {
	// Start requests a device code.
	Start(ctx context.Context) (DeviceCode, error)
	// Poll exchanges the code. It returns ErrPending, ErrSlowDown, ErrExpired
	// or ErrClaimed until the exchange is done.
	Poll(ctx context.Context, deviceCode string) (Token, error)
}

// Options configures Run.
type Options struct {
	// Interactive says a person can approve the code (see Interactive).
	Interactive bool
	// DashboardURL is the dashboard base joined with the verification path.
	DashboardURL string
	// Out receives the code and the URL. Default io.Discard.
	Out io.Writer
	// OpenBrowser opens the URL. Nil opens nothing. A failure is not fatal:
	// the URL is on Out.
	OpenBrowser func(ctx context.Context, url string) error
	// Sleep waits for d or until ctx ends. Default is a timer.
	Sleep func(ctx context.Context, d time.Duration) error
	// Now is the clock. Default time.Now.
	Now func() time.Time
}

// Result is what login and whoami print.
type Result struct {
	Key       credentials.Key
	ProjectID string
	// Scopes are the permissions of the key.
	Scopes []string
	// ExpiresAt is the key expiry when the server returns it.
	ExpiresAt *time.Time
}

// Interactive implements CLI-D7: false with CI=true or without a terminal.
func Interactive(getenv func(string) string, stdinTTY, stdoutTTY bool) bool {
	if ci, err := strconv.ParseBool(strings.TrimSpace(getenv("CI"))); err == nil && ci {
		return false
	}
	return stdinTTY && stdoutTTY
}

// Run performs the device-code login. It refuses to start, and opens no
// browser, when opts.Interactive is false.
func Run(ctx context.Context, api DeviceAPI, opts Options) (Result, error) {
	if !opts.Interactive {
		return Result{}, notInteractiveError()
	}
	opts = withDefaults(opts)

	dc, err := api.Start(ctx)
	if err != nil {
		return Result{}, &Error{
			code:     CodeFailed,
			message:  "could not start login",
			hint:     "check the server address, then run `strait login` again",
			exitCode: ExitCodeFailure,
			cause:    err,
		}
	}
	interval, deadline := schedule(dc, opts.Now())
	announce(ctx, opts, dc)

	for {
		if err := opts.Sleep(ctx, interval); err != nil {
			return Result{}, fmt.Errorf("wait for approval: %w", err)
		}
		if !opts.Now().Before(deadline) {
			return Result{}, expiredError()
		}
		tok, err := api.Poll(ctx, dc.DeviceCode)
		switch {
		case err == nil:
			return Result(tok), nil
		case errors.Is(err, ErrPending):
		case errors.Is(err, ErrSlowDown):
			interval += slowDownStep
		default:
			return Result{}, pollError(err)
		}
	}
}

// schedule returns the wait between polls and the moment the code expires,
// with the defaults for what the server left out.
func schedule(dc DeviceCode, now time.Time) (interval time.Duration, deadline time.Time) {
	interval, expiresIn := dc.Interval, dc.ExpiresIn
	if interval <= 0 {
		interval = defaultInterval
	}
	if expiresIn <= 0 {
		expiresIn = defaultExpires
	}
	return interval, now.Add(expiresIn)
}

// announce tells the person where to enter the code, and opens the browser when it can.
func announce(ctx context.Context, opts Options, dc DeviceCode) {
	verifyURL := verificationURL(opts.DashboardURL, dc.VerificationURL)
	_, _ = fmt.Fprintf(opts.Out, "Open %s and enter the code %s\n", verifyURL, dc.UserCode)
	if opts.OpenBrowser != nil {
		if err := opts.OpenBrowser(ctx, verifyURL); err != nil {
			_, _ = fmt.Fprintln(opts.Out, "Could not open a browser; open the URL yourself.")
		}
	}
}

// pollError turns an error that ends the wait into the Error the command prints.
func pollError(err error) *Error {
	switch {
	case errors.Is(err, ErrExpired):
		return expiredError()
	case errors.Is(err, ErrClaimed):
		return &Error{
			code:     CodeClaimed,
			message:  "this login code was already used",
			hint:     hintLoginAgain,
			exitCode: ExitCodeAuth,
			cause:    err,
		}
	}
	return &Error{
		code:     CodeFailed,
		message:  "login failed while waiting for approval",
		hint:     hintLoginAgain,
		exitCode: ExitCodeFailure,
		cause:    err,
	}
}

func expiredError() *Error {
	return &Error{
		code:     CodeExpired,
		message:  "the login code expired before it was approved",
		hint:     hintLoginAgain,
		exitCode: ExitCodeAuth,
		cause:    ErrExpired,
	}
}

func withDefaults(opts Options) Options {
	if opts.Out == nil {
		opts.Out = io.Discard
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Sleep == nil {
		opts.Sleep = sleepTimer
	}
	return opts
}

func sleepTimer(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return fmt.Errorf("sleep interrupted: %w", ctx.Err())
	case <-t.C:
		return nil
	}
}

func verificationURL(base, path string) string {
	if strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://") {
		return path
	}
	return strings.TrimRight(base, "/") + "/" + strings.TrimLeft(path, "/")
}
