package writebacksvc_test

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"path"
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
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
)

const (
	file   = "live/net.auto.tfvars.json"
	canary = "s3cr3t-canary"
)

// delivery is the state of the Git host, of the job store and of the other
// dependencies. Each method of a port is on a small type below, and all of them
// share one delivery. A test runs one goroutine.
type delivery struct {
	t   *testing.T
	job job.Job
	now time.Time

	// The Git host.
	files   map[string]map[string]string // commit to path to content
	heads   map[string]string            // branch to commit
	commits map[string]forge.CommitRequest
	reviews []forge.Review
	caps    forge.Capabilities
	calls   []string
	fail    map[string][]error        // method to the errors of its next calls
	after   map[string]func()         // method to what happens before its answer
	kinds   map[string]forge.TreeKind // name to the kind that Tree gives
	untrust bool
	hang    bool   // Head answers only after its context ended
	title   string // of the review request
	body    string
	person  bool // a person opened the review request
	writes  int
	badFind *forge.Review
	badOpen func(r *forge.Review) // changes the answer of OpenReview
	noPool  bool
	// namespace and connection are the ones that OpenHost expects.
	namespace  namespace.Name
	connection string
	starter    writebacksvc.Starter
	auditErr   error

	// The job store.
	token     int64
	readyErr  error // the answer of Ready
	noWork    bool
	cancel    bool
	leaseLost bool
	steps     []string
	intent    *job.DeliveryIntent
	// afterIntent runs after BeginCommit.
	afterIntent func()
	delivered   *job.DeliveryResult
	outcome     *job.Outcome
	released    int
	postponed   []time.Duration
	noPush      job.NoPushCause
	logger      *slog.Logger
	// needsLimit makes each call of a store check that it has a time limit.
	needsLimit bool
	entries    []audit.Entry
	waits      []time.Duration
	recordErr  error
}

func newDelivery(t *testing.T) *delivery {
	t.Helper()

	unit := unitOf(t, "opentofu", "net")
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

	var j job.Job

	j.ID = jobID
	// The job waited for an approval for a month.
	j.StartedByID, j.CreatedAt = "prn-1", now.AddDate(0, -1, 0)
	j.Spec.Unit, j.Spec.Operation, j.Spec.Executor = unit, job.OperationApply, job.ExecutorWriteBack
	j.Spec.Delivery = job.DeliveryReviewRequest
	j.Spec.Location = job.Location{
		Connection: "con-1", Repository: repo, Ref: mainRef, Directory: "live", Revision: base,
	}
	j.Spec.Edits = []job.FileEdit{
		{Path: "net.auto.tfvars.json", Keys: map[string][]byte{"size": []byte(`"` + canary + `"`)}},
	}
	j.Phases = make([]job.Phase, 1)
	j.Phases[0].Kind, j.Phases[0].StartedAt = job.PhaseDeliver, now

	var w delivery

	w.t, w.job, w.now, w.namespace, w.connection = t, j, now, "acme", "con-1"
	w.files = map[string]map[string]string{base: {file: "{\n  \"size\": \"s\",\n  \"zone\": \"a\"\n}\n"}}
	w.heads = map[string]string{mainRef: base}
	w.commits = map[string]forge.CommitRequest{}
	w.caps = forge.Capabilities{forge.CapCommit, forge.CapReview}
	w.fail, w.after = map[string][]error{}, map[string]func(){}
	w.starter = writebacksvc.Starter{Name: "Ada", Address: "42+ada@users.noreply.github.com"}

	w.logger = slog.New(slog.DiscardHandler)

	return &w
}

// limit checks that a call of a store has a time limit.
func (w *delivery) limit(ctx context.Context, method string) {
	if _, ok := ctx.Deadline(); !ok && w.needsLimit {
		w.t.Errorf("%s has no time limit", method)
	}
}

func unitOf(t *testing.T, tool, name string) identity.Object {
	t.Helper()

	ns, err := namespace.ParseName("acme")
	if err != nil {
		t.Fatalf("ParseName = %v", err)
	}

	o, err := identity.UnitObject(tool, ns, name)
	if err != nil {
		t.Fatalf("UnitObject = %v", err)
	}

	return o.WithUnitID("unit-1")
}

func (w *delivery) config() writebacksvc.Config {
	w.t.Helper()

	open := func(_ context.Context, e audit.Entry, ns namespace.Name, id string) (writebacksvc.Host, error) {
		if ns != w.namespace || id != w.connection || e.Validate() != nil {
			w.t.Errorf("OpenHost(%s, %s) has wrong arguments: %v", ns, id, e.Validate())
		}

		return host{w}, w.call("Open")
	}

	return writebacksvc.Config{
		Claimer:  claimer{w},
		Recorder: recorder{Recorder: nil, w: w},
		OpenHost: open,
		Ready: func(ctx context.Context) error {
			w.limit(ctx, "Ready")

			return w.readyErr
		},
		Pools:     pools{w},
		People:    people{w},
		Audit:     auditor{w},
		Owner:     "instance-a",
		PollEvery: time.Second,
		Wait: func(ctx context.Context, d time.Duration) error {
			w.waits = append(w.waits, d)

			return ctx.Err()
		},
		Now:    func() time.Time { return w.now },
		Logger: w.logger,
	}
}

