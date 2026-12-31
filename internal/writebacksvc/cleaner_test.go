package writebacksvc_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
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

const (
	repo      = "acme/infra"
	mainRef   = "main"
	jobID     = "job-1"
	jobBranch = "dustpan/job-1"
	digest    = "sha256:c0ffee"
	base      = "1111111111111111111111111111111111111111"
	made      = "2222222222222222222222222222222222222222"
	pushed    = "3333333333333333333333333333333333333333"
	merged    = "4444444444444444444444444444444444444444"
	cleaner   = "housekeeping:write-back-cleanup"
	hostText  = "text of the Git host"
)

var errStore = errors.New("the store does not answer")

func ended() time.Time { return time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC) }

// world is the Git host, the job store and the authorizer of one test. A test
// runs one goroutine.
type world struct {
	t    *testing.T
	job  job.Job
	now  time.Time
	wait []time.Duration

	heads     map[string]string
	committed bool // the commit of the job is on its branch
	untrusted bool
	review    *forge.Review
	person    bool // a person opened the review request
	comments  []string
	deletes   []string
	calls     []string
	fail      map[string][]error // method to the errors of its next calls
	before    map[string]func()  // method to what happens before it
	since     time.Time
	delivery  forge.Delivery

	entries  []audit.Entry
	storeErr error
	authz    error
	openErr  error
	readyErr error
	auditErr error
	deadline bool // each call of the Git host had a deadline
}

// newWorld returns a world with a job that failed after its commit and its
// review request.
func newWorld(t *testing.T) *world {
	t.Helper()

	unit, err := identity.UnitObject("opentofu", "acme", "net")
	if err != nil {
		t.Fatal(err)
	}

	var j job.Job

	j.ID, j.State, j.StateChangedAt = jobID, job.StateFailed, ended()
	j.CreatedAt = ended().Add(-time.Hour)
	j.Spec.Unit, j.Spec.Executor, j.Spec.Delivery = unit.WithUnitID("unt-1"), job.ExecutorWriteBack,
		job.DeliveryReviewRequest
	j.Spec.Location.Connection, j.Spec.Location.Repository = "gh", repo
	j.Spec.Location.Ref, j.Spec.Location.Revision = mainRef, base

	var phase job.Phase

	phase.Kind, phase.Claims, phase.StartedAt = job.PhaseDeliver, 1, ended().Add(-time.Minute)
	j.Phases = []job.Phase{phase}
	j.Intent = &job.DeliveryIntent{Branch: jobBranch, Changes: digest}

	var w world

	w.t, w.job, w.now = t, j, ended().Add(time.Second)
	w.heads = map[string]string{mainRef: pushed, jobBranch: made}
	w.committed, w.review = true, newReview()
	w.fail, w.before = map[string][]error{}, map[string]func(){}

	return &w
}

func newReview() *forge.Review {
	var r forge.Review

	r.ID, r.State, r.Branch, r.Target = "7", forge.ReviewOpen, jobBranch, mainRef
	r.BaseRepoID, r.HeadRepoID = "900", "900"

	return &r
}

func (w *world) config() writebacksvc.CleanerConfig {
	var p identity.Principal

	p.Subject, p.Kind = cleaner, identity.KindService

	return writebacksvc.CleanerConfig{
		Jobs:       worldJobs{w},
		Namespaces: worldNamespaces{},
		OpenHost: func(_ context.Context, e audit.Entry, ns namespace.Name, id string) (writebacksvc.CleanupHost, error) {
			w.calls = append(w.calls, "Open")

			if ns != "acme" || id != "gh" || e.Subject != cleaner {
				w.t.Errorf("OpenHost(%s, %s) by %s", ns, id, e.Subject)
			}

			return worldHost{w}, w.openErr
		},
		Ready:      func(context.Context) error { return w.readyErr },
		Audit:      worldAudit{w},
		Principal:  p,
		Authorizer: worldAuthz{Authorizer: nil, w: w},
		Now:        func() time.Time { return w.now },
		Wait: func(_ context.Context, d time.Duration) error {
			w.wait = append(w.wait, d)
			w.now = w.now.Add(d)

			return nil
		},
		Logger: slog.New(slog.DiscardHandler),
	}
}

// step runs the durable step i of the cleanup, after failures failed tries.
func (w *world) step(i, failures int) error {
	w.t.Helper()

	c, err := writebacksvc.NewCleaner(w.config())
	if err != nil {
		w.t.Fatal(err)
	}

	var sc durable.StepContext

	sc.Operation.Key, sc.Operation.Failures = job.AbandonKey(jobID, ended()), failures
	_, err = c.Kind().Steps[i].Run(w.t.Context(), sc)

	return err
}

// begin notes the call of a method, and returns the error of the test for it.
func (w *world) begin(method string) error {
	w.calls = append(w.calls, method)

	if f := w.before[method]; f != nil {
		f()
	}

	if errs := w.fail[method]; len(errs) > 0 {
		w.fail[method] = errs[1:]

		return errs[0]
	}

	return nil
}

