package dustpan

import (
	"context"
	"fmt"
	"io"
	"testing"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// TestKeptStoreRefusedKeepsUnknownErrors pins the definite refusals of the
// recovery file record write. An unknown outcome can follow a commit, so the
// sealed file and its item key must stay for the receipt that may name them.
func TestKeptStoreRefusedKeepsUnknownErrors(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"invalid", job.ErrInvalid, true},
		{"missing job", job.ErrNotFound, true},
		{"claim lost", job.ErrClaimLost, true},
		{"closed window", job.ErrUnstoredClosed, true},
		{"conflict", job.ErrUnstoredConflict, true},
		{"too large", job.ErrUnstoredTooLarge, true},
		{"namespace missing", namespace.ErrNotFound, true},
		{"fenced", namespace.ErrFenced, true},
		{"lost commit", fmt.Errorf("transaction: %w", io.ErrUnexpectedEOF), false},
		{"deadline", context.DeadlineExceeded, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := keptStoreRefused(tc.err); got != tc.want {
				t.Fatalf("keptStoreRefused(%v) = %t, want %t", tc.err, got, tc.want)
			}
		})
	}
}
