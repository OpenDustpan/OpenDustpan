package jobstore_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/job"
)

var errClassRead = errors.New("the classification cannot be read")

// classTx is a jobstore.Tx that answers the read of a classification, and that
// holds each claim live.
type classTx struct {
	settingTx

	err        error
	classified bool
}

func (f classTx) Classified(context.Context, string) (bool, error) { return f.classified, f.err }

func (classTx) CheckClaim(context.Context, durable.Claim) error { return nil }

// TestClaimReadsTheStarterInItsTransaction proves the layer of the store: the
// first claim of a phase whose starter has a classification, or whose starter
// cannot be read, changes nothing and writes no entry.
func TestClaimReadsTheStarterInItsTransaction(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		read, want error
		classified bool
	}{
		"classified": {classified: true, read: nil, want: job.ErrStarterClassified},
		"unread":     {classified: false, read: errClassRead, want: errClassRead},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			now := time.UnixMilli(testClockMs).UTC()

			j := testJob(testUnit(t), now)
			j.State, j.StartedByID = job.StateDispatched, "prn-ada"
			j.Phases = []job.Phase{testPhase(job.PhaseApply, "op-1")}

			fake := newFakeTx(now)
			fake.put(t, &j)

			tx := classTx{
				settingTx: settingTx{fakeTx: fake, settings: nil, err: nil}, classified: tc.classified, err: tc.read,
			}
			s := jobstore.New(changingRunner{tx: tx, beforeWrite: func() {}}, idempotency.JobStartRetention())

			c := changeOf(j.ID, j.Version, job.EventClaim)
			claim := testClaim()
			c.Claim, c.Executor = &claim, claim.Owner

			_, err := s.Apply(t.Context(), c, testFence(), nil)
			if !errors.Is(err, tc.want) || len(fake.audits) != 0 || fake.rows[j.ID].Version != j.Version {
				t.Fatalf("claim = %v, want %v and no write", err, tc.want)
			}
		})
	}
}