type worldHost struct{ w *world }

func (h worldHost) Head(ctx context.Context, r, ref string) (forge.Commit, error) {
	_, h.w.deadline = ctx.Deadline()

	if err := h.w.begin("Head"); err != nil {
		return forge.Commit{}, err
	}

	id, found := h.w.heads[ref]
	if !found || r != repo {
		return forge.Commit{}, forge.ErrNotFound
	}

	return forge.Commit{ID: id, Time: ended()}, nil
}

func (h worldHost) FindCommit(
	_ context.Context, _, ref string, d forge.Delivery, since time.Time,
) (forge.Commit, error) {
	h.w.since, h.w.delivery = since, d

	if err := h.w.begin("FindCommit"); err != nil {
		return forge.Commit{}, err
	}

	switch {
	case h.w.untrusted:
		return forge.Commit{}, forge.ErrUntrustedCommit
	case !h.w.committed || h.w.heads[ref] == "":
		return forge.Commit{}, forge.ErrNotFound
	}

	return forge.Commit{ID: made, Time: ended()}, nil
}

func (h worldHost) FindReview(_ context.Context, _, branch, target string) (forge.Review, bool, error) {
	if branch != jobBranch || target != mainRef {
		h.w.t.Errorf("FindReview(%s, %s)", branch, target)
	}

	if err := h.w.begin("FindReview"); err != nil {
		return forge.Review{}, false, err
	}

	if h.w.review == nil {
		return forge.Review{}, false, forge.ErrNotFound
	}

	return *h.w.review, !h.w.person, nil
}

func (h worldHost) UpsertComment(
	_ context.Context, _, id string, req forge.CommentRequest,
) (forge.Comment, error) {
	if err := h.w.begin("UpsertComment"); err != nil {
		return forge.Comment{}, err
	}

	if err := forge.ValidateComment(req); err != nil || id != h.w.review.ID {
		h.w.t.Errorf("UpsertComment(%s) = %v", id, err)
	}

	h.w.comments = append(h.w.comments, req.Body)

	var c forge.Comment

	return c, nil
}

func (h worldHost) CloseReview(_ context.Context, _, id string) error {
	if err := h.w.begin("CloseReview"); err != nil {
		return err
	}

	if id != h.w.review.ID {
		h.w.t.Errorf("CloseReview(%s)", id)
	}

	h.w.review.State = forge.ReviewClosed

	return nil
}

func (h worldHost) DeleteBranch(_ context.Context, _, branch, head string) error {
	if err := h.w.begin("DeleteBranch"); err != nil {
		return err
	}

	switch h.w.heads[branch] {
	case "":
		return forge.ErrNotFound
	case head:
		delete(h.w.heads, branch)
		h.w.deletes = append(h.w.deletes, branch+"@"+head)

		return nil
	default:
		return forge.ErrConflict
	}
}

type worldJobs struct{ w *world }

func (s worldJobs) Get(_ context.Context, id job.ID) (job.Job, error) {
	if id != jobID {
		return job.Job{}, job.ErrNotFound
	}

	return s.w.job, nil
}

func (s worldJobs) SetCleanup(
	_ context.Context, id job.ID, c job.Cleanup, fence namespace.Fence, e []audit.Entry,
) error {
	if s.w.storeErr != nil {
		return s.w.storeErr
	}

	if id != jobID || fence.FailoverVersion != 4 {
		s.w.t.Errorf("SetCleanup(%s) with the fence %+v", id, fence)
	}

	changed, err := job.SetCleanupRecord(&s.w.job, c, s.w.now)
	if err != nil {
		return fmt.Errorf("set the cleanup: %w", err)
	}

	if changed {
		s.w.entries = append(s.w.entries, e...)
	}

	return nil
}

type worldAudit struct{ w *world }

func (a worldAudit) Append(_ context.Context, fence namespace.Fence, e audit.Entry) (audit.Entry, error) {
	if fence.FailoverVersion != 4 {
		a.w.t.Errorf("Append with the fence %+v", fence)
	}

	if a.w.auditErr != nil {
		return e, a.w.auditErr
	}

	a.w.entries = append(a.w.entries, e)

	return e, nil
}

type worldNamespaces struct{}

func (worldNamespaces) GetNamespace(_ context.Context, name namespace.Name) (namespace.Namespace, error) {
	var n namespace.Namespace

	n.Name, n.FailoverVersion = name, 4

	return n, nil
}

type worldAuthz struct {
	identity.Authorizer

	w *world
}

func (a worldAuthz) Authorize(
	_ context.Context, p identity.Principal, action identity.Action, o identity.Object,
) error {
	if p.Subject != cleaner || action != "job:clean-up" || o.UnitID() != "unt-1" {
		a.w.t.Errorf("Authorize(%s, %s, %s)", p.Subject, action, o)
	}

	return a.w.authz
}

