//go:build e2e

package main

import "testing"

// The end-to-end test of `strait login` runs the built binary without a terminal. The override makes the
// device flow interactive for it, even under CI=true. It exists only in a binary built with the e2e tag.
func TestLoginTestOverrideMakesTheFlowInteractive(t *testing.T) {
	t.Parallel()
	url, polls, starts := authServer(t, 0, loginKey)
	r := newRig(t)
	r.vars = map[string]string{"CI": "true", envTestInteractiveLogin: "1"}
	res := r.run("login", "--server", url)
	if res.code != 0 {
		t.Fatalf("exit %d: %s %s", res.code, res.stdout, res.stderr)
	}
	if starts.Load() != 1 || polls.Load() != 1 || r.browsed.Load() != 1 {
		t.Errorf("starts=%d polls=%d browsed=%d, want 1 each", starts.Load(), polls.Load(), r.browsed.Load())
	}
	assertNoSecret(t, res, loginKey)

	plain := newRig(t)
	plain.vars = map[string]string{"CI": "true"}
	if res := plain.run("login", "--server", url); res.code != ExitAuthError {
		t.Errorf("without the override: exit %d, want 4", res.code)
	}
}
