package callerrortest_test

import (
	"testing"

	"go.uber.org/goleak"
)

// TestMain fails the package if a goroutine continues to run after the tests.
func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}