// result is what a run of the cleanup must leave.
type result struct {
	state  job.CleanupState // empty for no result
	reason string           // a part of the reason
	review forge.ReviewState
	// deleted tells whether the server deleted the branch.
	deleted bool
	entries int
}

func (w *world) check(want result) {
	w.t.Helper()

	var (
		got    job.CleanupState
		reason string
	)

	if c := w.job.Cleanup; c != nil {
		got, reason = c.State, c.Reason
	}

	if got != want.state || !strings.Contains(reason, want.reason) || (reason == "") != (want.reason == "") {
		w.t.Errorf("cleanup = %q, %q; want %q, %q", got, reason, want.state, want.reason)
	}

	if (len(w.deletes) == 1) != want.deleted {
		w.t.Errorf("deletes = %v, want a delete = %v", w.deletes, want.deleted)
	}

	if want.review != "" && w.review.State != want.review {
		w.t.Errorf("review request = %s, want %s", w.review.State, want.review)
	}

	if strings.Contains(reason, hostText) {
		w.t.Errorf("the reason %q has a text of the Git host", reason)
	}

	w.checkEntries(want.entries)
}

func (w *world) checkEntries(want int) {
	w.t.Helper()

	if len(w.entries) != want {
		w.t.Errorf("%d audit entries, want %d: %+v", len(w.entries), want, w.entries)
	}

	for i := range w.entries {
		e := &w.entries[i]
		if e.Subject != cleaner || e.JobID != jobID || e.Action != "job:clean-up" || e.ObjectID != "unt-1" ||
			e.Reason == "" || audit.ValidateReason(e.Reason) != nil || strings.Contains(e.Reason, hostText) {
			w.t.Errorf("audit entry = %+v", e)
		}
	}
}

