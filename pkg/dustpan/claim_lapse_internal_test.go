package dustpan

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

var errLapseRead = errors.New("the store does not answer")

// lapseNow returns the time of the clock of the lapse tests.
func lapseNow() time.Time { return time.UnixMilli(1_700_000_000_000).UTC() }

// fakeLapseJobs holds jobs by ID, or fails every read.
type fakeLapseJobs struct {
	jobs map[job.ID]job.Job
	err  map[job.ID]error
}

func (f fakeLapseJobs) Get(_ context.Context, id job.ID) (job.Job, error) {
	if err := f.err[id]; err != nil {
		return job.Job{}, err
	}

	j, ok := f.jobs[id]
	if !ok {
		return job.Job{}, fmt.Errorf("job %s: %w", id, job.ErrNotFound)
	}

	return j, nil
}

// fakeLapseOps holds durable operations by ID, or fails every read.
type fakeLapseOps struct {
	ops map[durable.ID]durable.Operation
	err map[durable.ID]error
}

func (f fakeLapseOps) Get(_ context.Context, id durable.ID) (durable.Operation, error) {
	if err := f.err[id]; err != nil {
		return durable.Operation{}, err
	}

	op, ok := f.ops[id]
	if !ok {
		return durable.Operation{}, fmt.Errorf("operation %s: %w", id, durable.ErrNotFound)
	}

	return op, nil
}

// lapseJob returns a running job of the namespace nsID whose current phase
// has the operation op.
func lapseJob(id string, nsID namespace.ID, op string) job.Job {
	var j job.Job

	j.ID = job.ID(id)
	j.NamespaceID = nsID
	j.State = job.StateRunning
	var phase job.Phase

	phase.Kind = job.PhaseApply
	phase.Operation = op
	j.Phases = []job.Phase{phase}
	j.Current = 0

	return j
}

// lapseOp returns a running operation whose claim expires at expires.
func lapseOp(id string, expires time.Time) durable.Operation {
	var op durable.Operation

	op.ID = durable.ID(id)
	op.State = durable.StateRunning
	op.Claim = durable.Claim{Operation: durable.ID(id), Owner: "runner-1", Token: 1, ExpiresAt: expires}

	return op
}

// lapseWorld registers one job claim for each job ID and builds the step that
// ends the lapsed claims over the fakes.
type lapseWorld struct {
	*sweepWorld

	lapsed *lapsedClaims
}

func newLapseWorld(t *testing.T, nsID namespace.ID, jobs fakeLapseJobs, ops fakeLapseOps, ids ...string) *lapseWorld {
	t.Helper()

	w := newSweepWorld(t, 0)
	w.ns.ID = nsID

	for i, id := range ids {
		req := &workspace.RegisterClaimRequest{
			ViaJobToken: false, WorkspaceID: w.ws, Base: "sv-acme",
			Addresses: []string{fmt.Sprintf("aws_instance.j%03d", i)}, Replace: false,
			Principal: "ada", JobID: id, Trigger: "", Audit: sweepAudit(w.fence),
		}
		if _, err := w.registry.Register(t.Context(), req, w.fence); err != nil {
			t.Fatalf("register the claim of %s: %v", id, err)
		}
	}

	return &lapseWorld{sweepWorld: w, lapsed: &lapsedClaims{
		claims: w.registry, jobs: jobs, operations: ops, now: lapseNow,
		logger: slog.New(slog.DiscardHandler), mu: sync.Mutex{}, after: map[namespace.Name]string{},
	}}
}

// stateOf returns the state of the claim of the job id.
func (w *lapseWorld) stateOf(t *testing.T, id string) workspace.ClaimState {
	t.Helper()

	list, err := w.registry.List(t.Context(), w.ws)
	if err != nil {
		t.Fatalf("list: %v", err)
	}

	for i := range list {
		if list[i].JobID == id {
			return list[i].State
		}
	}

	t.Fatalf("no claim of job %s", id)

	return ""
}

// endReason returns the reason of the audit entry by the server that ended
// the claim of the job id, or the empty text.
func (w *lapseWorld) endReason(t *testing.T, id string) string {
	t.Helper()

	listing, err := w.backend.List(t.Context(), w.fence.Namespace, audit.Page{Size: 0, Before: 0})
	if err != nil {
		t.Fatalf("audit list: %v", err)
	}

	for i := range listing.Entries {
		e := &listing.Entries[i]
		if e.JobID == id && strings.HasPrefix(e.Reason, "claim ended: ") {
			return strings.TrimPrefix(e.Reason, "claim ended: ")
		}
	}

	return ""
}

