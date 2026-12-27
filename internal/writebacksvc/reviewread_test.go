package writebacksvc_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/writebacksvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
)

const watcher = "housekeeping:job-reconcile"

// watched is a job that waits for its review request, with its Git host and store.
type watched struct {
	*delivery

	authz  error
	opened bool // the watch opened the connection
	// sleep is the wait of the loops. Nil takes a timer.
	sleep    func(ctx context.Context, d time.Duration) error
	openErr  error
	storeErr error
	auditErr error
	listErr  error
	others   []job.Job // more jobs of the list
	listed   []job.Filter
	applied  []job.Change
	written  []audit.Entry
	verdicts []job.VerificationResult
	// contained are the commits that the commit of the state contains.
	contained []string
}

func newWatched(t *testing.T) *watched {
	t.Helper()

	d := newDelivery(t)
	d.job.State = job.StateAwaitingState
	d.job.Intent = &job.DeliveryIntent{Branch: jobBranch, Changes: digest}

	var got job.DeliveryResult

	got.Delivery, got.Commit, got.Branch = job.DeliveryReviewRequest, made, jobBranch
	got.DeliveredAt = d.now
	d.job.Delivery = &got
	d.open(jobBranch, mainRef)

	return &watched{
		sleep:     nil,
		delivery:  d,
		authz:     nil,
		opened:    false,
		openErr:   nil,
		storeErr:  nil,
		auditErr:  nil,
		listErr:   nil,
		others:    nil,
		listed:    nil,
		applied:   nil,
		written:   nil,
		verdicts:  nil,
		contained: nil,
	}
}

// merge merges the review request as a commit whose file has the content text.
func (w *watched) merge(text string) {
	r := &w.reviews[0]
	r.State, r.MergeCommit, r.MergedAt = forge.ReviewMerged, merged, w.now
	w.files[merged] = map[string]string{file: text}
}

type watchedStore struct {
	identity.Authorizer

	w *watched
}

func (s watchedStore) Get(context.Context, job.ID) (job.Job, error) { return s.w.job, s.w.storeErr }

func (s watchedStore) List(_ context.Context, f job.Filter) (job.Page, error) {
	s.w.listed = append(s.w.listed, f)

	var page job.Page

	// The first page has the other jobs, and the second one has the job.
	if f.After == "" {
		page.Jobs, page.After = s.w.others, "job-0"

		return page, nil
	}

	page.Jobs = []job.Job{s.w.job}

	return page, s.w.listErr
}

func (s watchedStore) Apply(
	_ context.Context, c job.Change, _ namespace.Fence, e []audit.Entry,
) (job.Job, error) {
	s.w.applied, s.w.written = append(s.w.applied, c), append(s.w.written, e...)

	return s.w.job, nil
}

func (s watchedStore) SetVerification(
	_ context.Context, id job.ID, r job.VerificationResult, fence namespace.Fence, e []audit.Entry,
) error {
	if fence.Namespace != "acme" || fence.FailoverVersion != failover {
		s.w.t.Errorf("SetVerification got the fence %+v", fence)
	}

	if id != s.w.job.ID || r.Validate() != nil {
		s.w.t.Errorf("SetVerification got %s, %+v: %v", id, r, r.Validate())
	}

	s.w.verdicts, s.w.written = append(s.w.verdicts, r), append(s.w.written, e...)

	return s.w.call("SetVerification")
}

// failover is the version in the fence of the namespace of the job.
const failover = 7

func (s watchedStore) GetNamespace(_ context.Context, ns namespace.Name) (namespace.Namespace, error) {
	var got namespace.Namespace

	got.Name, got.FailoverVersion = ns, failover

	return got, nil
}

func (s watchedStore) Authorize(
	_ context.Context, p identity.Principal, a identity.Action, obj identity.Object,
) error {
	if p.Subject != watcher || a != identity.ActionJobReconcile || obj != s.w.job.Spec.Unit {
		s.w.t.Errorf("Authorize got %s, %s, %s", p.Subject, a, obj)
	}

	return s.w.authz
}

