package postgres

import (
	"context"
	"testing"

	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// TestRestoreSwapRetryAfterKeep runs the retry case of the store suite: a
// swap fails after its keeps and the retry decides another way. The swap is
// one transaction, so the failure rolls back the keeps of the first attempt.
func TestRestoreSwapRetryAfterKeep(t *testing.T) {
	t.Parallel()

	for _, tc := range storetest.SwapRetryCases() {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()

			s := openAt(t, membershipURL(t), "")

			storetest.CheckSwapRetryAfterKeep(t, s, s.SettingStore(), func(hook func(context.Context) error) {
				s.swapAfterKeepHook = hook
			}, tc)
		})
	}
}

// swapFaults returns each place where the store tests fail a swap after it
// changed the staged schema. The swap is one transaction, so each failure
// rolls back.
func swapFaults(s *Store) []storetest.SwapFault {
	return []storetest.SwapFault{
		{Name: "after the keeps", Install: func(hook func(context.Context) error) { s.swapAfterKeepHook = hook }},
		{Name: "before the commit", Install: func(hook func(context.Context) error) { s.swapBeforeCommitHook = hook }},
	}
}

// TestRestoreSwapRetryAfterFaults runs the fault cases of the store suite, for
// a restore that keeps the access tables and for one that replaces them: a
// swap fails at each place in turn, then once more at the last place.
func TestRestoreSwapRetryAfterFaults(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		keepAccess bool
	}{
		{name: "keep the access tables", keepAccess: true},
		{name: "replace the access tables", keepAccess: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := openAt(t, membershipURL(t), "")
			faults := swapFaults(s)

			r := s.Runners()
			ports := storetest.RunnerPorts{Pools: r, Members: r, Sessions: r, Proxy: r}

			storetest.CheckSwapRetryAfterFaults(t, s, ports, append(faults, faults[len(faults)-1]), tc.keepAccess)
		})
	}
}
