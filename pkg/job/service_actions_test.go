package job_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// cancelRig returns a rig whose authorizer lets every subject read and cancel
// on the unit. Tests that need a denial remove the entry or make the
// authorizer fail.
func cancelRig(t *testing.T) *rig {
	t.Helper()

	return newRig(t, func(_ *job.ServiceConfig, r *rig) {
		for _, action := range []identity.Action{job.ActionJobRead, job.ActionJobCancel} {
			r.authz.allow[string(action)+" "+r.unit.String()] = true
		}
	})
}

func TestServiceActionsCancelRecordsTheEvent(t *testing.T) {
	t.Parallel()

	for _, state := range []job.State{
		job.StateQueued, job.StateAwaitingApproval, job.StateDispatched, job.StateRunning, job.StateAwaitingState,
	} {
		t.Run(string(state), func(t *testing.T) {
			t.Parallel()

			r := cancelRig(t)
			seeded := r.seed(func(j *job.Job) { j.State = state })

			_, err := r.svc.Cancel(t.Context(), actorOf("carol"), approveID, "wrong unit")
			if err != nil {
				t.Fatalf("Cancel = %v", err)
			}

			checkCancelChange(t, r, seeded.Version)
			checkCancelEntry(t, r)
		})
	}
}

func checkCancelChange(t *testing.T, r *rig, version int64) {
	t.Helper()

	if len(r.store.applies) != 1 || len(r.store.applyEntries) != 1 || len(r.store.applyEntries[0]) != 1 {
		t.Fatalf("applies = %d, entries = %v, want one change with one entry", len(r.store.applies),
			r.store.applyEntries)
	}

	c := r.store.applies[0]
	wrong := c.Event != job.EventCancel || c.Job != approveID || c.Version != version
	if wrong || !strings.HasPrefix(c.Reason, "canceled by carol at 20") ||
		!strings.HasSuffix(c.Reason, "Z: wrong unit") {
		t.Errorf(
			"change = %s of %s at %d with reason %q, want %s of %s at %d with the person, the time and the reason",
			c.Event, c.Job, c.Version, c.Reason, job.EventCancel, approveID, version,
		)
	}
}

func checkCancelEntry(t *testing.T, r *rig) {
	t.Helper()

	e := r.store.applyEntries[0][0]
	if e.Action != string(job.ActionJobCancel) || e.Subject != "carol" || e.Reason != "wrong unit" ||
		e.Outcome != audit.OutcomeSuccess || e.Object != r.unit.String() {
		t.Errorf("entry = %+v, want %s by carol on the unit with the reason", e, job.ActionJobCancel)
	}
}

// cancelTellsCase is one case of TestServiceActionsCancelTellsOfAPush.
type cancelTellsCase struct {
	state    job.State
	delivery job.Delivery
	begun    bool
	step     string
	recorded bool
	reason   string
	want     string
}

// TestServiceActionsCancelTellsOfAPush cancels a write-back that waits for its
// next claim after its delivery began. The reason names what to search for, also
// when the reason of the caller is long. The audit entry keeps the reason of the caller.
func TestServiceActionsCancelTellsOfAPush(t *testing.T) {
	t.Parallel()

	const branch = "dustpan/write-back/1"

	long := strings.Repeat("x", audit.MaxReasonLen)
	trailer := job.TrailerJob + ": " + string(approveID)

	for _, tc := range []cancelTellsCase{
		{job.StateDispatched, job.DeliveryDirectPush, true, job.WriteBackStepCommit, false, "wrong unit", trailer},
		{job.StateDispatched, job.DeliveryDirectPush, true, job.WriteBackStepCommit, false, long, trailer},
		{job.StateDispatched, job.DeliveryReviewRequest, true, job.WriteBackStepReview, false, "wrong unit", branch},
		{
			job.StateDispatched, job.DeliveryReviewRequest, true, job.WriteBackStepReview, true, "wrong unit",
			"recorded its review request",
		},
		{job.StateDispatched, job.DeliveryDirectPush, false, "other", false, "wrong unit", ""},
		{job.StateDispatched, job.DeliveryReviewRequest, true, job.WriteBackStepCommit, false, "wrong unit", ""},
		// The executor of a running phase tells the result when it ends.
		{job.StateRunning, job.DeliveryDirectPush, true, job.WriteBackStepCommit, false, "wrong unit", ""},
	} {
		runCancelTellsCase(t, tc, branch)
	}
}

