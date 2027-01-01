package writebacksvc_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/job"
)

// errUnknown is an error of a Git host adapter that the port does not name.
var errUnknown = errors.New("an error of another kind")

// TestDeliverCanceledPushMadeNoCommit cancels a push whose each call has a clear refusal.
func TestDeliverCanceledPushMadeNoCommit(t *testing.T) {
	t.Parallel()

	for name, refusal := range map[string]error{
		"a branch rule": forge.ErrRefused, "a conflict": forge.ErrConflict, "no branch": forge.ErrNotFound,
		"a request that is not valid": forge.ErrInvalid, "no credential": forge.ErrAuth,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newPush(t)
			w.fail["Commit"] = []error{refusal}
			w.after["Commit"] = func() { w.cancel = true }
			w.mustEndWithoutPush(job.NoPushRefused)

			if w.count("Commit") != 1 || w.count("FindCommit") != 1 {
				t.Errorf("calls = %v, want one Commit and one search after it", w.calls)
			}

			if w.calls[len(w.calls)-1] != "Head" {
				t.Errorf("calls = %v, want a read of the branch after the search", w.calls)
			}
		})
	}
}

// TestDeliverRefusedPushSaysNoCommit gives no cancel. The job fails with the refusal and has
// the record too.
func TestDeliverRefusedPushSaysNoCommit(t *testing.T) {
	t.Parallel()

	w := newPush(t)
	w.fail["Commit"] = []error{forge.ErrRefused}
	w.mustFail("refused the write")

	if w.noPush != job.NoPushRefused {
		t.Errorf("no push = %q, want %q", w.noPush, job.NoPushRefused)
	}
}

// TestDeliverDoesNotClaimNoPush holds each case in which the run cannot know that no commit
// exists. A false record would hide a change on the branch of a person.
func TestDeliverDoesNotClaimNoPush(t *testing.T) {
	t.Parallel()

	for name, prepare := range map[string]func(w *delivery){
		"the answer of the call was lost, and each search finds nothing": func(w *delivery) {
			w.fail["Commit"] = down(1)
		},
		"the call gave an error that is not known": func(w *delivery) {
			w.fail["Commit"] = []error{errUnknown}
		},
		"the call gave a refusal and no answer": func(w *delivery) {
			w.fail["Commit"] = []error{errors.Join(forge.ErrRefused, forge.Unavailable(0, "down"))}
		},
		"the search after the refusal failed": func(w *delivery) {
			w.fail["Commit"], w.fail["FindCommit"] = []error{forge.ErrRefused}, []error{forge.ErrAuth, errUnknown}
		},
		"the search after the refusal was cut short": func(w *delivery) {
			w.fail["Commit"], w.fail["FindCommit"] = []error{forge.ErrRefused}, down(5)
		},
		"the connection can no longer see the branch": func(w *delivery) {
			w.fail["Commit"] = []error{forge.ErrRefused}
			w.after["FindCommit"] = func() { w.fail["Head"] = []error{forge.ErrNotFound} }
		},
		"the read of the branch gets no answer": func(w *delivery) {
			w.fail["Commit"] = []error{forge.ErrRefused}
			w.after["FindCommit"] = func() { w.fail["Head"] = down(5) }
		},
		"the read of the branch panics": func(w *delivery) {
			w.fail["Commit"] = []error{forge.ErrRefused}
			w.after["FindCommit"] = func() { w.after["Head"] = func() { panic(canary) } }
		},
		"an earlier claim began the push": func(w *delivery) {
			w.job.Intent = &job.DeliveryIntent{Branch: mainRef, Changes: digest}
			w.fail["Commit"] = []error{forge.ErrRefused}
		},
		"the job opens a review request": func(w *delivery) {
			w.job.Spec.Delivery = job.DeliveryReviewRequest
			w.fail["Commit"] = []error{forge.ErrRefused}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newPush(t)
			prepare(w)
			w.after["Commit"] = func() { w.cancel = true }

			if err := w.runOnce(); err != nil || w.count("Commit") != 1 || w.noPush != "" || w.released != 1 {
				t.Fatalf("RunOnce = %v, no push = %q, released = %d, calls = %v; want a plain release", err, w.noPush,
					w.released, w.calls)
			}
		})
	}
}

// TestDeliverRefusalAfterALostAnswer gives a lost answer and then a clear refusal. The first
// call can still make the commit.
func TestDeliverRefusalAfterALostAnswer(t *testing.T) {
	t.Parallel()

	w := newPush(t)
	w.fail["Commit"] = append(down(1), forge.ErrRefused)
	w.mustFail(unknownPush)

	if w.noPush != "" {
		t.Errorf("no push = %q, want no such record", w.noPush)
	}
}

// TestDeliverLostClaimAfterSearch loses the claim just before the branch read.
func TestDeliverLostClaimAfterSearch(t *testing.T) {
	t.Parallel()

	w := newPush(t)
	w.fail["Commit"] = []error{forge.ErrRefused}
	w.after["FindCommit"] = func() { w.leaseLost = true }

	if err := w.runOnce(); !errors.Is(err, job.ErrClaimLost) || w.outcome != nil || w.released != 0 ||
		w.noPush != "" || len(w.entries) != 0 {
		t.Errorf("RunOnce = %v, outcome = %+v, released = %d, no push = %q, entries = %d, calls = %v",
			err, w.outcome, w.released, w.noPush, len(w.entries), w.calls)
	}
}