// TestCleanup runs the first look for each state of the Git host.
func TestCleanup(t *testing.T) {
	t.Parallel()

	unavailable := fmt.Errorf("%w: %s", forge.ErrUnavailable, hostText)
	refused := fmt.Errorf("%w: %s", forge.ErrRefused, hostText)

	tests := []struct {
		name  string
		set   func(w *world)
		want  result
		retry bool
	}{
		{
			"commit and review request", func(*world) {},
			result{job.CleanupDeleted, "", forge.ReviewClosed, true, 2},
			false,
		},
		{
			"commit and no review request", func(w *world) { w.review = nil },
			result{job.CleanupDeleted, "", "", true, 1},
			false,
		},
		{
			"a branch at the base commit and no commit",
			func(w *world) { w.review, w.committed, w.heads[jobBranch] = nil, false, base },
			result{job.CleanupDeleted, "", "", true, 1},
			false,
		},
		{
			"no branch", func(w *world) { w.review = nil; delete(w.heads, jobBranch) },
			result{job.CleanupAbsent, "", "", false, 0},
			false,
		},
		{
			"a repository that the host does not show", func(w *world) { w.review = nil; clear(w.heads) },
			result{job.CleanupKept, "does not show the repository", "", false, 1},
			false,
		},
		{
			"a merged review request",
			func(w *world) { w.review.State, w.review.MergeCommit = forge.ReviewMerged, merged },
			result{job.CleanupKept, merged, forge.ReviewMerged, false, 1},
			false,
		},
		{
			"a closed review request", func(w *world) { w.review.State = forge.ReviewClosed },
			result{job.CleanupDeleted, "", forge.ReviewClosed, true, 1},
			false,
		},
		{
			"an untrusted commit", func(w *world) { w.untrusted = true },
			result{job.CleanupKept, "stays as evidence", forge.ReviewOpen, false, 1},
			false,
		},
		{
			"a commit of a person on top", func(w *world) { w.heads[jobBranch] = pushed },
			result{job.CleanupKept, "a person pushed to it", forge.ReviewClosed, false, 2},
			false,
		},
		{
			"a person replaced the history", func(w *world) { w.committed, w.heads[jobBranch] = false, pushed },
			result{job.CleanupKept, "a person pushed to it", forge.ReviewOpen, false, 1},
			false,
		},
		{
			"the commit is gone and the head has the ID of no commit",
			func(w *world) { w.review, w.committed, w.heads[jobBranch] = nil, false, "" },
			result{job.CleanupKept, "a person pushed to it", "", false, 1},
			false,
		},
		{
			"a push during the delete",
			func(w *world) { w.before["DeleteBranch"] = func() { w.heads[jobBranch] = pushed } },
			result{job.CleanupKept, "during the delete", forge.ReviewClosed, false, 3},
			false,
		},
		{
			"a person deletes the branch at the same time",
			func(w *world) { w.before["DeleteBranch"] = func() { delete(w.heads, jobBranch) } },
			result{job.CleanupDeleted, "", forge.ReviewClosed, false, 2},
			false,
		},
		{
			"a protected branch", func(w *world) { w.fail["DeleteBranch"] = []error{refused} },
			result{job.CleanupKept, "refused the delete", forge.ReviewClosed, false, 3},
			false,
		},
		{
			"a repository that is hidden during the delete",
			func(w *world) { w.before["DeleteBranch"] = func() { clear(w.heads) } },
			result{job.CleanupKept, "does not show the repository", forge.ReviewClosed, false, 3},
			false,
		},
		{
			"a review request of a person", func(w *world) { w.person = true },
			result{job.CleanupKept, "different account opened", forge.ReviewOpen, false, 1},
			false,
		},
		{
			"a review request into a different target", func(w *world) { w.review.Target = "release" },
			result{job.CleanupKept, "different target branch", forge.ReviewOpen, false, 1},
			false,
		},
		{
			"no permission for comments", func(w *world) { w.fail["UpsertComment"] = []error{refused} },
			result{job.CleanupDeleted, "", forge.ReviewClosed, true, 2},
			false,
		},
		{
			"a review request of a different branch", func(w *world) { w.review.Branch = "dustpan/job-2" },
			result{"", "", forge.ReviewOpen, false, 0},
			true,
		},
		{
			"a review request from a fork", func(w *world) { w.review.HeadRepoID = "901" },
			result{"", "", forge.ReviewOpen, false, 0},
			true,
		},
		{
			"a merge during the cleanup", func(w *world) { w.fail["CloseReview"] = []error{forge.ErrConflict} },
			result{job.CleanupClosing, "", forge.ReviewOpen, false, 1},
			true,
		},
		{
			"no answer for the comment", func(w *world) { w.fail["UpsertComment"] = []error{unavailable} },
			result{job.CleanupClosing, "", forge.ReviewOpen, false, 1},
			true,
		},
		{
			"no answer for the delete", func(w *world) { w.fail["DeleteBranch"] = []error{unavailable} },
			result{job.CleanupDeleting, "", forge.ReviewClosed, false, 2},
			true,
		},
		{
			"no answer for the search", func(w *world) { w.fail["FindCommit"] = []error{unavailable} },
			result{"", "", forge.ReviewOpen, false, 0},
			true,
		},
		{
			"no answer for the head", func(w *world) { w.fail["Head"] = []error{unavailable} },
			result{job.CleanupClosing, "", forge.ReviewClosed, false, 1},
			true,
		},
		{
			"no answer for the review request", func(w *world) { w.fail["FindReview"] = []error{unavailable} },
			result{"", "", forge.ReviewOpen, false, 0},
			true,
		},
		{
			"a host that is down and gives a final error too",
			func(w *world) { w.fail["FindReview"] = []error{errors.Join(forge.ErrRefused, unavailable)} },
			result{"", "", forge.ReviewOpen, false, 0},
			true,
		},
		{
			"a refused credential", func(w *world) { w.fail["FindReview"] = []error{forge.ErrAuth} },
			result{job.CleanupKept, "connection cannot do the cleanup", forge.ReviewOpen, false, 1},
			false,
		},
		{
			"a connection that a person deleted", func(w *world) { w.openErr = forge.ErrConnectionNotFound },
			result{job.CleanupKept, "connection cannot do the cleanup", forge.ReviewOpen, false, 1},
			false,
		},
		{
			"a revoked grant", func(w *world) { w.authz = identity.ErrDenied },
			result{job.CleanupKept, "may not job:clean-up", forge.ReviewOpen, false, 1},
			false,
		},
		{
			"an authorizer that cannot decide", func(w *world) { w.authz = errStore },
			result{"", "", forge.ReviewOpen, false, 0},
			true,
		},
		{
			"a store that does not answer", func(w *world) { w.storeErr = errStore },
			result{"", "", forge.ReviewOpen, false, 0},
			true,
		},
		{
			"an installation that takes no writes", func(w *world) { w.readyErr = errStore },
			result{"", "", forge.ReviewOpen, false, 0},
			true,
		},
		{
			"no answer for the close", func(w *world) { w.fail["CloseReview"] = []error{unavailable} },
			result{job.CleanupClosing, "", forge.ReviewOpen, false, 1},
			true,
		},
		{
			"a review request that is gone at the close",
			func(w *world) { w.fail["CloseReview"] = []error{forge.ErrNotFound} },
			result{job.CleanupDeleted, "", forge.ReviewOpen, true, 2},
			false,
		},
		{
			"a refused close", func(w *world) { w.fail["CloseReview"] = []error{refused} },
			result{job.CleanupKept, "connection cannot do the cleanup", forge.ReviewOpen, false, 2},
			false,
		},
		{
			"a branch that a person deletes after the close",
			func(w *world) { w.before["Head"] = func() { delete(w.heads, jobBranch) } },
			result{job.CleanupAbsent, "", forge.ReviewClosed, false, 1},
			false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			tt.set(w)

			if err := w.step(0, 0); (err != nil) != tt.retry {
				t.Fatalf("the first look = %v, want an error = %v", err, tt.retry)
			}

			w.check(tt.want)

			if (w.authz != nil || w.readyErr != nil) && len(w.calls) != 0 {
				t.Errorf("calls with no permission or no store = %v", w.calls)
			}
		})
	}
}

