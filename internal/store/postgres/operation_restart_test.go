package postgres_test

import (
	"context"
	"os"
	"testing"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

func TestOperationRestart(t *testing.T) {
	t.Parallel()

	if os.Getenv(envURL) == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	storetest.RunOperationRestart(t, func(t *testing.T) storetest.RestartWorld {
		t.Helper()

		s := openUnitStateStore(t)
		fence, _ := unitStateTofuUnit(t, s)

		return storetest.RestartWorld{
			Durable:   s.DurableOperationsPort(),
			Subscribe: s.DurableOperations().SubscribeStarts,
			Restart: func(ctx context.Context, id durable.ID, last int64) error {
				return postgres.JobWrite(
					ctx,
					s,
					fence,
					func(tx jobstore.Tx) error { return tx.RestartOperation(ctx, id, last) },
				)
			},
		}
	})
}
