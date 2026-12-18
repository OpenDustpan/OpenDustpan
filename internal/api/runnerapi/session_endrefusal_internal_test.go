package runnerapi

import (
	"context"
	"fmt"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/runner"
)

// silentMembers is a member store that never answers a read of a runner: it
// returns when its context ends.
type silentMembers struct {
	runner.MemberStore
}

func (silentMembers) Runner(ctx context.Context, _ string) (runner.Runner, error) {
	<-ctx.Done()

	return runner.Runner{}, fmt.Errorf("read runner: %w", context.Cause(ctx))
}

// silentSessions is a session store that never answers a lookup of a claim.
type silentSessions struct {
	runner.SessionStore
}

func (silentSessions) LookupClaim(ctx context.Context, _ durable.Claim) (runner.ClaimRecord, error) {
	<-ctx.Done()

	return runner.ClaimRecord{}, fmt.Errorf("look up claim: %w", context.Cause(ctx))
}

// TestUnphasedEndRefusalFactsHaveADeadline sends a refused exit report to
// stores that never answer. The reads of the runner and of the claim must end
// at the deadline, with the placeholder job and no namespace, also when the
// client canceled the request first. The test fails when the deadline is
// removed: the reads then wait for ever.
func TestUnphasedEndRefusalFactsHaveADeadline(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var h Handler

		h.members, h.handoffs = silentMembers{MemberStore: nil}, silentSessions{SessionStore: nil}
		h.logger = slog.New(slog.DiscardHandler)

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		start := time.Now()
		ns, jobID := h.unphasedEndRefusalFacts(ctx, &runner.Session{
			ID: "ses-1", Kind: runner.SessionKindLauncher, Operation: "op-1", Token: 1, Runner: "rn-1",
			Key: runner.Key{Public: nil, CreatedAt: time.Time{}}, CreatedAt: time.Time{}, StepUser: nil,
		})

		if elapsed := time.Since(start); elapsed != endRefusalReadTimeout {
			t.Fatalf("the reads ended after %v, want the deadline %v", elapsed, endRefusalReadTimeout)
		}

		if ns != "" || jobID != "(unknown)" {
			t.Fatalf("facts = %q %q, want no namespace and the placeholder job", ns, jobID)
		}
	})
}