func (w *delivery) service() *writebacksvc.Service {
	w.t.Helper()

	s, err := writebacksvc.New(w.config())
	if err != nil {
		w.t.Fatalf("New = %v", err)
	}

	return s
}

// call records a call and returns the next error that the test gave for it.
func (w *delivery) call(method string) error {
	w.calls = append(w.calls, method)

	if f := w.after[method]; f != nil {
		f()
	}

	if errs := w.fail[method]; len(errs) > 0 {
		w.fail[method] = errs[1:]

		return errs[0]
	}

	return nil
}

func (w *delivery) count(method string) int {
	return len(slices.DeleteFunc(slices.Clone(w.calls), func(c string) bool { return c != method }))
}

// land puts the commit on its branch.
func (w *delivery) land(req forge.CommitRequest) {
	w.writes++
	w.files[made] = maps.Clone(w.files[base])

	for _, c := range req.Changes {
		w.files[made][c.Path] = string(c.Content)
	}

	w.heads[req.Branch], w.commits[req.Branch] = made, req
}

// checkSince checks that a search starts a short time before the first claim,
// and not at the start of the job.
func (w *delivery) checkSince(since time.Time) {
	if first := w.job.Phases[0].StartedAt; !since.Before(first) || first.Sub(since) > time.Hour {
		w.t.Errorf("the search starts at %v, the first claim was at %v", since, first)
	}
}

// untrustedCommit is the error of an adapter for the commit of a person.
func untrustedCommit() error {
	return fmt.Errorf("find: %w", &forge.UntrustedCommitError{Commit: pushed, Check: "is not verified"})
}

type host struct{ w *delivery }

func (h host) Capabilities() forge.Capabilities { return h.w.caps }

func (h host) Head(ctx context.Context, _, ref string) (forge.Commit, error) {
	if h.w.hang {
		<-ctx.Done()
	}

	if err := h.w.call("Head"); err != nil {
		return forge.Commit{}, err
	}

	id, ok := h.w.heads[ref]
	if !ok {
		return forge.Commit{}, forge.ErrNotFound
	}

	return forge.Commit{ID: id, Time: h.w.now}, nil
}

func (h host) ReadFile(_ context.Context, _, commit, p string, _ int64) (forge.File, error) {
	if err := h.w.call("ReadFile"); err != nil {
		return forge.File{}, err
	}

	c, ok := h.w.files[commit][p]
	if !ok {
		return forge.File{}, forge.ErrNotFound
	}

	return forge.File{Path: p, Content: []byte(c), BlobID: "b"}, nil
}

// children returns the kind of each entry of dir.
func children(files map[string]string, dir string) map[string]forge.TreeKind {
	found := map[string]forge.TreeKind{}

	for p := range files {
		rest, in := strings.CutPrefix(p, strings.TrimPrefix(dir+"/", "/"))
		if !in {
			continue
		}

		name, _, deeper := strings.Cut(rest, "/")
		found[name] = forge.TreeFile

		if deeper {
			found[name] = forge.TreeDir
		}
	}

	return found
}

// Tree lists the files of a commit. A test makes a repository that the
// connection cannot see with a commit that has no map.
func (h host) Tree(_ context.Context, _, commit, dir string, limit int) ([]forge.TreeEntry, error) {
	if err := h.w.call("Tree"); err != nil {
		return nil, err
	}

	files, seen := h.w.files[commit]
	found := children(files, dir)

	if !seen || dir != "" && len(found) == 0 {
		return nil, forge.ErrNotFound
	}

	if len(found) > limit {
		return nil, forge.ErrTooLarge
	}

	out := make([]forge.TreeEntry, 0, len(found))
	for name, kind := range found {
		if k := h.w.kinds[name]; k != "" {
			kind = k
		}

		out = append(out, forge.TreeEntry{Path: path.Join(dir, name), Name: name, Kind: kind, ID: "", Size: 0})
	}

	return out, nil
}

func (h host) Commit(ctx context.Context, r string, req forge.CommitRequest) (forge.Commit, error) {
	if _, ok := ctx.Deadline(); !ok {
		h.w.t.Error("Commit has no time limit")
	}

	if r != repo || forge.ValidateCommit(req) != nil {
		h.w.t.Errorf("Commit got an invalid request for %q", r)
	}

	err := h.w.call("Commit")
	if err != nil {
		return forge.Commit{}, err
	}

	if in := h.w.intent; in == nil || in.Branch != req.Branch || in.Changes != forge.DeliveryOf(req).Changes {
		h.w.t.Errorf("the commit has the intent %+v", in)
	}

	h.w.land(req)

	return forge.Commit{ID: made, Time: h.w.now}, nil
}

