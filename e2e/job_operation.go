//go:build e2e

package e2e

import (
	"context"
	"testing"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// JobOperation reads the durable operation of a phase. For a binary server
// the read stops the server, so use it only after the runner has stopped.
func (e *Env) JobOperation(ctx context.Context, tb testing.TB, id string) durable.Operation {
	tb.Helper()
	var op durable.Operation
	e.withStore(ctx, tb, func(st namespace.Store) error {
		ports, ok := st.(interface{ DurableOperationsPort() durable.Store })
		if !ok {
			tb.Fatal("the store has no durable operations port")
		}
		var err error
		op, err = ports.DurableOperationsPort().Get(ctx, durable.ID(id))
		return err
	})
	return op
}
