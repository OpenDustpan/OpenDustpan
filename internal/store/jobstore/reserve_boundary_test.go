package jobstore_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/secret/secrettest"
)

// errOpened is the answer of closedRunner.
var errOpened = errors.New("the store opened a transaction")

// closedRunner is a jobstore.Runner that fails the test for each transaction.
type closedRunner struct {
	t *testing.T
}

// Write implements jobstore.Runner.
func (r closedRunner) Write(context.Context, namespace.Fence, func(jobstore.Tx) error) error {
	r.t.Error("the store opened a write transaction")

	return errOpened
}

// Read implements jobstore.Runner.
func (r closedRunner) Read(context.Context, func(jobstore.Tx) error) error {
	r.t.Error("the store opened a read transaction")

	return errOpened
}

// Logger implements jobstore.Runner: nil, so the store logs nothing.
func (closedRunner) Logger() *slog.Logger { return nil }

// TestReserveLogVersionRefusesAKeyBeforeTheTransaction sends a reserve with no item
// key, and with keys of other items. The store refuses each one before it opens a
// transaction.
func TestReserveLogVersionRefusesAKeyBeforeTheTransaction(t *testing.T) {
	t.Parallel()

	const next = job.LogVersionIDPrefix + "next"

	unit := history.Unit{Namespace: "acme", Tool: "opentofu", ID: "unt-1"}

	keyOf := func(item history.ItemRef) secret.PreparedItemKey {
		ref, err := item.KeyRef()
		if err != nil {
			t.Fatalf("key ref: %v", err)
		}

		return secrettest.PreparedKey(t, ref)
	}

	var none secret.PreparedItemKey

	for name, key := range map[string]secret.PreparedItemKey{
		"no key":                       none,
		"the key of another version":   keyOf(job.LogItem(unit, job.LogVersionIDPrefix+"other")),
		"the key of a plan of that ID": keyOf(job.PlanItem(unit, next)),
	} {
		store := jobstore.New(closedRunner{t: t}, idempotency.JobStartRetention())

		_, err := store.ReserveLogVersion(t.Context(), job.LogVersionReserve{
			Namespace: "acme", Fence: namespace.Fence{Namespace: "acme", FailoverVersion: 1}, Job: "job-1",
			From: job.LogVersionIDPrefix + "old", ID: next, Key: key,
		})
		if !errors.Is(err, job.ErrInvalid) || !errors.Is(err, secret.ErrInvalidItemRef) {
			t.Errorf("reserve with %s = %v, want ErrInvalid and ErrInvalidItemRef", name, err)
		}
	}
}
