package codec

import (
	"context"
	"testing"

	"opendustpan.org/opendustpan/pkg/idempotency"
)

// TestStreamReleaseIsLimited wants a time limit of its own on the release: it
// ignores the end of the request, so nothing else stops it.
func TestStreamReleaseIsLimited(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	calls := 0

	var ops StreamOps[struct{}]

	ops.Abandon = func(ctx context.Context, _ idempotency.Ref, _ string) error {
		calls++

		if _, limited := ctx.Deadline(); !limited || ctx.Err() != nil {
			t.Errorf("limited %v, error %v, want a live context with a limit", limited, ctx.Err())
		}

		return nil
	}

	var at IdempotencyAttempt
	if err := ops.release(ctx, at); err != nil || calls != 1 {
		t.Fatalf("release = %v after %d calls, want one call", err, calls)
	}
}
