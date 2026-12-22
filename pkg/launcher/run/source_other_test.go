//go:build !linux

package run_test

import "testing"

// withStepUser skips the test: a step user needs Linux.
func withStepUser(t *testing.T, _ runConfig) {
	t.Helper()
	t.Skip("a step user needs Linux")
}
