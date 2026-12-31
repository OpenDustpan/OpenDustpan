package postgres_test

import (
	"os"
	"testing"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

func TestJobClaimEndConformance(t *testing.T) {
	t.Parallel()

	if os.Getenv(envURL) == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	storetest.RunJobClaimEnd(t, func(t *testing.T) storetest.JobClaimEndWorld {
		t.Helper()

		s := openUnitStateStore(t)
		fence, unit := unitStateTofuUnit(t, s)

		return storetest.JobClaimEndWorld{
			Claims:  s,
			Jobs:    s.Jobs(),
			Durable: claimEndOps{Store: s.DurableOperationsPort(), jobDomain: &jobDomain{s: s}},
			Fence:   fence,
			Unit:    unit,
		}
	})
}

// claimEndOps lets the conformance test expire a lease without a sleep.
type claimEndOps struct {
	durable.Store
	*jobDomain
}
