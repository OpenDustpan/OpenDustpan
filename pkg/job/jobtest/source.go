package jobtest

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/source"
)

// The commits of the source cases.
const (
	commitA = "0123456789abcdef0123456789abcdef01234567"
	commitB = "89abcdef0123456789abcdef0123456789abcdef"
)

// sourceCases returns the cases of a job whose code the server fetches, and of
// the lookup of a job by its key. The harness does not give the source snapshots,
// so the cases read the job alone.
func sourceCases() []suiteCase {
	return []suiteCase{
		{"a key names its job in its namespace alone", testJobOfKey},
		{"create with a source keeps the commit and how the server got it", testCreateWithSource},
		{"a retry with a source gives the first commit of the ref", testSourceRetry},
		{"another named commit under a key conflicts", testSourceNamedCommitConflict},
		{"create with a source refuses a location with no fetch", testSourceLocation},
	}
}

func testJobOfKey(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	stored := create(t, h, f, newJob(f.unit, job.OperationPlan, "start-1"), nil)
	ns := f.unit.Namespace()

	got, found, err := h.Jobs.JobOfKey(t.Context(), ns, "start-1")
	if err != nil || !found || got.ID != stored.ID {
		t.Fatalf("JobOfKey = %s, %v, %v; want the job %s", got.ID, found, err, stored.ID)
	}

	if _, found, err := h.Jobs.JobOfKey(t.Context(), ns, "start-2"); err != nil || found {
		t.Errorf("JobOfKey of an unknown key = %v, %v; want no job", found, err)
	}

	if _, found, err := h.Jobs.JobOfKey(t.Context(), ns, ""); err != nil || found {
		t.Errorf("JobOfKey of no key = %v, %v; want no job", found, err)
	}

	if _, found, err := h.Jobs.JobOfKey(t.Context(), ns+"-other", "start-1"); err != nil || found {
		t.Errorf("JobOfKey in another namespace = %v, %v; want no job", found, err)
	}
}

// sourceJob returns a job on commit with the source from of the commit.
func sourceJob(t *testing.T, f fixture, commit string, from job.RevisionSource) *job.Job {
	t.Helper()

	j := newJob(f.unit, job.OperationPlan, "start-1")
	j.RequestHash = hashA
	j.Spec.Location.Revision = commit

	spec, err := j.Spec.WithRevisionSource(from)
	if err != nil {
		t.Fatalf("WithRevisionSource: %v", err)
	}

	j.Spec = spec

	return j
}

func createWithSource(t *testing.T, h Harness, f fixture, j *job.Job) (job.Job, bool, error) {
	t.Helper()

	return h.Jobs.CreateWithSource(t.Context(), &job.SourceWrite{
		Job: j, Dispatch: nil, Fence: f.fence, Entries: []audit.Entry{entry(f.unit, job.ActionUnitRunPlan)},
		Filter: source.Filter{Submodules: nil, LargeFiles: nil, FailOnDenied: false, ProtectedBranches: nil},
	})
}

func testCreateWithSource(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	stored, created, err := createWithSource(t, h, f, sourceJob(t, f, commitA, job.RevisionBranch))
	if err != nil || !created {
		t.Fatalf("CreateWithSource = created %v, error %v", created, err)
	}

	got, err := h.Jobs.Get(t.Context(), stored.ID)
	if err != nil || got.Spec.Location.Revision != commitA || got.Spec.RevisionSource() != job.RevisionBranch {
		t.Errorf("Get = commit %q from %q, error %v; want %s from branch", got.Spec.Location.Revision,
			got.Spec.RevisionSource(), err, commitA)
	}
}

// testSourceRetry proves that a second start with the key gives the first job
// after the ref got another commit.
func testSourceRetry(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	first, _, err := createWithSource(t, h, f, sourceJob(t, f, commitA, job.RevisionBranch))
	if err != nil {
		t.Fatalf("CreateWithSource: %v", err)
	}

	again, created, err := createWithSource(t, h, f, sourceJob(t, f, commitB, job.RevisionBranch))
	if err != nil || created || again.ID != first.ID || again.Spec.Location.Revision != commitA {
		t.Errorf("a retry = %s on %q, created %v, error %v; want the first job", again.ID,
			again.Spec.Location.Revision, created, err)
	}
}

func testSourceNamedCommitConflict(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	if _, _, err := createWithSource(t, h, f, sourceJob(t, f, commitA, job.RevisionRequest)); err != nil {
		t.Fatalf("CreateWithSource: %v", err)
	}

	_, _, err := createWithSource(t, h, f, sourceJob(t, f, commitB, job.RevisionRequest))
	if !errors.Is(err, job.ErrKeyConflict) {
		t.Errorf("another commit under the key = %v, want ErrKeyConflict", err)
	}
}

func testSourceLocation(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	for name, change := range map[string]func(l *job.Location){
		"no connection": func(l *job.Location) { l.Connection = "" },
		"no repository": func(l *job.Location) { l.Repository = "" },
		"a branch":      func(l *job.Location) { l.Revision = mainRef },
		"a short ID":    func(l *job.Location) { l.Revision = commitA[:7] },
	} {
		j := sourceJob(t, f, commitA, job.RevisionBranch)
		change(&j.Spec.Location)

		if _, _, err := createWithSource(t, h, f, j); !errors.Is(err, job.ErrInvalid) {
			t.Errorf("%s: CreateWithSource = %v, want ErrInvalid", name, err)
		}

		if _, err := h.Jobs.Get(t.Context(), j.ID); !errors.Is(err, job.ErrNotFound) {
			t.Errorf("%s: Get = %v, want ErrNotFound", name, err)
		}
	}
}