// TestLapsedClaimsEndTheClaimsOfJobsWithNoLiveRun sends each state of a job and
// of its operation straight to the step. A claim ends, with an audit entry that
// names the cause, only when the run of its job is not live. A claim whose job
// or operation the step cannot read stays.
func TestLapsedClaimsEndTheClaimsOfJobsWithNoLiveRun(t *testing.T) {
	t.Parallel()

	const nsID = namespace.ID("ns-acme")

	live, expired := lapseNow().Add(time.Minute), lapseNow().Add(-time.Second)

	terminal := lapseJob("job-terminal", nsID, "op-live")
	terminal.State = job.StateFailed

	noPhase := lapseJob("job-no-phase", nsID, "")
	noPhase.Current = 3

	pending := lapseOp("op-pending", live)
	pending.State = durable.StatePending

	noOwner := lapseOp("op-no-owner", live)
	noOwner.Claim.Owner = ""

	jobs := fakeLapseJobs{jobs: map[job.ID]job.Job{
		"job-live":        lapseJob("job-live", nsID, "op-live"),
		"job-expired":     lapseJob("job-expired", nsID, "op-expired"),
		"job-at-expiry":   lapseJob("job-at-expiry", nsID, "op-at-expiry"),
		"job-pending":     lapseJob("job-pending", nsID, "op-pending"),
		"job-no-owner":    lapseJob("job-no-owner", nsID, "op-no-owner"),
		"job-no-op":       lapseJob("job-no-op", nsID, ""),
		"job-op-missing":  lapseJob("job-op-missing", nsID, "op-missing"),
		"job-op-error":    lapseJob("job-op-error", nsID, "op-error"),
		"job-terminal":    terminal,
		"job-no-phase":    noPhase,
		"job-other-ns":    lapseJob("job-other-ns", "ns-other", "op-live"),
		"job-read-damage": lapseJob("job-read-damage", nsID, "op-live"),
	}, err: map[job.ID]error{
		"job-read-error":  errLapseRead,
		"job-read-damage": fmt.Errorf("decode: %w", job.ErrDamaged),
	}}
	ops := fakeLapseOps{ops: map[durable.ID]durable.Operation{
		"op-live":      lapseOp("op-live", live),
		"op-expired":   lapseOp("op-expired", expired),
		"op-at-expiry": lapseOp("op-at-expiry", lapseNow()),
		"op-pending":   pending,
		"op-no-owner":  noOwner,
	}, err: map[durable.ID]error{"op-error": errLapseRead}}

	cases := []struct {
		job   string
		state workspace.ClaimState
		cause string
	}{
		{"job-live", workspace.ClaimAccepted, ""},
		{"job-expired", workspace.ClaimEnded, workspace.ClaimEndedByLostRun},
		{"job-at-expiry", workspace.ClaimEnded, workspace.ClaimEndedByLostRun},
		{"job-pending", workspace.ClaimEnded, workspace.ClaimEndedByLostRun},
		{"job-no-owner", workspace.ClaimEnded, workspace.ClaimEndedByLostRun},
		{"job-no-op", workspace.ClaimEnded, workspace.ClaimEndedByLostRun},
		{"job-op-missing", workspace.ClaimEnded, workspace.ClaimEndedByLostRun},
		{"job-no-phase", workspace.ClaimEnded, workspace.ClaimEndedByLostRun},
		{"job-other-ns", workspace.ClaimEnded, workspace.ClaimEndedByLostRun},
		{"job-terminal", workspace.ClaimEnded, workspace.ClaimEndedByJob},
		{"job-unknown", workspace.ClaimEnded, workspace.ClaimEndedByJob},
		{"job-op-error", workspace.ClaimAccepted, ""},
		{"job-read-error", workspace.ClaimAccepted, ""},
		{"job-read-damage", workspace.ClaimAccepted, ""},
	}

	ids := make([]string, len(cases))
	for i := range cases {
		ids[i] = cases[i].job
	}

	w := newLapseWorld(t, nsID, jobs, ops, ids...)

	if n := w.lapsed.endIn(t.Context(), &w.ns, 100); n != 10 {
		t.Errorf("claims ended = %d, want 10", n)
	}

	for _, c := range cases {
		if got := w.stateOf(t, c.job); got != c.state {
			t.Errorf("claim of %s = %s, want %s", c.job, got, c.state)
		}

		if got := w.endReason(t, c.job); got != c.cause {
			t.Errorf("end cause of the claim of %s = %q, want %q", c.job, got, c.cause)
		}
	}
}

