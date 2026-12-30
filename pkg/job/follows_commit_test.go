package job_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// newCodeFollows returns an automatic start of a unit whose settings name a branch.
func newCodeFollows(t *testing.T, opts ...rigOption) (*followsFixture, *codePorts) {
	t.Helper()

	p := newCodePorts(branchHead(), nil)

	at := p.install(func(*job.StartRequest) job.Location {
		return job.Location{Connection: "gh-1", Repository: "acme/infra", Ref: "main", Directory: "", Revision: ""}
	})

	return newFollows(t, append([]rigOption{at}, opts...)...), p
}

// TestFollowsStartFixesTheCommit proves that an automatic start stores the commit of
// the branch and links one source snapshot.
func TestFollowsStartFixesTheCommit(t *testing.T) {
	t.Parallel()

	x, p := newCodeFollows(t)

	j, created, err := job.StartFollows(t.Context(), x.svc, x.admission)
	if err != nil || !created || len(p.fetched) != 1 {
		t.Fatalf("start = created %v, %d snapshots, %v", created, len(p.fetched), err)
	}

	if j.Spec.Location.Revision != headCommit || j.Spec.RevisionSource() != job.RevisionBranch {
		t.Errorf("the job has the commit %q from %q", j.Spec.Location.Revision, j.Spec.RevisionSource())
	}
}

// TestFollowsRetryKeepsTheCommit proves that a retry of an automatic start gives the
// same job with no call to the Git host, and that a new service with the same subject
// gets a conflict and not that job.
func TestFollowsRetryKeepsTheCommit(t *testing.T) {
	t.Parallel()

	x, p := newCodeFollows(t)

	first, _, err := job.StartFollows(t.Context(), x.svc, x.admission)
	if err != nil {
		t.Fatalf("start = %v", err)
	}

	p.resolve = func(context.Context) (commit, error) { return commit{ID: nextCommit, Branch: true}, nil }

	again, created, err := job.StartFollows(t.Context(), x.svc, x.admission)
	if err != nil || created || again.ID != first.ID || again.Spec.Location.Revision != headCommit {
		t.Errorf("retry = %s at %q, created %v, %v; want the first job", again.ID, again.Spec.Location.Revision,
			created, err)
	}

	// A restored job can have a different starter under the same key.
	for key, saved := range p.keys {
		saved.StartedByID = "prn-old"
		p.keys[key] = saved
	}

	mismatch, _, err := job.StartFollows(t.Context(), x.svc, x.admission)
	if !errors.Is(err, job.ErrKeyConflict) || mismatch.ID != "" {
		t.Errorf("a stored job with a different starter = %q, %v; want ErrKeyConflict", mismatch.ID, err)
	}

	// Namespace service subjects include their ID. A changed ID with
	// the former subject fails validation before the key lookup.
	x.service.ID, x.ids.id, x.row.RunAsID = "prn-new", "prn-new", "prn-new"
	x.admission.Expected = x.row

	other, _, err := job.StartFollows(t.Context(), x.svc, x.admission)
	if !errors.Is(err, identity.ErrDenied) || other.ID != "" {
		t.Errorf("a new service with the subject = the job %q, %v; want ErrDenied", other.ID, err)
	}

	if len(p.asked) != 1 {
		t.Errorf("%d calls to the Git host, want 1", len(p.asked))
	}
}

// TestFollowsStartChecksAfterTheGitHost proves that a trigger that a person turns off
// while the Git host answers starts no job.
//
// Guard under test: checkStartWrite, which reads the evidence again before the write.
func TestFollowsStartChecksAfterTheGitHost(t *testing.T) {
	t.Parallel()

	x, p := newCodeFollows(t)
	p.resolve = func(context.Context) (commit, error) {
		x.row.Enabled = false

		return branchHead(), nil
	}

	_, created, err := job.StartFollows(t.Context(), x.svc, x.admission)
	if !errors.Is(err, identity.ErrDenied) || created || len(p.asked) != 1 || len(x.store.creates) != 0 {
		t.Errorf("start = created %v, %v, with %d writes; want ErrDenied and no write", created, err,
			len(x.store.creates))
	}
}
