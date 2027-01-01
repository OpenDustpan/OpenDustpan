package jobstore_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

type destroyWindowTx struct {
	kindTx

	window time.Duration
	delay  time.Duration
	err    error
}

func (tx *destroyWindowTx) FreshWindow(context.Context) (time.Duration, error) {
	tx.now = tx.now.Add(tx.delay)
	return tx.window, tx.err
}

func TestDestroyWindowAtSignature(t *testing.T) {
	t.Parallel()
	const minute = time.Minute
	for _, tc := range []struct {
		name               string
		window, age, delay time.Duration
		readErr, want      error
	}{
		{"inclusive edge", minute, minute, 0, nil, nil},
		{"expired", minute, minute + time.Millisecond, 0, nil, job.ErrAuthStale},
		{"expires during read", minute, minute, time.Millisecond, nil, job.ErrAuthStale},
		{"zero cannot reuse a session step", 0, 0, 0, nil, job.ErrAuthStale},
		{"invalid policy", minute - time.Second, 0, 0, nil, job.ErrAuthStale},
		{"read failure", minute, 0, 0, context.Canceled, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			now := time.UnixMilli(testClockMs).UTC()
			j := testJob(testUnit(t), now)
			j.State, j.Spec.Operation = job.StateAwaitingApproval, job.OperationDestroy
			fake := newFakeTx(now)
			fake.put(t, &j)
			settings := settingTx{fakeTx: fake, settings: nil, err: nil}
			base := kindTx{
				settingTx:  settings,
				principals: map[string]identity.Kind{"ada": identity.KindPerson},
			}
			tx := &destroyWindowTx{kindTx: base, window: tc.window, delay: tc.delay, err: tc.readErr}
			s := jobstore.New(changingRunner{tx: tx, beforeWrite: func() {}}, idempotency.JobStartRetention())
			c := changeOf(j.ID, j.Version, job.EventApproved)
			var ap job.Approval
			ap.Gate, ap.Subject, ap.Verdict = job.GateApproval, "ada", job.VerdictApprove
			ap.At, ap.Auth, ap.AuthAt, ap.Credential = now, job.ConfirmAuthMFA, now.Add(
				-tc.age,
			), identity.CredentialSession
			c.Approval = &ap
			_, err := s.Apply(t.Context(), c, testFence(), nil)
			if !errors.Is(err, tc.want) {
				t.Fatalf("Apply = %v, want %v", err, tc.want)
			}
			got := readJob(t, s, j.ID)
			if tc.want != nil && (got.Version != j.Version || len(got.Phases[0].Approvals) != 0) {
				t.Fatal("refusal changed the job")
			}
		})
	}
}
