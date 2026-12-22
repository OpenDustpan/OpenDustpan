package sqlite_test

import (
	"context"
	"testing"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

func TestOperationRestart(t *testing.T) {
	t.Parallel()

	storetest.RunOperationRestart(t, func(t *testing.T) storetest.RestartWorld {
		t.Helper()

		s := open(t)
		fence, _ := stateWriteUnit(t, s)

		return storetest.RestartWorld{
			Durable:   s.DurableOperationsPort(),
			Subscribe: s.DurableOperations().SubscribeStarts,
			Restart: func(ctx context.Context, id durable.ID, held int64) error {
				return sqlite.JobWrite(
					ctx,
					s,
					fence,
					func(tx jobstore.Tx) error { return tx.RestartOperation(ctx, id, held) },
				)
			},
		}
	})
}