func (s watchedStore) Append(_ context.Context, _ namespace.Fence, e audit.Entry) (audit.Entry, error) {
	s.w.written = append(s.w.written, e)

	return e, s.w.auditErr
}

func (w *watched) reviewsConfig() writebacksvc.ReviewsConfig {
	var p identity.Principal

	p.Subject = watcher
	s := watchedStore{Authorizer: nil, w: w}

	return writebacksvc.ReviewsConfig{
		Jobs:       s,
		Namespaces: s,
		Authorizer: s,
		Audit:      s,
		Principal:  p,
		OpenHost: func(ctx context.Context, e audit.Entry, ns namespace.Name, id string) (writebacksvc.ReviewHost, error) {
			w.opened = true

			if _, ok := ctx.Deadline(); !ok {
				w.t.Error("the read of the Git host has no deadline")
			}

			if ns != "acme" || id != "con-1" || e.Subject != watcher || e.Namespace != "acme" {
				w.t.Errorf("OpenHost got %s, %q, %+v", ns, id, e)
			}

			return reviewHost{host: host{w.delivery}, w: w}, w.openErr
		},
		Ready:  func(context.Context) error { return w.readyErr },
		Sleep:  w.sleep,
		Now:    func() time.Time { return w.now },
		Logger: slog.New(slog.DiscardHandler),
	}
}

// reviewHost is the fake Git host with the compare call.
type reviewHost struct {
	host

	w *watched
}

func (h reviewHost) Compare(_ context.Context, r, base, head string, limit int64) (forge.Comparison, error) {
	if r != repo || head != h.w.job.Closed.Commit || limit < 1 {
		h.w.t.Errorf("Compare got %q, %s, %s, %d", r, base, head, limit)
	}

	var got forge.Comparison

	got.BaseIsAncestor = slices.Contains(h.w.contained, base)

	return got, h.w.call("Compare")
}

// watch runs the operation job.review-watch.
func (w *watched) watch(key string) error {
	w.t.Helper()

	r, err := writebacksvc.NewReviews(w.reviewsConfig())
	if err != nil {
		w.t.Fatal(err)
	}

	var sc durable.StepContext

	sc.Operation.Key = key

	_, err = r.Kind().Steps[0].Run(w.t.Context(), sc)

	return err
}

// The ends of a review request in a case.
const (
	reviewOpen       = "open"
	reviewMerged     = "merged"
	reviewClosed     = "closed"
	reviewMismatched = "mismatched"
)

const watchKey = jobID + "/job.review-watch"

const (
	heldText   = `{"zone": "b", "size": "` + canary + `"}`
	mergedNone = `{"zone": "b", "size": "s"}`
)

// TestReviewResult gives the review request each end that a person can give it.
func TestReviewResult(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		change func(w *watched)
		want   string
	}{
		"open":   {func(*watched) {}, reviewOpen},
		"closed": {func(w *watched) { w.reviews[0].State = forge.ReviewClosed }, reviewClosed},
		"a merge, or a squash with other changes": {func(w *watched) { w.merge(heldText) }, reviewMerged},
		"a merge with no edit in it":              {func(w *watched) { w.merge(mergedNone) }, reviewMismatched},
		"a merge that deletes the file": {func(w *watched) {
			w.merge(heldText)
			w.files[merged] = map[string]string{"live/other.txt": ""}
		}, reviewMismatched},
		"a merge with a file that is not valid": {func(w *watched) { w.merge("{") }, reviewMismatched},
		"a merge into a different branch": {func(w *watched) {
			w.merge(heldText)
			w.reviews[0].Target = "release"
		}, reviewMismatched},
		"the merge of a person's own review request": {func(w *watched) {
			w.merge(heldText)
			w.person = true
		}, reviewMerged},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newWatched(t)
			tc.change(w)

			if err := w.watch(watchKey); err != nil {
				t.Fatalf("watch = %v", err)
			}

			w.wantResult(tc.want)
		})
	}
}

