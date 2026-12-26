package jobtest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// executionSourceCases returns the cases of the execution settings: the retry of a start
// whose source changed, and the profile revision that a job fixed, at each claim.
func executionSourceCases() []suiteCase {
	return []suiteCase{
		{"execution: a retry with a changed source gives the first job", testRetryWithAChangedSource},
		{"execution: a job with no request hash compares its steps", testRetryWithNoHash},
		{"execution: the revision of the job decides each claim", testClaimRevision},
		{"execution: a check that cannot read the revision gives the phase back", testClaimRevisionUnreadable},
		{"execution: a revision retracted after a claim stops the takeover", testClaimRevisionTakeover},
	}
}

// The profile of the cases, the digest of its block, and its revisions.
const (
	suiteProfile   = "prf-0000000000000000000000000000000a"
	suiteDigest    = "sha256:abababababababababababababababababababababababababababababababab"
	firstRevision  = 1
	secondRevision = 2
	pinnedRevision = 7
)

// withRevision returns j with one step name and the evidence of revision.
func withRevision(t *testing.T, j *job.Job, name string, revision int) *job.Job {
	t.Helper()

	e, err := job.NewExecution(job.ProfileOrigin(suiteProfile, revision, suiteDigest), nil,
		job.DefaultOrigin())
	if err != nil {
		t.Fatalf("NewExecution = %v", err)
	}

	next := *j
	next.Spec = j.Spec.WithExecution(e)

	steps := append([]job.Step(nil), next.Spec.Steps...)
	if len(steps) > 0 {
		steps[0].Name = name
	}

	next.Spec.Steps = steps

	return &next
}

// testRetryWithAChangedSource creates a job twice with one key and one request hash. The
// second one has the steps and the evidence of a newer revision.
func testRetryWithAChangedSource(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	base := newJob(f.unit, job.OperationPlan, "start-1")
	base.RequestHash = hashA
	stored := create(t, h, f, withRevision(t, base, "one", firstRevision), nil)

	next := newJob(f.unit, job.OperationPlan, "start-1")
	next.RequestHash = hashA

	again, created, err := h.Jobs.Create(t.Context(), *withRevision(t, next, "two", secondRevision), nil, f.fence,
		[]audit.Entry{entry(f.unit, job.ActionUnitRunPlan)})
	if err != nil || created || again.ID != stored.ID {
		t.Fatalf("Create with a newer revision = %s, created %v, error %v; want the first job %s", again.ID, created,
			err, stored.ID)
	}

	if x := again.Spec.Execution(); x.StepsOrigin().Revision != 1 {
		t.Fatalf("the retry shows revision %d, want 1", x.StepsOrigin().Revision)
	}

	other := newJob(f.unit, job.OperationApply, "start-1")
	other.RequestHash = hashA

	_, _, err = h.Jobs.Create(t.Context(), *other, nil, f.fence,
		[]audit.Entry{entry(f.unit, job.ActionUnitRunPlan)})
	if !errors.Is(err, job.ErrKeyConflict) {
		t.Fatalf("Create of another operation = %v, want ErrKeyConflict", err)
	}
}

// testRetryWithNoHash creates two jobs with one key, no hash and other evidence. Without a
// hash the spec is all that names the request.
func testRetryWithNoHash(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	create(t, h, f, withRevision(t, newJob(f.unit, job.OperationPlan, "start-1"), "one", firstRevision), nil)

	_, _, err := h.Jobs.Create(
		t.Context(),
		*withRevision(t, newJob(f.unit, job.OperationPlan, "start-1"), "one", secondRevision),
		nil,
		f.fence,
		[]audit.Entry{entry(f.unit, job.ActionUnitRunPlan)},
	)
	if !errors.Is(err, job.ErrKeyConflict) {
		t.Fatalf("Create with no hash and other evidence = %v, want ErrKeyConflict", err)
	}
}

// switchRevisions is a job.RevisionCheck whose answer a case sets between its calls.
type switchRevisions struct {
	mu    sync.Mutex
	err   error
	asked []string
}

// Usable implements job.RevisionCheck.
func (s *switchRevisions) Usable(_ context.Context, ns namespace.Name, id string, revision int) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.asked = append(s.asked, fmt.Sprintf("%s/%s@%d", ns, id, revision))

	return s.err
}

func (s *switchRevisions) set(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.err = err
}

func revisionGone() error {
	return &job.ExecutionRefusedError{
		Reason: job.ExecutionPlanRevision, Source: job.SourceProfile, Version: "7", Detail: job.ReasonPlanRevision,
	}
}

// pinned stores a dispatched job on a new unit with the evidence of revision 7.
func pinned(t *testing.T, h Harness, f fixture, unit string) job.Job {
	t.Helper()

	u, err := h.Domain.CreateUnit(t.Context(), f.fence, "opentofu", unit)
	if err != nil {
		t.Fatalf("CreateUnit(%s) = %v", unit, err)
	}

	j := newJob(u, job.OperationPlan, "")
	j = withRevision(t, j, "plan", pinnedRevision)

	return create(t, h, fixture{fence: f.fence, unit: u}, j, dispatchOf(j))
}

