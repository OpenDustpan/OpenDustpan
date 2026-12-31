package sqlite_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

func TestJobClaimEndConformance(t *testing.T) {
	t.Parallel()

	storetest.RunJobClaimEnd(t, func(t *testing.T) storetest.JobClaimEndWorld {
		t.Helper()

		s := open(t)
		fence, unit := stateWriteUnit(t, s)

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