// TestCleanupMakesNoCall checks the jobs for which the Git host gets no call,
// although an operation exists.
func TestCleanupMakesNoCall(t *testing.T) {
	t.Parallel()

	for name, set := range map[string]func(j *job.Job){
		"no intent":            func(j *job.Job) { j.Intent = nil },
		"a direct push":        func(j *job.Job) { j.Spec.Delivery = job.DeliveryDirectPush },
		"a job that runs":      func(j *job.Job) { j.State = job.StateRunning },
		"a job that succeeded": func(j *job.Job) { j.State = job.StateSucceeded },
		"a job of a runner":    func(j *job.Job) { j.Spec.Executor = job.ExecutorRunner },
		"no claim":             func(j *job.Job) { j.Phases[0].Claims = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			set(&w.job)

			for i := range 2 {
				if err := w.step(i, 0); err != nil {
					t.Fatalf("step %d = %v", i, err)
				}
			}

			if len(w.calls) != 0 || len(w.wait) != 0 {
				t.Fatalf("calls = %v, waits = %v; want none", w.calls, w.wait)
			}

			w.check(result{"", "", forge.ReviewOpen, false, 0})
		})
	}
}

// TestCleanupSearchesForTheCommitOfTheJob checks the values that the proof
// binds, and that the search starts before the first claim, also when the
// deliver phase finished and the job has no current phase.
func TestCleanupSearchesForTheCommitOfTheJob(t *testing.T) {
	t.Parallel()

	for name, current := range map[string]int{"in the deliver phase": 0, "after the deliver phase": 1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			w.job.Current = current

			if err := w.step(0, 0); err != nil {
				t.Fatal(err)
			}

			want := forge.Delivery{Trailer: "Dustpan-Job: job-1", Base: base, Branch: jobBranch, Changes: digest}
			if w.delivery != want || !w.since.Equal(ended().Add(-11*time.Minute)) {
				t.Fatalf(
					"FindCommit(%+v, since %s), want %+v from 10 minutes before the claim",
					w.delivery,
					w.since,
					want,
				)
			}
		})
	}
}

// TestCleanupSaysWhyAndClosesFirst checks the text of the comment, and that the
// close comes before the delete.
func TestCleanupSaysWhyAndClosesFirst(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	if err := w.step(0, 0); err != nil {
		t.Fatal(err)
	}

	if len(w.comments) != 1 || !strings.Contains(w.comments[0], "job job-1 ended with the state failed") {
		t.Fatalf("comments = %q", w.comments)
	}

	if c, d := slices.Index(w.calls, "CloseReview"), slices.Index(w.calls, "DeleteBranch"); c < 0 || d < c {
		t.Fatalf("calls = %v, want the close before the delete", w.calls)
	}
}

// TestCleanupLooksAgain checks the second look: it waits for a call in flight,
// and it never hides a delete.
func TestCleanupLooksAgain(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		after func(w *world)
		want  result
		waits []time.Duration
	}{
		{
			"nothing new", func(*world) {},
			result{job.CleanupDeleted, "", "", true, 1},
			[]time.Duration{2*time.Minute - time.Second},
		},
		{
			"a branch that landed later", func(w *world) { w.heads[jobBranch], w.deletes = base, nil },
			result{job.CleanupDeleted, "", "", true, 2},
			[]time.Duration{2*time.Minute - time.Second},
		},
		{
			"a branch of a person", func(w *world) { w.heads[jobBranch] = pushed },
			result{job.CleanupKept, "a person pushed", "", true, 2},
			[]time.Duration{2*time.Minute - time.Second},
		},
		{
			"a delivery on record",
			func(w *world) { w.job.Delivery = new(job.DeliveryResult); w.heads[jobBranch] = base },
			result{job.CleanupDeleted, "", "", true, 1},
			nil,
		},
		{
			"long after the end", func(w *world) { w.now = ended().Add(time.Hour) },
			result{job.CleanupDeleted, "", "", true, 1},
			nil,
		},
		{
			"a clock that went back", func(w *world) { w.now = ended().Add(-time.Hour) },
			result{job.CleanupDeleted, "", "", true, 1},
			[]time.Duration{2 * time.Minute},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			w.review, w.committed, w.heads[jobBranch] = nil, false, base

			if err := w.step(0, 0); err != nil {
				t.Fatal(err)
			}

			tt.after(w)

			if err := w.step(1, 0); err != nil {
				t.Fatal(err)
			}

			w.check(tt.want)

			if !slices.Equal(w.wait, tt.waits) {
				t.Errorf("waits = %v, want %v", w.wait, tt.waits)
			}
		})
	}
}

