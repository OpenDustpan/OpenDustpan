package writebacksvc_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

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
				Namespace: "acme", RepoID: "44", Repo: "acme/infra", ReviewID: "7", First: false,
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
			Namespace: "acme", RepoID: "44", Repo: "acme/infra", ReviewID: "7", First: false,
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
	// known makes each operation one that exists.
	known bool
}

func (s *starts) Start(_ context.Context, req durable.StartRequest) (durable.Operation, bool, error) {
	s.got = append(s.got, req)

	var op durable.Operation

	return op, !s.known, s.err
}

// TestReviewCatchUp starts one read for the one job that waits, in each namespace.
func TestReviewCatchUp(t *testing.T) {
	t.Parallel()

	w := newWatched(t)
	w.others = w.noWait()

	w.sleep = func(context.Context, time.Duration) error { return nil }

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

// waiting returns n more jobs that wait for their review request.
func (w *watched) waiting(n int) []job.Job {
	jobs := make([]job.Job, n)
	for i := range jobs {
		jobs[i] = w.job
		jobs[i].ID = job.ID("job-1" + strconv.Itoa(i))
	}

	return jobs
}

// errStopped ends a loop of a test.
var errStopped = errors.New("the test stops the loop")

// TestReviewCatchUpLeavesCalls starts at most five reads in one minute, so that many
// waiting jobs leave calls for the other work. A read that a different server started
// needs no wait.
func TestReviewCatchUpLeavesCalls(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		known bool
		waits int
	}{
		"new reads":              {false, 7},
		"reads of another start": {true, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newWatched(t)
			w.others = w.waiting(6)
			s := starts{got: nil, err: nil, known: tc.known}

			var waits []time.Duration

			w.sleep = func(_ context.Context, d time.Duration) error {
				waits = append(waits, d)

				// Each wait comes after one start.
				if len(waits) != len(s.got) {
					t.Errorf("wait %d after %d starts", len(waits), len(s.got))
				}

				return nil
			}

			if err := w.reader().CatchUp(t.Context(), &s); err != nil || len(s.got) != 7 || len(waits) != tc.waits {
				t.Fatalf(
					"CatchUp = %v with %d starts and %d waits, want 7 and %d",
					err,
					len(s.got),
					len(waits),
					tc.waits,
				)
			}

			if slices.ContainsFunc(waits, func(d time.Duration) bool { return d != 12*time.Second }) {
				t.Errorf("waits = %v, want 12 s for each one", waits)
			}
		})
	}
}

// TestReviewCatchUpStops ends the catch-up when the server stops.
func TestReviewCatchUpStops(t *testing.T) {
	t.Parallel()

	w := newWatched(t)
	w.others = w.waiting(2)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	var s starts

	if err := w.reader().CatchUp(ctx, &s); !errors.Is(err, context.Canceled) || len(s.got) != 1 {
		t.Errorf("CatchUp = %v with %d starts, want the end of the context after one", err, len(s.got))
	}
}

// TestReviewKeepUp tries again after a failure, and reads again after a time in which the
// server could not record events. It reads nothing while the server is healthy.
func TestReviewKeepUp(t *testing.T) {
	t.Parallel()

	w := newWatched(t)
	s := starts{got: nil, err: errStore, known: true}

	// Each look of the loop ends with a wait. The step after the look n checks the
	// number of starts so far and changes the world for the next look.
	looks := []struct {
		name   string
		starts int
		next   func()
	}{
		{"a start that fails", 1, func() { s.err = nil }},
		{"the next try", 2, func() {}},
		{"a healthy server", 2, func() { w.readyErr = maintenance.ErrInMaintenance }},
		{"the maintenance", 2, func() {}},
		{"more maintenance", 2, func() { w.readyErr = nil }},
		{"the end of the maintenance", 3, func() { w.readyErr = errStore }},
		{"a store that does not answer", 3, func() { w.readyErr = nil }},
		{"the store answers", 4, func() {}},
		{"a healthy server again", 4, func() {}},
	}
	look := 0

	w.sleep = func(_ context.Context, d time.Duration) error {
		if l := looks[look]; len(s.got) != l.starts || d != 30*time.Second {
			t.Errorf("%s: %d starts and a wait of %v, want %d and 30 s", l.name, len(s.got), d, l.starts)
		}

		looks[look].next()

		look++
		if look == len(looks) {
			return errStopped
		}

		return nil
	}

	w.reader().KeepUp(t.Context(), &s)

	if look != len(looks) {
		t.Errorf("the loop ended after %d looks, want %d", look, len(looks))
	}
}

