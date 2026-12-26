package runnerapi_test

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// TestRenewAnswersTheLeaseOfThePool proves that each renewal, of the runner and
// of the launcher, answers the lease that the server used. An administrator made
// the lease shorter while the claim ran, so the lease of the poll is not true
// any more.
//
// Removal test: answer the lease of the claim, or no lease, in renew or
// sessionRenew.
func TestRenewAnswersTheLeaseOfThePool(t *testing.T) {
	t.Parallel()

	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s := newSessionEnv(t, b)
			if got := s.work.Lease.Std(); got != runner.DefaultLease {
				t.Fatalf("lease of the poll = %v, want %v", got, runner.DefaultLease)
			}

			s.setLease(t, runner.MinLease)
			s.checkLease(t, "renewal of the runner", s.runner.renew(s.work.Operation))

			l := s.launch()

			// The runner renews nothing now, so the answer names no lease.
			if resp := s.runner.renew(s.work.Operation); !resp.SessionOpen || resp.Lease != 0 {
				t.Errorf("renewal with an open session = %+v, want an open session and no lease", resp)
			}

			s.checkLease(t, "renewal of the launcher", renewOf(t, l))
		})
	}
}

// setLease changes the lease of the pool.
func (s *sessionEnv) setLease(t *testing.T, lease time.Duration) {
	t.Helper()

	p, err := s.store.runners.Pool(t.Context(), s.pool)
	if err != nil {
		t.Fatalf("read the pool: %v", err)
	}

	p.Lease = lease

	if _, err = s.store.runners.UpdatePool(t.Context(), p, s.fence, nil); err != nil {
		t.Fatalf("update the pool: %v", err)
	}
}

// checkLease checks that resp has the shortest lease, and that the server keeps
// the claim no longer than it.
func (s *sessionEnv) checkLease(t *testing.T, name string, resp protocol.RenewResponse) {
	t.Helper()

	if resp.Lease.Std() != runner.MinLease {
		t.Errorf("%s: lease = %v, want %v", name, resp.Lease.Std(), runner.MinLease)
	}

	op, err := s.store.operations.Get(t.Context(), durable.ID(s.work.Operation))
	if err != nil {
		t.Fatalf("get the operation: %v", err)
	}

	// The margin is far below the difference between the two leases of the test.
	if left := time.Until(op.Claim.ExpiresAt); left > runner.MinLease+10*time.Second {
		t.Errorf("%s: the claim ends in %v, want about %v", name, left, runner.MinLease)
	}
}