// TestCleanupAfterAStop checks a run that finds the state deleting: the delete
// happened, or it did not. In both cases the start of the delete has one entry.
func TestCleanupAfterAStop(t *testing.T) {
	t.Parallel()

	for name, happened := range map[string]bool{"after the delete": true, "before the delete": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			w.fail["DeleteBranch"] = []error{forge.ErrUnavailable}

			if happened {
				w.before["DeleteBranch"] = func() { delete(w.heads, jobBranch) }
			}

			if err := w.step(0, 0); err == nil {
				t.Fatal("the first try = nil, want an error")
			}

			if err := w.step(0, 1); err != nil {
				t.Fatalf("the second try = %v", err)
			}

			w.check(result{job.CleanupDeleted, "", forge.ReviewClosed, !happened, 2})
		})
	}
}

// TestCleanupGivesUp checks the last try: the job says that the Git host did
// not answer, but a branch that the server deleted stays deleted.
func TestCleanupGivesUp(t *testing.T) {
	t.Parallel()

	down := func(w *world) { w.fail["FindReview"] = []error{forge.ErrUnavailable} }
	last := writebacksvc.CleanupAttempts - 1

	w := newWorld(t)
	down(w)

	if err := w.step(0, last-1); err == nil {
		t.Fatal("a try before the last = nil, want an error")
	}

	w.check(result{"", "", forge.ReviewOpen, false, 0})
	down(w)

	if err := w.step(0, last); err == nil {
		t.Fatal("the last try = nil, want an error")
	}

	w.check(result{job.CleanupKept, "can still exist", forge.ReviewOpen, false, 1})

	w = newWorld(t)
	if err := w.step(0, 0); err != nil {
		t.Fatal(err)
	}

	down(w)

	if err := w.step(1, last); err == nil {
		t.Fatal("the last try of the second look = nil, want an error")
	}

	// The close, the delete, and the look that got no answer.
	w.check(result{job.CleanupDeleted, "", forge.ReviewClosed, true, 3})

	// An error of the server is not an error of the Git host.
	w = newWorld(t)
	w.authz = errStore

	if err := w.step(0, last); err == nil {
		t.Fatal("the last try with no authorizer = nil, want an error")
	}

	w.check(result{job.CleanupKept, "the server could not do the cleanup", forge.ReviewOpen, false, 1})
}

// TestCleanupStopsWithItsWorker checks that a worker that lost its lease records
// no end: another worker has the operation.
func TestCleanupStopsWithItsWorker(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	w := newWorld(t)
	w.fail["FindReview"] = []error{forge.ErrUnavailable}
	w.before["FindReview"] = cancel

	c, err := writebacksvc.NewCleaner(w.config())
	if err != nil {
		t.Fatal(err)
	}

	var sc durable.StepContext

	sc.Operation.Key, sc.Operation.Failures = job.AbandonKey(jobID, ended()), writebacksvc.CleanupAttempts-1

	if _, err := c.Kind().Steps[0].Run(ctx, sc); err == nil {
		t.Fatal("a stopped worker = nil, want an error")
	}

	w.check(result{"", "", forge.ReviewOpen, false, 0})
}

// TestCleanupKeepsTheRecordOfADelete checks a second look that does not see the
// branch after the first look deleted it: the job keeps deleted, and the audit
// log has the look.
func TestCleanupKeepsTheRecordOfADelete(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		set     func(w *world)
		outcome audit.Outcome
	}{
		"a revoked grant":        {func(w *world) { w.authz = identity.ErrDenied }, audit.OutcomeDenied},
		"a deleted connection":   {func(w *world) { w.openErr = forge.ErrConnectionNotFound }, audit.OutcomeFailure},
		"a hidden target branch": {func(w *world) { clear(w.heads) }, audit.OutcomeSuccess},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			if err := w.step(0, 0); err != nil {
				t.Fatal(err)
			}

			tt.set(w)
			w.auditErr = errStore

			if err := w.step(1, 0); !errors.Is(err, errStore) {
				t.Fatalf("a look with no audit log = %v, want the error of the log", err)
			}

			w.auditErr = nil

			if err := w.step(1, 1); err != nil {
				t.Fatal(err)
			}

			w.check(result{job.CleanupDeleted, "", forge.ReviewClosed, true, 3})

			if got := w.entries[2]; got.Outcome != tt.outcome || strings.Contains(got.Reason, "deleted no branch") {
				t.Fatalf("entry = %s, %q; want %s", got.Outcome, got.Reason, tt.outcome)
			}
		})
	}
}