// runCancelTellsCase cancels the write-back of tc and checks the reason of the change.
func runCancelTellsCase(t *testing.T, tc cancelTellsCase, branch string) {
	t.Helper()

	r := cancelRig(t)
	r.seed(func(j *job.Job) {
		j.State, j.Spec.Delivery = tc.state, tc.delivery
		j.Phases = []job.Phase{phaseOf(job.PhaseDeliver, 1, []job.StepRecord{begun(tc.step, 1)})}
		if tc.begun {
			j.Intent = &job.DeliveryIntent{Branch: branch, Changes: "sha256:1"}
		}

		if tc.recorded {
			d := goodDelivery()
			d.Delivery, d.ReviewRequest = tc.delivery, "7"
			j.Delivery = &d
		}
	})

	if _, err := r.svc.Cancel(t.Context(), actorOf("carol"), approveID, tc.reason); err != nil {
		t.Fatalf("Cancel = %v", err)
	}

	reason := r.store.applies[0].Reason
	if tells := strings.Contains(reason, "It is not known"); tells != (tc.want != "") ||
		!strings.Contains(reason, tc.want) || !strings.Contains(reason, "canceled by carol at ") {
		t.Errorf("%s %s: reason = %q, want %q and the person", tc.state, tc.delivery, reason, tc.want)
	}

	if err := audit.ValidateReason(reason); err != nil {
		t.Errorf("%s %s: the reason is not valid: %v", tc.state, tc.delivery, err)
	}

	if e := r.store.applyEntries[0][0]; e.Reason != tc.reason {
		t.Errorf("%s %s: the entry has the reason %q, want the one of the caller", tc.state, tc.delivery, e.Reason)
	}
}

func TestServiceActionsCancelOfCancelingChangesNothing(t *testing.T) {
	t.Parallel()

	r := cancelRig(t)
	r.seed(func(j *job.Job) { j.State = job.StateCanceling })

	got, err := r.svc.Cancel(t.Context(), actorOf("carol"), approveID, "")
	if err != nil {
		t.Fatalf("Cancel = %v", err)
	}

	if got.State != job.StateCanceling || len(r.store.applies) != 0 {
		t.Errorf("state = %s with %d changes, want canceling and no change", got.State, len(r.store.applies))
	}
}

// TestServiceActionsCancelRefuses holds the hostile cases: each guard of
// Cancel refuses and writes nothing.
func TestServiceActionsCancelRefuses(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		mod    func(*job.Job)
		prep   func(*rig)
		id     job.ID
		actor  job.Actor
		reason string
		want   error
	}{
		{"unknown job", nil, nil, "job-missing", actorOf("carol"), "", job.ErrNotFound},
		{"id with no job prefix", nil, nil, "x-1", actorOf("carol"), "", job.ErrNotFound},
		{
			"no read action", nil,
			func(r *rig) { delete(r.authz.allow, string(job.ActionJobRead)+" "+r.unit.String()) },
			approveID, actorOf("carol"), "", job.ErrNotFound,
		},
		{
			"read but no cancel action", nil,
			func(r *rig) { delete(r.authz.allow, string(job.ActionJobCancel)+" "+r.unit.String()) },
			approveID, actorOf("carol"), "", identity.ErrDenied,
		},
		{
			"the authorizer fails on cancel", nil,
			func(r *rig) { r.authz.fail[string(job.ActionJobCancel)+" "+r.unit.String()] = errNoRights },
			approveID, actorOf("carol"), "", identity.ErrDenied,
		},
		{
			"the authorizer fails on read", nil,
			func(r *rig) { r.authz.fail[string(job.ActionJobRead)+" "+r.unit.String()] = errNoRights },
			approveID, actorOf("carol"), "", errNoRights,
		},
		{
			"job that ended", func(j *job.Job) { j.State = job.StateSucceeded }, nil, approveID, actorOf("carol"), "",
			job.ErrFinished,
		},
		{
			"job already canceled", func(j *job.Job) { j.State = job.StateCanceled }, nil, approveID,
			actorOf("carol"), "", job.ErrFinished,
		},
		{
			"change already in git", func(j *job.Job) {
				j.State = job.StateAwaitingState
				j.Delivery = delivery(job.DeliveryDirectPush, time.Time{})
			}, nil, approveID, actorOf("carol"), "", job.ErrDelivered,
		},
		{"hidden character in the reason", nil, nil, approveID, actorOf("carol"), bidiOverride(), job.ErrInvalid},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := cancelRig(t)
			r.seed(tc.mod)

			if tc.prep != nil {
				tc.prep(r)
			}

			_, err := r.svc.Cancel(t.Context(), tc.actor, tc.id, tc.reason)
			if !errors.Is(err, tc.want) {
				t.Fatalf("Cancel = %v, want %v", err, tc.want)
			}

			if len(r.store.applies) != 0 {
				t.Errorf("a refused cancel wrote %d changes", len(r.store.applies))
			}
		})
	}
}

