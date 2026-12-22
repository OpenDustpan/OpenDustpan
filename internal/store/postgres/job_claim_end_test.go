package postgres_test

import (
	"os"
	"testing"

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
			Claims: s, Jobs: s.Jobs(), Durable: s.DurableOperationsPort(), Fence: fence, Unit: unit,
		}
	})
}