// TestCleanupWaitsForTheEndOfMaintenance checks the last try in maintenance
// mode: the cleanup records no end and writes no entry, at the start of the look
// and at its record.
func TestCleanupWaitsForTheEndOfMaintenance(t *testing.T) {
	t.Parallel()

	inMaintenance := fmt.Errorf("state: %w", maintenance.ErrInMaintenance)

	w := newWorld(t)
	if err := w.step(0, 0); err != nil {
		t.Fatal(err)
	}

	w.readyErr = inMaintenance

	for range 3 {
		if err := w.step(1, writebacksvc.CleanupAttempts-1); !errors.Is(err, maintenance.ErrInMaintenance) {
			t.Fatalf("a look in maintenance mode = %v, want ErrInMaintenance", err)
		}
	}

	w.readyErr = nil
	w.fail["FindReview"] = []error{inMaintenance}

	if err := w.step(1, writebacksvc.CleanupAttempts-1); !errors.Is(err, maintenance.ErrInMaintenance) {
		t.Fatalf("a look that maintenance mode stops = %v, want ErrInMaintenance", err)
	}

	w.check(result{job.CleanupDeleted, "", forge.ReviewClosed, true, 2})
}

// TestCleanupLeavesALaterEnd checks that the operation of an earlier end of the
// job does nothing.
func TestCleanupLeavesALaterEnd(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.job.StateChangedAt = ended().Add(time.Second)

	if err := w.step(0, 0); err != nil {
		t.Fatal(err)
	}

	if len(w.calls) != 0 {
		t.Fatalf("the operation of an earlier end called %v", w.calls)
	}

	w.check(result{"", "", forge.ReviewOpen, false, 0})
}

// TestCleanupTriesForLongerThanAnHour checks the shortest sum of the waits: a
// Git host can ask for a wait of one hour.
func TestCleanupTriesForLongerThanAnHour(t *testing.T) {
	t.Parallel()

	backoff := durable.Backoff{Base: writebacksvc.CleanupBackoff, Max: writebacksvc.CleanupMaxBackoff}

	var sum time.Duration
	for try := 1; try < writebacksvc.CleanupAttempts; try++ {
		sum += backoff.Delay(try, func() float64 { return 0 })
	}

	if sum <= time.Hour {
		t.Fatalf("the tries end after %s, want more than one hour", sum)
	}
}

// entryTexts returns the kind, the outcome and the reason of each entry, with
// the commit or the review request that it names.
func (w *world) entryTexts() []string {
	texts := make([]string, 0, len(w.entries))

	for i := range w.entries {
		e := &w.entries[i]
		parts := []string{fmt.Sprintf("%s %s, %s", e.Kind, e.Outcome, e.Reason)}

		for _, c := range e.Changes {
			if c.Key == "commit" || c.Key == "reviewRequest" {
				parts = append(parts, c.New)
			}
		}

		texts = append(texts, strings.Join(parts, " "))
	}

	return texts
}

// TestCleanupEntries checks the kind, the outcome and the text of each entry,
// and the commit and the review request that it names.
func TestCleanupEntries(t *testing.T) {
	t.Parallel()

	const (
		closes  = "change success, the job ended with the state failed: the close of its review request starts 7"
		deletes = "change success, the job ended with the state failed: the delete of its branch starts " + made
	)

	for name, tt := range map[string]struct {
		set  func(w *world)
		want []string
	}{
		"a delete": {func(*world) {}, []string{closes, deletes}},
		"a merge": {
			func(w *world) { w.review.State, w.review.MergeCommit = forge.ReviewMerged, merged },
			[]string{"change success, the cleanup changed nothing: a person merged the review request as commit " + merged},
		},
		"an untrusted commit": {
			func(w *world) { w.untrusted = true },
			[]string{"security denied, the cleanup changed nothing: a commit with the trailer of the job is not from " +
				"the server, so the branch stays as evidence"},
		},
		"no permission": {
			func(w *world) { w.authz = identity.ErrDenied },
			[]string{"change denied, denied: " + cleaner + " may not job:clean-up"},
		},
		"a connection that is gone": {
			func(w *world) { w.openErr = forge.ErrConnectionNotFound },
			[]string{"change failure, the cleanup stopped: the Git host connection cannot do the " +
				"cleanup, so the branch can still exist"},
		},
		"a push during the delete": {
			func(w *world) { w.before["DeleteBranch"] = func() { w.heads[jobBranch] = pushed } },
			[]string{closes, deletes, "change failure, the delete of the branch changed nothing: a person pushed to " +
				"the branch during the delete"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			tt.set(w)

			if err := w.step(0, 0); err != nil {
				t.Fatal(err)
			}

			got := w.entryTexts()
			if !slices.Equal(got, tt.want) {
				t.Fatalf("entries = %q, want %q", got, tt.want)
			}

			if len(w.deletes) == 1 && !w.deadline {
				t.Error("the calls to the Git host have no deadline")
			}
		})
	}
}

// TestCleanupRefusesAnOperationOfNoJob checks an operation whose key names no
// job: it ends at once, with no call.
func TestCleanupRefusesAnOperationOfNoJob(t *testing.T) {
	t.Parallel()

	w := newWorld(t)

	c, err := writebacksvc.NewCleaner(w.config())
	if err != nil {
		t.Fatal(err)
	}

	for _, key := range []string{"", "job-1", "job-1/job.verify", "job-1/job.abandon", "job-1/job.abandon/x", "/job.abandon/7"} {
		var sc durable.StepContext

		sc.Operation.Key = key

		if _, err := c.Kind().Steps[0].Run(t.Context(), sc); !errors.Is(err, job.ErrInvalid) {
			t.Errorf("the key %q = %v, want ErrInvalid", key, err)
		}
	}

	if len(w.calls) != 0 {
		t.Fatalf("calls = %v", w.calls)
	}
}