// TestLapsedClaimsKeepTheBudgetAndPage proves that a run ends at most the
// budget, and that the reads go page by page over the jobs: the next run starts
// after the last job of the page, and the run after the last page starts
// again at the first job.
func TestLapsedClaimsKeepTheBudgetAndPage(t *testing.T) {
	t.Parallel()

	ids := make([]string, claimJobsPerPage+5)
	for i := range ids {
		ids[i] = fmt.Sprintf("job-%04d", i)
	}

	w := newLapseWorld(t, "", fakeLapseJobs{jobs: nil, err: nil}, fakeLapseOps{ops: nil, err: nil}, ids...)

	if n := w.lapsed.endIn(t.Context(), &w.ns, 0); n != 0 {
		t.Fatalf("claims ended with no budget = %d, want 0", n)
	}

	if n := w.lapsed.endIn(t.Context(), &w.ns, 3); n != 3 {
		t.Fatalf("claims ended with a budget of 3 = %d, want 3", n)
	}

	if got := w.lapsed.cursor(w.ns.Name); got != ids[claimJobsPerPage-1] {
		t.Fatalf("cursor after a full page = %q, want %q", got, ids[claimJobsPerPage-1])
	}

	if n := w.lapsed.endIn(t.Context(), &w.ns, 100); n != 5 {
		t.Fatalf("claims ended on the last page = %d, want 5", n)
	}

	if got := w.lapsed.cursor(w.ns.Name); got != "" {
		t.Fatalf("cursor after the last page = %q, want none", got)
	}

	if n := w.lapsed.endIn(t.Context(), &w.ns, 1000); n != claimJobsPerPage-3 {
		t.Fatalf("claims ended when the reads start again = %d, want %d", n, claimJobsPerPage-3)
	}

	if got := w.accepted(t); got != 0 {
		t.Fatalf("accepted claims at the end = %d, want 0", got)
	}
}

// failingReleaser fails each list or each release.
type failingReleaser struct {
	listErr, releaseErr error
	released            atomic.Int64
}

func (f *failingReleaser) ClaimJobs(context.Context, namespace.Name, string, int) ([]string, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}

	return []string{"job-1", "job-2"}, nil
}

func (f *failingReleaser) ReleaseByJob(context.Context, namespace.Fence, string, string, time.Time) (int, error) {
	f.released.Add(1)

	return 0, f.releaseErr
}

// TestLapsedClaimsSurviveStoreFailures proves that a failed list ends nothing
// and a failed release goes on with the next job and counts no end.
func TestLapsedClaimsSurviveStoreFailures(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name         string
		releaser     *failingReleaser
		wantReleases int64
	}{
		{"list fails", &failingReleaser{listErr: errLapseRead, releaseErr: nil, released: atomic.Int64{}}, 0},
		{"release fails", &failingReleaser{listErr: nil, releaseErr: errLapseRead, released: atomic.Int64{}}, 2},
	} {
		l := &lapsedClaims{
			claims: c.releaser, jobs: fakeLapseJobs{jobs: nil, err: nil}, operations: fakeLapseOps{ops: nil, err: nil},
			now: lapseNow, logger: slog.New(slog.DiscardHandler), mu: sync.Mutex{},
			after: map[namespace.Name]string{},
		}

		ns := namespace.Namespace{
			CreatedAt: time.Time{}, ID: "", Name: "acme", PrimaryInstallation: "",
			Overrides: namespace.Overrides{Forced: false, Unlocked: false}, FailoverVersion: 1,
		}

		if n := l.endIn(t.Context(), &ns, 10); n != 0 {
			t.Errorf("%s: claims ended = %d, want 0", c.name, n)
		}

		if got := c.releaser.released.Load(); got != c.wantReleases {
			t.Errorf("%s: releases = %d, want %d", c.name, got, c.wantReleases)
		}
	}
}

// TestClaimSweeperEndsLapsedJobClaims proves that the scheduled run calls the
// step and counts its ends against the budget of the run.
func TestClaimSweeperEndsLapsedJobClaims(t *testing.T) {
	t.Parallel()

	w := newLapseWorld(t, "", fakeLapseJobs{jobs: nil, err: nil}, fakeLapseOps{ops: nil, err: nil},
		"job-1", "job-2", "job-3")

	s := w.sweeper(fakeSweepNamespaces{list: []namespace.Namespace{w.ns}, err: nil}, 2)
	s.lapsed = w.lapsed

	s.sweepOnce(t.Context())

	if got := w.accepted(t); got != 1 {
		t.Fatalf("accepted claims after a run with a budget of 2 = %d, want 1", got)
	}

	s.sweepOnce(t.Context())

	if got := w.accepted(t); got != 0 {
		t.Fatalf("accepted claims after the next run = %d, want 0", got)
	}
}