func TestServiceActionsCancelFailsClosedOnAStoreFault(t *testing.T) {
	t.Parallel()

	r := cancelRig(t)
	r.seed(nil)
	r.store.applyErr = errDriver

	_, err := r.svc.Cancel(t.Context(), actorOf("carol"), approveID, "")
	if !errors.Is(err, errDriver) {
		t.Fatalf("Cancel = %v, want the store fault", err)
	}
}

func TestServiceActionsCancelRetriesConflict(t *testing.T) {
	t.Parallel()

	r := cancelRig(t)
	seeded := r.seed(nil)
	r.store.conflicts = 1

	_, err := r.svc.Cancel(t.Context(), actorOf("carol"), approveID, "wrong unit")
	if err != nil {
		t.Fatal(err)
	}

	checkCancelChange(t, r, seeded.Version+1)
	checkCancelEntry(t, r)
}

func TestServiceActionsCancelBoundsConflicts(t *testing.T) {
	t.Parallel()

	r := cancelRig(t)
	r.seed(nil)
	r.store.conflicts = 6

	_, err := r.svc.Cancel(t.Context(), actorOf("carol"), approveID, "wrong unit")
	if !errors.Is(err, job.ErrConflict) || r.store.conflicts != 1 || len(r.store.applyEntries) != 0 {
		t.Fatalf("Cancel = %v, conflicts left = %d, entries = %v, want conflict after five tries and no entry",
			err, r.store.conflicts, r.store.applyEntries)
	}
}

func TestServiceActionsCancelNeedsTheFence(t *testing.T) {
	t.Parallel()

	r := newRig(t, func(cfg *job.ServiceConfig, r *rig) {
		cfg.Fences = svcFences{err: errDriver}

		for _, action := range []identity.Action{job.ActionJobRead, job.ActionJobCancel} {
			r.authz.allow[string(action)+" "+r.unit.String()] = true
		}
	})
	r.seed(nil)

	_, err := r.svc.Cancel(t.Context(), actorOf("carol"), approveID, "")
	if !errors.Is(err, errDriver) || len(r.store.applies) != 0 {
		t.Fatalf("Cancel = %v with %d changes, want the fence error and no change", err, len(r.store.applies))
	}
}

// reviewReader is the Git host of a cancel.
type reviewReader struct {
	make  func(j *job.Job) job.Change // nil for an open review request
	err   error
	calls int
}

func (r *reviewReader) read(ctx context.Context, j *job.Job) (job.Change, bool, error) {
	r.calls++

	var none job.Change

	if _, ok := ctx.Deadline(); !ok || r.err != nil || r.make == nil {
		return none, false, r.err
	}

	return r.make(j), true, nil
}

// reviewCancel is a cancel of a job, and what it stores.
type reviewCancel struct {
	name    string
	reader  reviewReader
	waits   bool
	want    job.Event
	reason  string
	err     error
	outcome audit.Outcome
	unread  bool // the audit entry says that the server could not read the review request
}

func (tc reviewCancel) run(t *testing.T, conflicts int) {
	t.Helper()

	r := newRig(t, func(cfg *job.ServiceConfig, r *rig) {
		cfg.Reviews = tc.reader.read

		for _, action := range []identity.Action{job.ActionJobRead, job.ActionJobCancel} {
			r.authz.allow[string(action)+" "+r.unit.String()] = true
		}
	})
	r.store.conflicts = conflicts
	r.seed(func(j *job.Job) {
		j.State = job.StateDispatched
		if tc.waits {
			j.State, j.Delivery = job.StateAwaitingState, delivery(job.DeliveryReviewRequest, time.Time{})
		}
	})

	_, err := r.svc.Cancel(t.Context(), actorOf("carol"), approveID, "wrong unit")
	wantReads := 0
	if tc.waits {
		wantReads = conflicts + 1
	}

	if !errors.Is(err, tc.err) || len(r.store.applies) != 1 || tc.reader.calls != wantReads {
		t.Fatalf(
			"Cancel = %v with %d changes and %d reads; want %v, one change and %d reads",
			err,
			len(r.store.applies),
			tc.reader.calls,
			tc.err,
			wantReads,
		)
	}

	tc.check(t, r)
}

