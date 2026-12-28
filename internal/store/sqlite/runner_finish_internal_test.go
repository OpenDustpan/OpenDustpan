package sqlite

import (
	"context"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/idempotency/idempotencytest"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner/runnertest"
)

// retiredDomain makes the namespaces of the test. The test calls no other
// method of the interface.
type retiredDomain struct {
	runnertest.Domain

	s *Store
}

func (d retiredDomain) CreateNamespace(ctx context.Context, name namespace.Name) (namespace.Fence, error) {
	ns := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: time.UnixMilli(1_700_000_000_000).UTC(), Name: name,
		PrimaryInstallation: "eu-west", FailoverVersion: 1,
		Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}

	return ns.Fence(), d.s.CreateNamespace(ctx, ns)
}

// TestFinishRetired proves that the transaction that stores the answer of a
// retire with no change checks the fence, the namespace and the retirement
// again, and passes in maintenance mode.
func TestFinishRetired(t *testing.T) {
	t.Parallel()

	s := openInternalTemplated(t)
	r := s.Runners()

	runnertest.FinishRetired(t, runnertest.Harness{
		Pools: r, Members: r, Sessions: r, Domain: retiredDomain{Domain: nil, s: s},
		Canceler: nil, Sweeps: r, SweepStarter: nil,
		Records: s.Idempotency(idempotencytest.TestWrapper(t, 1)),
	}, r.finishRetired, func(on bool) error {
		if on {
			return s.SetState(t.Context(), maintenance.StateMaintenance)
		}

		return s.SetState(t.Context(), maintenance.StateNormal)
	})
}

// TestFinishRevokedToken proves that the transaction that stores the answer
// of a revoke with no change checks the fence, the namespace and the revocation
// again, and passes in maintenance mode.
func TestFinishRevokedToken(t *testing.T) {
	t.Parallel()

	s := openInternalTemplated(t)
	r := s.Runners()

	runnertest.FinishRevokedToken(t, runnertest.Harness{
		Pools: r, Members: r, Sessions: r, Domain: retiredDomain{Domain: nil, s: s},
		Canceler: nil, Sweeps: r, SweepStarter: nil,
		Records: s.Idempotency(idempotencytest.TestWrapper(t, 1)),
	}, r.finishRevokedToken, func(on bool) error {
		if on {
			return s.SetState(t.Context(), maintenance.StateMaintenance)
		}

		return s.SetState(t.Context(), maintenance.StateNormal)
	})
}