// wantResult checks the change of the job and its audit entry.
func (w *watched) wantResult(want string) {
	w.t.Helper()

	if want == reviewOpen {
		if len(w.applied) != 0 {
			w.t.Errorf("changes = %+v, want none", w.applied)
		}

		return
	}

	if len(w.applied) != 1 || len(w.written) != 1 {
		w.t.Fatalf("%d changes and %d entries, want one of each", len(w.applied), len(w.written))
	}

	w.checkChange(want)

	if e := w.written[0]; e.Subject != watcher || e.Reason == "" || e.JobID != jobID ||
		e.Action != string(identity.ActionJobReconcile) {
		w.t.Errorf("audit entry = %+v, want the watch with a reason", e)
	}
}

func (w *watched) checkChange(want string) {
	w.t.Helper()

	c := w.applied[0]
	event, reason := job.EventRejected, map[string]string{
		reviewClosed: job.ReasonReviewClosed, reviewMismatched: job.ReasonReviewMismatched,
	}[want]

	if want == reviewMerged {
		event = job.EventMerged
	}

	if c.Event != event || c.Reason != reason || c.MergedAt.Equal(w.now) != (want == reviewMerged) {
		w.t.Errorf("change = %s, %q, %s; want %s, %q", c.Event, c.Reason, c.MergedAt, event, reason)
	}
}

// TestReviewReadFails gives the watch each error and each hostile answer. Nothing
// changes the job, and the operation tries again.
func TestReviewReadFails(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		change func(w *watched)
		want   error
	}{
		"maintenance mode": {
			func(w *watched) { w.readyErr = maintenance.ErrInMaintenance },
			maintenance.ErrInMaintenance,
		},
		"the store":      {func(w *watched) { w.storeErr = errStore }, errStore},
		"no authorizer":  {func(w *watched) { w.authz = errStore }, errStore},
		"the connection": {func(w *watched) { w.openErr = forge.ErrAuth }, forge.ErrAuth},
		"the review request": {
			func(w *watched) { w.fail["FindReview"] = []error{forge.ErrAuth} },
			forge.ErrAuth,
		},
		"no review request": {func(w *watched) { w.reviews = nil }, forge.ErrNotFound},
		"the files of the merge": {
			func(w *watched) { w.merge(heldText); w.fail["ReadFile"] = []error{forge.ErrAuth} },
			forge.ErrAuth,
		},
		"a different branch": {
			func(w *watched) { w.answer(func(r *forge.Review) { r.Branch = "dustpan/job-2" }) },
			forge.ErrUnavailable,
		},
		"a review from a fork": {
			func(w *watched) { w.answer(func(r *forge.Review) { r.HeadRepoID = "2" }) },
			forge.ErrUnavailable,
		},
		"a state with no meaning": {func(w *watched) { w.reviews[0].State = "lost" }, forge.ErrUnavailable},
		"a merge with no time": {
			func(w *watched) { w.merge(heldText); w.reviews[0].MergedAt = time.Time{} },
			forge.ErrUnavailable,
		},
		"a merge before the delivery": {
			func(w *watched) { w.merge(heldText); w.reviews[0].MergedAt = w.now.Add(-time.Hour) },
			forge.ErrUnavailable,
		},
		"a merge after now": {
			func(w *watched) { w.merge(heldText); w.reviews[0].MergedAt = w.now.Add(time.Hour) },
			forge.ErrUnavailable,
		},
		"a merge with a bad commit": {
			func(w *watched) { w.merge(heldText); w.reviews[0].MergeCommit = "../x" },
			forge.ErrUnavailable,
		},
		"a job with no intent": {func(w *watched) { w.job.Intent = nil }, job.ErrInvalid},
		"edits that are not valid": {
			func(w *watched) { w.job.Spec.Edits[0].Path = "../secret.auto.tfvars.json" },
			job.ErrInvalid,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newWatched(t)
			tc.change(w)

			if err := w.watch(watchKey); !errors.Is(err, tc.want) || len(w.applied) != 0 {
				t.Errorf("watch = %v with the changes %+v; want %v and none", err, w.applied, tc.want)
			}
		})
	}
}

