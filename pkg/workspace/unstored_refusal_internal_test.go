package workspace

import (
	"context"
	"fmt"
	"io"
	"testing"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// TestUnstoredInstallRefusedKeepsUnknownErrors pins the definite refusals of
// the recovery store. An error that may follow an attempted commit must keep
// the staged blob, so only a known refusal permits cleanup.
func TestUnstoredInstallRefusedKeepsUnknownErrors(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"missing target", ErrNotFound, true},
		{"late receipt", ErrUnstoredLate, true},
		{"stored receipt", ErrUnstoredStored, true},
		{"no hold", ErrUnstoredNotHeld, true},
		{"partial claim", ErrUnstoredClaimed, true},
		{"not next", ErrUnstoredNotNext, true},
		{"locked", ErrLocked, true},
		{"fenced", namespace.ErrFenced, true},
		{"invalid", ErrInvalidState, true},
		{"lost commit", fmt.Errorf("transaction: %w", io.ErrUnexpectedEOF), false},
		{"deadline", context.DeadlineExceeded, false},
		{"closed pipe", fmt.Errorf("commit: %w", io.ErrClosedPipe), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := unstoredInstallRefused(tc.err); got != tc.want {
				t.Fatalf("unstoredInstallRefused(%v) = %t, want %t", tc.err, got, tc.want)
			}
		})
	}
}