// TestReviewKeepUpLogsEachCause writes one line for each cause, also for a failure at the
// start of the server.
func TestReviewKeepUpLogsEachCause(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer

	w := newWatched(t)
	w.readyErr = maintenance.ErrInMaintenance
	s := starts{got: nil, err: errStore, known: true}
	cfg := w.reviewsConfig()
	cfg.Logger = slog.New(slog.NewTextHandler(&out, nil))

	want := []int{1, 1, 2, 2, 2, 3}
	look := 0
	cfg.Sleep = func(context.Context, time.Duration) error {
		if got := strings.Count(out.String(), "level=WARN"); got != want[look] {
			t.Errorf("look %d: the log has %d lines, want %d: %s", look, got, want[look], out.String())
		}

		look++

		switch look {
		case 2: // The maintenance ends, and the catch-up fails.
			w.readyErr = nil
		case 4: // The catch-up ends well.
			s.err = nil
		case 5:
			w.readyErr = maintenance.ErrInMaintenance
		case len(want):
			return errStopped
		default:
		}

		return nil
	}

	r, err := writebacksvc.NewReviews(cfg)
	if err != nil {
		t.Fatal(err)
	}

	r.KeepUp(t.Context(), &s)

	if look != len(want) {
		t.Errorf("the loop ended after %d looks, want %d", look, len(want))
	}
}

// TestReviewCatchUpSeesMaintenance ends the catch-up when a maintenance begins between two
// reads, so that KeepUp reads all jobs again after it.
func TestReviewCatchUpSeesMaintenance(t *testing.T) {
	t.Parallel()

	w := newWatched(t)
	w.others = w.waiting(3)
	s := starts{got: nil, err: nil, known: false}
	w.sleep = func(context.Context, time.Duration) error {
		w.readyErr = maintenance.ErrInMaintenance

		return nil
	}

	err := w.reader().CatchUp(t.Context(), &s)
	if !errors.Is(err, maintenance.ErrInMaintenance) || len(s.got) != 1 {
		t.Errorf("CatchUp = %v after %d reads, want the maintenance after 1", err, len(s.got))
	}
}

// TestReviewEndedLimitsOtherRepositories sends events of a repository with a different
// name, as a person with no rights in the repository of the job can cause. Only some of
// them cost calls to the Git host. An event of the repository of the job still does.
func TestReviewEndedLimitsOtherRepositories(t *testing.T) {
	t.Parallel()

	w := newWatched(t)
	w.job.Delivery.ReviewRequest = "https://github.com/acme/infra/pull/7"
	r := w.reader()

	send := func(repo string) bool {
		t.Helper()

		w.opened = false
		end := githostevent.ReviewEnd{Namespace: "acme", RepoID: "44", Repo: repo, ReviewID: "7", First: false}

		// An event that causes no read returns an error, so that the operation tries it
		// again and a merge after a rename is not lost.
		if err := r.ReviewEnded(t.Context(), end); (err == nil) != w.opened {
			t.Errorf("ReviewEnded = %v, and it opened the host: %t", err, w.opened)
		}

		return w.opened
	}

	for i := range 7 {
		if got, want := send("acme/other"), i < 5; got != want {
			t.Errorf("event %d of a different repository opened the host: %t, want %t", i, got, want)
		}
	}

	if !send("Acme/Infra") {
		t.Error("an event of the repository of the job reads nothing")
	}

	w.now = w.now.Add(time.Minute)

	if !send("acme/other") {
		t.Error("an event reads nothing one minute later")
	}
}

// TestReviewEndedReadsAgain proves that the first run fails when the Git host does not
// know the end yet, and that a later run accepts the answer.
func TestReviewEndedReadsAgain(t *testing.T) {
	t.Parallel()

	for _, first := range []bool{true, false} {
		w := newWatched(t)
		w.job.Delivery.ReviewRequest = "https://github.com/acme/infra/pull/7"

		err := w.reader().ReviewEnded(t.Context(), githostevent.ReviewEnd{
			Namespace: "acme", RepoID: "44", Repo: "acme/infra", ReviewID: "7", First: first,
		})
		if (err != nil) != first {
			t.Errorf("first %t: ReviewEnded = %v", first, err)
		}
	}
}