// TestReviewWatchDenied takes the permission of the watch. The watch calls no Git host
// and writes the denial to the audit log. It fails when the log takes no entry.
func TestReviewWatchDenied(t *testing.T) {
	t.Parallel()

	for _, want := range []error{nil, errStore} {
		w := newWatched(t)
		w.merge(heldText)
		w.authz, w.auditErr = identity.ErrDenied, want

		if err := w.watch(watchKey); !errors.Is(err, want) || w.opened || len(w.applied) != 0 {
			t.Errorf("watch = %v, opened %t, changes %+v; want %v and no call", err, w.opened, w.applied, want)
		}

		if len(w.written) != 1 || w.written[0].Outcome != audit.OutcomeDenied || w.written[0].JobID != jobID {
			t.Errorf("audit entries = %+v, want one denial of the job", w.written)
		}
	}
}

// TestReviewReadNeedsAWaitingJob reads for a job that delivered with a direct push. The
// reader does not trust that its caller checked the job.
func TestReviewReadNeedsAWaitingJob(t *testing.T) {
	t.Parallel()

	w := newWatched(t)
	w.merge(heldText)
	w.job.Delivery.Delivery = job.DeliveryDirectPush

	r, err := writebacksvc.NewReviews(w.reviewsConfig())
	if err != nil {
		t.Fatal(err)
	}

	if _, found, err := r.Read(t.Context(), &w.job); !errors.Is(err, job.ErrInvalid) || found || w.opened {
		t.Errorf("Read = %t, %v, opened %t; want ErrInvalid and no call", found, err, w.opened)
	}
}

// answer makes the Git host answer with a changed merged review request, whatever
// the request asks for.
func (w *watched) answer(change func(r *forge.Review)) {
	w.merge(heldText)

	bad := w.reviews[0]
	change(&bad)
	w.badFind = &bad
}

// TestReviewWatchSkips gives the watch a job that needs no read. Nothing calls the
// Git host.
func TestReviewWatchSkips(t *testing.T) {
	t.Parallel()

	tests := map[string]func(w *watched){
		"a job that ended": func(w *watched) { w.job.State = job.StateCanceled },
		"a recorded merge": func(w *watched) { w.job.Delivery.MergedAt = w.now },
		"a direct push":    func(w *watched) { w.job.Delivery.Delivery = job.DeliveryDirectPush },
		"no delivery":      func(w *watched) { w.job.Delivery = nil },
	}

	for name, change := range tests {
		w := newWatched(t)
		w.merge(heldText)
		change(w)

		if err := w.watch(watchKey); err != nil || len(w.calls) != 0 || len(w.applied) != 0 {
			t.Errorf("%s: watch = %v with the calls %v and the changes %+v; want none", name, err, w.calls, w.applied)
		}
	}

	for _, key := range []string{"", "/job.review-watch", jobID + "/job.verify"} {
		if err := newWatched(t).watch(key); !errors.Is(err, job.ErrInvalid) {
			t.Errorf("watch of the key %q = %v, want job.ErrInvalid", key, err)
		}
	}
}

func TestNewReviewsNeedsEachDependency(t *testing.T) {
	t.Parallel()

	tests := map[string]func(c *writebacksvc.ReviewsConfig){
		"jobs":       func(c *writebacksvc.ReviewsConfig) { c.Jobs = nil },
		"namespaces": func(c *writebacksvc.ReviewsConfig) { c.Namespaces = nil },
		"host":       func(c *writebacksvc.ReviewsConfig) { c.OpenHost = nil },
		"ready":      func(c *writebacksvc.ReviewsConfig) { c.Ready = nil },
		"principal":  func(c *writebacksvc.ReviewsConfig) { c.Principal.Subject = "" },
		"authorizer": func(c *writebacksvc.ReviewsConfig) { c.Authorizer = nil },
		"audit":      func(c *writebacksvc.ReviewsConfig) { c.Audit = nil },
		"logger":     func(c *writebacksvc.ReviewsConfig) { c.Logger = nil },
	}

	for name, change := range tests {
		c := newWatched(t).reviewsConfig()
		change(&c)

		if _, err := writebacksvc.NewReviews(c); !errors.Is(err, writebacksvc.ErrConfig) {
			t.Errorf("no %s: NewReviews = %v, want ErrConfig", name, err)
		}
	}
}
