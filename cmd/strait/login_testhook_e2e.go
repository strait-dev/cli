//go:build e2e

package main

// envTestInteractiveLogin is set to "1" by the end-to-end test of `strait login`, which runs the built
// binary without a terminal. It exists only in a binary built with the e2e tag, as that test builds it.
const envTestInteractiveLogin = "STRAIT_INTERNAL_TEST_INTERACTIVE_LOGIN"

// testForcesInteractiveLogin reports whether the end-to-end test asked the device flow to run as if
// there were a terminal.
func testForcesInteractiveLogin(getenv func(string) string) bool {
	return getenv(envTestInteractiveLogin) == "1"
}