func (h host) FindCommit(_ context.Context, _, ref string, d forge.Delivery, since time.Time) (forge.Commit, error) {
	if err := h.w.call("FindCommit"); err != nil {
		return forge.Commit{}, err
	}

	if h.w.untrust {
		return forge.Commit{}, untrustedCommit()
	}

	if ref != d.Branch {
		h.w.t.Errorf("FindCommit(%q, %+v) has a wrong branch", ref, d)
	}

	h.w.checkSince(since)

	req, ok := h.w.commits[ref]
	if _, on := h.w.heads[ref]; !ok || !on || forge.DeliveryOf(req) != d {
		return forge.Commit{}, forge.ErrNotFound
	}

	return forge.Commit{ID: made, Time: h.w.now}, nil
}

func (h host) OpenReview(_ context.Context, _ string, req forge.ReviewRequest) (forge.Review, error) {
	if err := forge.ValidateReviewRequest(req); err != nil {
		h.w.t.Errorf("OpenReview got an invalid request: %v", err)
	}

	if err := h.w.call("OpenReview"); err != nil {
		return forge.Review{}, err
	}

	h.w.title, h.w.body = req.Title, req.Body

	got := h.w.open(req.Branch, req.Target)
	if h.w.badOpen != nil {
		h.w.badOpen(&got)
	}

	return got, nil
}

// open adds an open review request.
func (w *delivery) open(branch, target string) forge.Review {
	var r forge.Review

	r.ID, r.URL, r.State = "7", "https://forge.example/acme/infra/pull/7", forge.ReviewOpen
	r.Branch, r.Target, r.Head = branch, target, made
	r.BaseRepoID, r.HeadRepoID = "1", "1"
	w.reviews = append(w.reviews, r)

	return r
}

func (h host) FindReview(_ context.Context, _, branch, target string) (forge.Review, bool, error) {
	var none forge.Review

	if err := h.w.call("FindReview"); err != nil {
		return none, false, err
	}

	if target != mainRef {
		h.w.t.Errorf("FindReview got the target %q", target)
	}

	if h.w.badFind != nil {
		return *h.w.badFind, true, nil
	}

	for i := range slices.Backward(h.w.reviews) {
		if h.w.reviews[i].Branch == branch {
			return h.w.reviews[i], !h.w.person, nil
		}
	}

	return none, false, forge.ErrNotFound
}

func (h host) FindReviewCommit(
	_ context.Context, _, id string, d forge.Delivery, since time.Time,
) (forge.Commit, error) {
	if err := h.w.call("FindReviewCommit"); err != nil {
		return forge.Commit{}, err
	}

	h.w.checkSince(since)

	if h.w.untrust {
		return forge.Commit{}, untrustedCommit()
	}

	for i := range h.w.reviews {
		req, ok := h.w.commits[h.w.reviews[i].Branch]
		if h.w.reviews[i].ID == id && h.w.reviews[i].Head == made && ok && forge.DeliveryOf(req) == d {
			return forge.Commit{ID: made, Time: h.w.now}, nil
		}
	}

	return forge.Commit{}, forge.ErrNotFound
}

type pools struct{ w *delivery }

func (p pools) RequireJobPool(ctx context.Context, _ namespace.Name) error {
	p.w.limit(ctx, "RequireJobPool")

	if err := p.w.call("RequireJobPool"); err != nil {
		return err
	}

	if p.w.noPool {
		return runner.ErrPoolRequired
	}

	return nil
}

type people struct{ w *delivery }

func (p people) Starter(
	ctx context.Context, ns namespace.Name, connection, id string,
) (writebacksvc.Starter, error) {
	p.w.limit(ctx, "Starter")

	if id != p.w.job.StartedByID || ns != p.w.namespace || connection != p.w.job.Spec.Location.Connection {
		p.w.t.Errorf("Starter(%s, %q, %q) is for a different principal or connection", ns, connection, id)
	}

	return p.w.starter, p.w.call("Starter")
}

type auditor struct{ w *delivery }

func (a auditor) Append(ctx context.Context, _ namespace.Fence, e audit.Entry) (audit.Entry, error) {
	a.w.limit(ctx, "Append")

	if err := e.Validate(); err != nil {
		a.w.t.Errorf("audit entry is not valid: %v", err)
	}

	if a.w.auditErr != nil {
		return e, a.w.auditErr
	}

	a.w.entries = append(a.w.entries, e)

	return e, nil
}

type claimer struct{ w *delivery }