func (tc reviewCancel) check(t *testing.T, r *rig) {
	t.Helper()

	got := r.store.applies[0]
	if got.Event != tc.want || got.Reason != tc.reason ||
		got.MergedAt.IsZero() != (tc.want != job.EventMerged) {
		t.Errorf("change = %s, reason %q, merged at %s; want %s, %q", got.Event, got.Reason,
			got.MergedAt, tc.want, tc.reason)
	}

	e := r.store.applyEntries[0][0]
	if unread := e.Changes[len(e.Changes)-1].Key == "reviewRequest"; unread != tc.unread {
		t.Errorf("the audit entry says that the review request was not read: %t, want %t", unread, tc.unread)
	}

	if e.Outcome != tc.outcome || e.Reason != "wrong unit" || e.Changes[1].New != string(tc.want) {
		t.Errorf(
			"audit entry = %s, %q, %+v; want %s with the reason of the caller",
			e.Outcome,
			e.Reason,
			e.Changes,
			tc.outcome,
		)
	}
}

// canceledByCarol is the reason of a job that carol canceled at the time of the rig.
const canceledByCarol = "canceled by carol at 2026-10-21T12:00:00Z: wrong unit"

// TestServiceActionsCancelReadsTheReview cancels a job that waits for its review
// request. What a person did with the review request comes first, and a Git host that
// does not answer does not stop the cancel.
func TestServiceActionsCancelReadsTheReview(t *testing.T) {
	t.Parallel()

	at := time.Unix(100, 0).UTC()
	merge := func(j *job.Job) job.Change { return job.ReviewMerged(j, at) }
	with := func(change func(c *job.Change)) reviewReader {
		return reviewReader{make: func(j *job.Job) job.Change {
			c := merge(j)
			change(&c)

			return c
		}, err: nil, calls: 0}
	}
	reject := func(reason string) reviewReader {
		return reviewReader{
			make: func(j *job.Job) job.Change { return job.ReviewRejected(j, reason) }, err: nil, calls: 0,
		}
	}
	canceled := func(name string, r reviewReader) reviewCancel {
		return reviewCancel{name, r, true, job.EventCancel, canceledByCarol, nil, audit.OutcomeSuccess, r.make != nil}
	}

	tests := []reviewCancel{
		canceled("open", reviewReader{make: nil, err: nil, calls: 0}),
		canceled("no answer", reviewReader{make: merge, err: errDriver, calls: 0}),
		canceled("a merge with no time", with(func(c *job.Change) { c.MergedAt = time.Time{} })),
		canceled("a merge before the delivery", with(func(c *job.Change) { c.MergedAt = at.Add(-time.Hour) })),
		// The clock of the service is at 12:00 on this day.
		canceled("a merge after now", with(func(c *job.Change) {
			c.MergedAt = time.Date(2026, 10, 21, 13, 0, 0, 0, time.UTC)
		})),
		canceled("a merge in the year 10000", with(func(c *job.Change) {
			c.MergedAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
		})),
		canceled("a change of another job", with(func(c *job.Change) { c.Job = "job-other" })),
		canceled("a change of another version", with(func(c *job.Change) { c.Version++ })),
		canceled("a different event", with(func(c *job.Change) { c.Event = job.EventStateObserved })),
		canceled("a rejection with a merge time", with(func(c *job.Change) {
			c.Event, c.Reason = job.EventRejected, job.ReasonReviewClosed
		})),
		canceled("a reason that is not fixed", reject("text of the Git host")),
		{
			"merged",
			reviewReader{make: merge, err: nil, calls: 0},
			true, job.EventMerged, "", job.ErrDelivered,
			audit.OutcomeDenied, false,
		},
		{
			"closed", reject(job.ReasonReviewClosed), true, job.EventRejected, job.ReasonReviewClosed, nil,
			audit.OutcomeSuccess, false,
		},
		{
			"mismatched", reject(job.ReasonReviewMismatched), true, job.EventRejected, job.ReasonReviewMismatched, nil,
			audit.OutcomeSuccess, false,
		},
		{
			"no review request yet",
			reviewReader{make: merge, err: nil, calls: 0},
			false, job.EventCancel, canceledByCarol,
			nil, audit.OutcomeSuccess, false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.run(t, 0)
		})

		if tc.want != job.EventMerged && tc.want != job.EventRejected {
			continue
		}

		t.Run(tc.name+" after a conflict", func(t *testing.T) {
			t.Parallel()
			tc.run(t, 1)
		})
	}
}