func testClaimRevision(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	for i, tc := range []struct {
		name    string
		err     error
		noCheck bool
		refused bool
	}{
		{"a live revision", nil, false, false},
		{"a revision that is gone", revisionGone(), false, true},
		{"a claimer with no check", nil, true, true},
	} {
		check := &switchRevisions{mu: sync.Mutex{}, err: tc.err, asked: nil}

		c := job.NewClaimer(h.Jobs, h.Durable, h.Namespaces, NoGates{}, job.WithRevisionCheck(check))
		if tc.noCheck {
			c = job.NewClaimer(h.Jobs, h.Durable, h.Namespaces, NoGates{})
		}

		j := pinned(t, h, f, unitName(i))

		a, err := c.Claim(t.Context(), request(runnerOne, longRenew, runnerKind(&j)))

		if !tc.noCheck && (len(check.asked) == 0 || check.asked[0] != "acme/"+suiteProfile+"@7") {
			t.Fatalf("%s: asked for %v, want revision 7 of the profile", tc.name, check.asked)
		}

		if !tc.refused {
			if err != nil || a.Job.ID != j.ID {
				t.Fatalf("%s: Claim = %s, %v; want job %s", tc.name, a.Job.ID, err, j.ID)
			}

			continue
		}

		if !errors.Is(err, durable.ErrNoWork) {
			t.Fatalf("%s: Claim = %s, %v; want durable.ErrNoWork", tc.name, a.Job.ID, err)
		}

		checkRevisionRefusal(t, h, f, j.ID, tc.name)
	}
}

// checkRevisionRefusal checks that the job id failed with the reason of its revision and
// with one denied entry.
func checkRevisionRefusal(t *testing.T, h Harness, f fixture, id job.ID, name string) {
	t.Helper()

	got := jobOf(t, h, id)
	if got.State != job.StateFailed || got.Reason != job.ReasonPlanRevision {
		t.Fatalf("%s: job = %s, reason %q; want failed with the reason of the revision", name, got.State, got.Reason)
	}

	op, err := h.Durable.Get(t.Context(), durable.ID(got.Phases[0].Operation))
	if err != nil || op.State != durable.StateFailed {
		t.Fatalf("%s: operation = %s, %v; want failed", name, op.State, err)
	}

	entries := claimEntriesOf(t, h, f)
	entries = slices.DeleteFunc(entries, func(e audit.Entry) bool { return e.JobID != string(id) })

	if len(entries) != 1 || entries[0].Outcome != audit.OutcomeDenied || entries[0].Subject != history.ServerSubject ||
		entries[0].Version != strconv.Itoa(pinnedRevision) ||
		entries[0].Reason != "execution settings from profile: plan-revision" {
		t.Fatalf("%s: runner:claim entries of the job = %+v, want one denied entry of the server with the revision",
			name, entries)
	}
}

func testClaimRevisionUnreadable(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	check := &switchRevisions{mu: sync.Mutex{}, err: errGateStoreLines, asked: nil}
	logs := &rawLog{mu: sync.Mutex{}, values: nil}
	c := job.NewClaimer(h.Jobs, h.Durable, h.Namespaces, NoGates{}, job.WithRevisionCheck(check),
		job.WithClaimerLogger(slog.New(logs)))

	j := pinned(t, h, f, unitName(0))

	a, err := c.Claim(t.Context(), request(runnerOne, longRenew, runnerKind(&j)))
	if err == nil || errors.Is(err, durable.ErrNoWork) || a.Job.ID != "" || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("Claim = %s, %v; want an error with no detail and no phase", a.Job.ID, err)
	}

	logs.check(t, string(j.ID))

	if got := jobOf(t, h, j.ID); got.State == job.StateFailed || got.Phases[0].Claims != 0 {
		t.Fatalf("job = %s, %d claims; want not failed and no claim", got.State, got.Phases[0].Claims)
	}

	check.set(nil)

	if a, err = c.Claim(t.Context(), request(runnerOne, longRenew, runnerKind(&j))); err != nil || a.Job.ID != j.ID {
		t.Fatalf("Claim after the store recovers = %s, %v; want job %s", a.Job.ID, err, j.ID)
	}
}

func testClaimRevisionTakeover(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	check := &switchRevisions{mu: sync.Mutex{}, err: nil, asked: nil}
	c := job.NewClaimer(h.Jobs, h.Durable, h.Namespaces, NoGates{}, job.WithRevisionCheck(check))

	j := pinned(t, h, f, unitName(0))

	a, err := c.Claim(t.Context(), request(runnerOne, longRenew, runnerKind(&j)))
	if err != nil {
		t.Fatalf("first Claim = %v", err)
	}

	lapse(t, h, &a)
	check.set(revisionGone())

	ctx, cancel := context.WithTimeout(t.Context(), claimWait)
	defer cancel()

	for got := jobOf(t, h, j.ID); got.State != job.StateFailed; got = jobOf(t, h, j.ID) {
		if _, err = c.Claim(ctx, request(runnerTwo, time.Minute, runnerKind(&j))); err != nil &&
			!errors.Is(err, durable.ErrNoWork) {
			t.Fatalf("takeover Claim = %v, want durable.ErrNoWork", err)
		}

		if ctx.Err() != nil {
			t.Fatal("the takeover did not refuse the phase in time")
		}
	}

	if got := jobOf(t, h, j.ID); got.Reason != job.ReasonPlanRevision {
		t.Fatalf("reason = %q, want the reason of the revision", got.Reason)
	}
}