func TestNewCleanerNeedsEachDependency(t *testing.T) {
	t.Parallel()

	for name, remove := range map[string]func(c *writebacksvc.CleanerConfig){
		"jobs":       func(c *writebacksvc.CleanerConfig) { c.Jobs = nil },
		"namespaces": func(c *writebacksvc.CleanerConfig) { c.Namespaces = nil },
		"host":       func(c *writebacksvc.CleanerConfig) { c.OpenHost = nil },
		"principal":  func(c *writebacksvc.CleanerConfig) { c.Principal.Subject = "" },
		"authorizer": func(c *writebacksvc.CleanerConfig) { c.Authorizer = nil },
		"state":      func(c *writebacksvc.CleanerConfig) { c.Ready = nil },
		"audit":      func(c *writebacksvc.CleanerConfig) { c.Audit = nil },
		"logger":     func(c *writebacksvc.CleanerConfig) { c.Logger = nil },
	} {
		cfg := newWorld(t).config()
		remove(&cfg)

		if _, err := writebacksvc.NewCleaner(cfg); !errors.Is(err, writebacksvc.ErrConfig) {
			t.Errorf("NewCleaner without %s = %v, want ErrConfig", name, err)
		}
	}
}

// endStuck runs the end of the cleanup instead of looking at the Git host.
func (w *world) endStuck(ctx context.Context) error {
	w.t.Helper()

	c, err := writebacksvc.NewCleaner(w.config())
	if err != nil {
		w.t.Fatal(err)
	}

	end := c.Kind().EndStuck
	if end == nil {
		w.t.Fatal("the cleanup has no end for a stuck step")
	}

	var sc durable.StepContext

	sc.Operation.Key = job.AbandonKey(jobID, ended())
	sc.Operation.LivingExpiries = durable.StuckStepLimit
	sc.Fence.Step = c.Kind().Steps[0].Name

	return end(ctx, sc, durable.Permanent(durable.StuckStepError{
		Step: sc.Fence.Step, Expiries: sc.Operation.LivingExpiries,
	}))
}

// TestCleanupStuck records an uncertain result once, even if the answer of the
// write was lost. The end must not try the Git host again.
func TestCleanupStuck(t *testing.T) {
	t.Parallel()

	for _, state := range []job.CleanupState{"", job.CleanupClosing, job.CleanupDeleting} {
		t.Run("from-"+string(state), func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			if state != "" {
				w.job.Cleanup = &job.Cleanup{State: state, Reason: "", At: ended()}
			}

			for range 2 {
				if err := w.endStuck(t.Context()); err != nil {
					t.Fatal(err)
				}
			}

			w.check(result{job.CleanupKept, "can still exist", forge.ReviewOpen, false, 1})

			if len(w.calls) != 0 || len(w.entries) != 1 || w.entries[0].Outcome != audit.OutcomeFailure {
				t.Fatalf("calls = %v, entries = %v, want only one failure entry", w.calls, w.entries)
			}
		})
	}
}

// TestCleanupStuckPreservesADelete checks that a confirmed delete stays
// confirmed when the next look reaches the limit.
func TestCleanupStuckPreservesADelete(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	if err := w.step(0, 0); err != nil {
		t.Fatal(err)
	}

	w.calls = nil
	if err := w.endStuck(t.Context()); err != nil {
		t.Fatal(err)
	}

	if len(w.calls) != 0 {
		t.Fatalf("end called %v", w.calls)
	}

	w.check(result{job.CleanupDeleted, "", forge.ReviewClosed, true, 2})
}

// TestCleanupStuckWaitsForWrites checks that only a live worker of the right
// job end may record the result, and a failed write leaves the end for a retry.
func TestCleanupStuckWaitsForWrites(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if err := w.endStuck(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("end after cancellation = %v, want context.Canceled", err)
	}

	w.readyErr = maintenance.ErrInMaintenance
	if err := w.endStuck(t.Context()); !errors.Is(err, maintenance.ErrInMaintenance) {
		t.Fatalf("end in maintenance = %v, want ErrInMaintenance", err)
	}

	w.readyErr, w.storeErr = nil, errStore
	if err := w.endStuck(t.Context()); !errors.Is(err, errStore) {
		t.Fatalf("end with a failed write = %v, want the store error", err)
	}

	w.storeErr = nil
	w.job.StateChangedAt = ended().Add(time.Second)

	if err := w.endStuck(t.Context()); err != nil {
		t.Fatal(err)
	}

	w.check(result{"", "", forge.ReviewOpen, false, 0})
}
