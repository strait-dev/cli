//go:build !e2e

package main

// testForcesInteractiveLogin is false in every binary but the one the end-to-end test builds with the
// e2e tag: the released binary reads no test-only variable.
func testForcesInteractiveLogin(func(string) string) bool { return false }