func (c claimer) Claim(ctx context.Context, req job.ClaimRequest) (job.Assignment, error) {
	c.w.limit(ctx, "Claim")

	w := c.w
	if w.noWork || w.outcome != nil {
		return job.Assignment{}, durable.ErrNoWork
	}

	if !slices.Equal(req.Kinds, []durable.Kind{job.KindWriteBack}) || req.Owner == "" || req.Lease <= 0 {
		w.t.Errorf("Claim got %+v", req)
	}

	w.token++
	w.job.Phases[0].Claims++

	var a job.Assignment

	a.Job = w.job
	a.Job.Phases = slices.Clone(w.job.Phases)
	a.Claim.Job, a.Claim.Claim.Token = w.job.ID, w.token

	return a, nil
}

func (c claimer) Renew(ctx context.Context, pc job.PhaseClaim, _ time.Duration) (job.PhaseClaim, error) {
	c.w.limit(ctx, "Renew")

	switch {
	case ctx.Err() != nil:
		return pc, fmt.Errorf("renew: %w", ctx.Err())
	case c.w.leaseLost:
		return pc, job.ErrClaimLost
	case c.w.cancel:
		return pc, job.ErrCanceled
	}

	return pc, nil
}

func (c claimer) Release(_ context.Context, _ job.PhaseClaim, reason job.ReleaseReason) error {
	if reason != job.ReleaseGiveBack {
		c.w.t.Errorf("Release(%q)", reason)
	}

	c.w.released++

	return nil
}

func (c claimer) Postpone(_ context.Context, _ job.PhaseClaim, d time.Duration, why job.WaitReason) error {
	if why != job.WaitGitHostBudget || d <= 0 || d > job.MaxPostpone {
		c.w.t.Errorf("Postpone(%s, %q)", d, why)
	}

	c.w.postponed = append(c.w.postponed, d)
	c.w.job.Phases[0].Waits++

	return nil
}

func (c claimer) EndWithoutPush(
	_ context.Context, _ job.PhaseClaim, cause job.NoPushCause, message string,
) error {
	if c.w.intent == nil {
		c.w.t.Error("EndWithoutPush before BeginCommit")
	}

	c.w.noPush = cause
	if !c.w.cancel {
		c.w.outcome = &job.Outcome{
			LeaseLost: false, Succeeded: false, Message: message, ResourcesLeft: nil, UnstoredState: nil,
		}
	}

	return nil
}

func (c claimer) Finish(_ context.Context, _ job.PhaseClaim, o job.Outcome) error {
	if o.Succeeded && c.w.delivered == nil && c.w.job.Delivery == nil {
		c.w.t.Error("Finish succeeded before Delivered")
	}

	c.w.outcome = &o

	return nil
}

// recorder implements the methods that write-back uses. The embedded nil port
// makes each other call panic.
type recorder struct {
	job.Recorder

	w *delivery
}

func (r recorder) BeginCommit(ctx context.Context, _ job.PhaseClaim, in job.DeliveryIntent) error {
	r.w.limit(ctx, "BeginCommit")

	if err := in.Validate(); err != nil {
		r.w.t.Errorf("BeginCommit got an invalid intent: %v", err)
	}

	if r.w.cancel {
		return job.ErrCanceled
	}

	if r.w.intent != nil && *r.w.intent != in {
		return job.ErrConflict
	}

	r.w.intent = &in
	r.w.steps = append(r.w.steps, job.WriteBackStepCommit)

	if r.w.afterIntent != nil {
		r.w.afterIntent()
	}

	return nil
}

func (r recorder) BeginStep(ctx context.Context, _ job.PhaseClaim, name string) error {
	r.w.limit(ctx, "BeginStep")

	if r.w.cancel {
		return job.ErrCanceled
	}

	if name == job.WriteBackStepCommit {
		r.w.t.Error("the step commit began with no intent")
	}

	r.w.steps = append(r.w.steps, name)

	return nil
}

func (r recorder) EndStep(ctx context.Context, pc job.PhaseClaim, rec job.StepRecord) error {
	r.w.limit(ctx, "EndStep")

	if rec.Token != pc.Claim.Token || !slices.Contains(r.w.steps, rec.Name) {
		r.w.t.Errorf("EndStep(%+v) has no begin", rec)
	}

	return nil
}

func (r recorder) Delivered(ctx context.Context, _ job.PhaseClaim, d job.DeliveryResult) error {
	r.w.limit(ctx, "Delivered")

	if err := d.Validate(); err != nil {
		r.w.t.Errorf("Delivered got an invalid result: %v", err)
	}

	if r.w.job.Delivery != nil {
		return job.ErrConflict
	}

	if r.w.recordErr != nil {
		err := r.w.recordErr
		r.w.recordErr = nil

		return err
	}

	r.w.delivered = &d

	return nil
}
