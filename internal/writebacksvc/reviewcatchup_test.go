package writebacksvc_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/githostevent"
	"opendustpan.org/opendustpan/internal/writebacksvc"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
)

func (w *watched) reader() *writebacksvc.Reviews {
	w.t.Helper()

	r, err := writebacksvc.NewReviews(w.reviewsConfig())
	if err != nil {
		w.t.Fatal(err)
	}

	return r
}

// noWait returns jobs that need no read: one that delivered with a direct push and one
// with a recorded merge.
func (w *watched) noWait() []job.Job {
	pushed, done := w.job, w.job
	direct, recorded := *w.job.Delivery, *w.job.Delivery
	direct.Delivery, recorded.MergedAt = job.DeliveryDirectPush, w.now
	pushed.ID, pushed.Delivery = "job-8", &direct
	done.ID, done.Delivery = "job-9", &recorded

	return []job.Job{pushed, done}
}

// wantListed checks that each list asked for the waiting jobs of the namespace ns.
func (w *watched) wantListed(ns namespace.Name) {
	w.t.Helper()

	for i := range w.listed {
		if f := &w.listed[i]; f.Namespace != ns || len(f.States) != 1 || f.States[0] != job.StateAwaitingState {
			w.t.Errorf("filter = %+v, want the waiting jobs of the namespace %q", *f, ns)
		}
	}
}

// TestReviewEndedReadsTheHost gives the part an event. Only a job with this review
// request asks the Git host, and only the answer of the Git host changes it.
func TestReviewEndedReadsTheHost(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		url     string
		merged  bool
		applied int
		opened  bool
	}{
		"a merge":                       {"https://github.com/acme/infra/pull/7", true, 1, true},
		"an event for an open request":  {"https://github.com/acme/infra/pull/7", false, 0, true},
		"a repository with a new name":  {"https://github.com/acme/old-name/pull/7", true, 1, true},
		"a different review request":    {"https://github.com/acme/infra/pull/8", true, 0, false},
		"a number that ends with the 7": {"https://github.com/acme/infra/pull/17", true, 0, false},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newWatched(t)
			w.job.Delivery.ReviewRequest = tc.url
			w.others = w.noWait()

			if tc.merged {
				w.merge(heldText)
			}

			err := w.reader().ReviewEnded(t.Context(), githostevent.ReviewEnd{
				Namespace: "acme", RepoID: "44", Repo: "acme/infra", ReviewID: "7",
			})
			if err != nil || len(w.applied) != tc.applied || w.opened != tc.opened {
				t.Errorf("ReviewEnded = %v with %d changes, opened %t; want %d and %t", err, len(w.applied), w.opened,
					tc.applied, tc.opened)
			}

			w.wantListed("acme")
		})
	}
}

// TestReviewEndedReturnsTheError proves that the operation tries again after a failure.
func TestReviewEndedReturnsTheError(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(w *watched){
		"the list": func(w *watched) { w.listErr = errStore },
		"the read": func(w *watched) { w.openErr = errStore },
	} {
		w := newWatched(t)
		w.job.Delivery.ReviewRequest = "https://github.com/acme/infra/pull/7"
		change(w)

		err := w.reader().ReviewEnded(t.Context(), githostevent.ReviewEnd{
			Namespace: "acme", RepoID: "44", Repo: "acme/infra", ReviewID: "7",
		})
		if !errors.Is(err, errStore) {
			t.Errorf("%s: ReviewEnded = %v, want the error", name, err)
		}
	}
}

// starts records the operations that the catch-up starts.
type starts struct {
	got []durable.StartRequest
	err error
}

func (s *starts) Start(_ context.Context, req durable.StartRequest) (durable.Operation, bool, error) {
	s.got = append(s.got, req)

	var op durable.Operation

	return op, true, s.err
}

// TestReviewCatchUp starts one read for the one job that waits, in each namespace.
func TestReviewCatchUp(t *testing.T) {
	t.Parallel()

	w := newWatched(t)
	w.others = w.noWait()

	var s starts

	if err := w.reader().CatchUp(t.Context(), &s); err != nil {
		t.Fatalf("CatchUp = %v", err)
	}

	if len(s.got) != 1 || s.got[0].Kind != job.KindReviewWatch || w.opened {
		t.Fatalf("operations = %+v, opened %t, want one watch and no call", s.got, w.opened)
	}

	w.wantListed("")

	if err := s.got[0].Validate(); err != nil {
		t.Errorf("the start request is not valid: %v", err)
	}

	// The watch takes the key, and it reads the review request.
	w.merge(heldText)

	if err := w.watch(s.got[0].Key); err != nil || len(w.applied) != 1 {
		t.Errorf("watch = %v with %d changes, want one", err, len(w.applied))
	}
}

func TestReviewCatchUpFails(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		change func(w *watched, s *starts)
		want   error
	}{
		"maintenance": {
			func(w *watched, _ *starts) { w.readyErr = maintenance.ErrInMaintenance },
			maintenance.ErrInMaintenance,
		},
		"the list":  {func(w *watched, _ *starts) { w.listErr = errStore }, errStore},
		"the start": {func(_ *watched, s *starts) { s.err = errStore }, errStore},
	} {
		w := newWatched(t)

		var s starts

		tc.change(w, &s)

		if err := w.reader().CatchUp(t.Context(), &s); !errors.Is(err, tc.want) {
			t.Errorf("%s: CatchUp = %v, want %v", name, err, tc.want)
		}
	}
}
