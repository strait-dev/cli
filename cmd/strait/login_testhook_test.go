//go:build !e2e

package main

import (
	"strings"
	"testing"
)

// testOverrideName is the variable the e2e-tagged binary reads; the released binary must ignore it.
const testOverrideName = "STRAIT_INTERNAL_TEST_INTERACTIVE_LOGIN"

func TestReleasedBinaryIgnoresTheTestOverride(t *testing.T) {
	t.Parallel()
	url, _, starts := authServer(t, 0, loginKey)
	r := newRig(t)
	r.vars = map[string]string{"CI": "true", testOverrideName: "1"}
	if res := r.run("login", "--server", url); res.code != ExitAuthError {
		t.Errorf("exit %d, want 4: the released binary must not start the device flow", res.code)
	}
	if starts.Load() != 0 {
		t.Errorf("starts=%d, want 0", starts.Load())
	}
}

func TestLoginTestOverrideIsNotDocumented(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"login", "--help"}, {"guide"}, {"commands", "--json"}} {
		if res := runCLI(t, args...); strings.Contains(res.stdout+res.stderr, testOverrideName) {
			t.Errorf("%v documents the test override", args)
		}
	}
}
