package sqlite_test

import (
	"context"
	"runtime"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/registry/registrytest"
)

// TestRegistryWaitsForRestoreSwap holds the lock that the online restore swap
// and Close take while they replace or close the database handle. Each call
// waits for it, so no call reads a handle that is closed or replaced.
func TestRegistryWaitsForRestoreSwap(t *testing.T) {
	t.Parallel()

	s := open(t)
	h := registryHoldHarness(t, s, newRegistryHarness(t, s))

	for name, call := range registrytest.HoldCalls(t, &h) {
		unlock := sqlite.HoldSwapLock(s)
		done := make(chan error, 1)

		go runDuringSwap(done, call)

		waited, early := waitForSwapLock(done)

		unlock()

		if !waited {
			t.Errorf("%s ran during the swap: %v", name, early)

			continue
		}

		if err := <-done; err != nil {
			t.Errorf("%s after the swap: %v", name, err)
		}
	}
}

// TestCallersWaitForRestoreSwap is TestRegistryWaitsForRestoreSwap for the reads
// of the subjects of a caller.
func TestCallersWaitForRestoreSwap(t *testing.T) {
	t.Parallel()

	s := open(t)

	for name, read := range map[string]func(context.Context, string) ([]access.Subject, error){
		"SubjectsOf":        s.SubjectsOf,
		"EnabledSubjectsOf": s.EnabledSubjectsOf,
	} {
		unlock := sqlite.HoldSwapLock(s)
		done := make(chan error, 1)

		go runDuringSwap(done, func() error {
			_, err := read(t.Context(), "alice")

			return err
		})

		waited, early := waitForSwapLock(done)

		unlock()

		if !waited {
			t.Errorf("%s ran during the swap: %v", name, early)

			continue
		}

		if err := <-done; err != nil {
			t.Errorf("%s after the swap: %v", name, err)
		}
	}
}

// runDuringSwap sends the answer of call. waitForSwapLock finds its goroutine by
// the name of this function.
func runDuringSwap(done chan<- error, call func() error) { done <- call() }

// waitForSwapLock returns true when the goroutine of runDuringSwap waits for the
// shared lock of the store. It returns false and the answer of the call when the
// call ended without the wait.
func waitForSwapLock(done <-chan error) (bool, error) {
	const poll = time.Millisecond

	tick := time.NewTicker(poll)
	defer tick.Stop()

	for {
		select {
		case err := <-done:
			return false, err
		case <-tick.C:
		}

		for stack := range strings.SplitSeq(allStacks(), "\n\n") {
			if strings.Contains(stack, "runDuringSwap(") && strings.Contains(stack, "(*RWMutex).RLock") {
				return true, nil
			}
		}
	}
}

// allStacks returns the stack of each goroutine.
func allStacks() string {
	const first = 1 << 20

	for buf := make([]byte, first); ; buf = make([]byte, 2*len(buf)) {
		if n := runtime.Stack(buf, true); n < len(buf) {
			return string(buf[:n])
		}
	}
}
