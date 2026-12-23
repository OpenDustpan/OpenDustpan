package selfservicetest

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/job"
)

// testApplied proves that a store applies no revision that does not say how it
// was applied, in the revision and in the audit log, and that it keeps the
// facts.
func testApplied(t *testing.T, h Harness, f fixture) {
	t.Helper()

	s := submission(f, none(), selfservice.OperationCreate, "small")
	s.Revision.Applied = applied(workstation())

	if _, _, err := h.Requests.Submit(t.Context(), s, f.fence); !errors.Is(err, selfservice.ErrInvalid) {
		t.Errorf("Submit(an applied revision) = %v, want ErrInvalid", err)
	}

	req, _ := submit(t, h, submission(f, none(), selfservice.OperationCreate, "small"), f)

	silent := change(&req, selfservice.StateApplied)
	silent.Applied = nil

	early := change(&req, selfservice.StateRunning)
	early.Applied = applied(workstation())

	failed := change(&req, selfservice.StateFailed)
	failed.Applied = applied(workstation())

	good := change(&req, selfservice.StateApplied)
	facts := saying(changed()[0], good.Applied)

	for _, tc := range []struct {
		want    error
		name    string
		entries []audit.Entry
		c       *selfservice.RevisionChange
	}{
		{selfservice.ErrInvalid, "applied with no facts", facts, &silent},
		{selfservice.ErrInvalid, "running with facts", facts, &early},
		{selfservice.ErrInvalid, "failed with facts", facts, &failed},
		{audit.ErrInvalidEntry, "an entry with no facts", changed(), &good},
	} {
		if _, err := h.Requests.Change(t.Context(), *tc.c, f.fence, tc.entries); !errors.Is(err, tc.want) {
			t.Errorf("Change(%s) = %v, want %v", tc.name, err, tc.want)
		}
	}

	if got := get(t, h); got.Applied != 0 || got.Version != req.Version {
		t.Fatalf("Get() after the refused changes = %+v, want no applied revision", got)
	}

	mustChange(t, h, f, good)
	wantFacts(t, h, req.ID, workstation())

	// A second report of the end does not change who applied the revision.
	req = get(t, h)
	again := change(&req, selfservice.StateApplied)
	other := workstation()
	other.Subject = "mallory"
	again.Applied = applied(other)
	mustChange(t, h, f, again)
	wantFacts(t, h, req.ID, workstation())
}

func wantFacts(t *testing.T, h Harness, id selfservice.RequestID, want selfservice.AppliedFacts) {
	t.Helper()

	rev, err := h.Requests.Revision(t.Context(), id, 1)
	if err != nil || rev.Applied == nil || rev.Applied.Facts() != want {
		t.Errorf("Revision() = %+v, %v, want applied by %+v", rev, err, want)
	}
}

// testAppliedNoWrite proves that only the job of the revision can apply it with
// no state write, and never for a request in git.
func testAppliedNoWrite(t *testing.T, h Harness, f fixture) {
	t.Helper()

	own := noWrite("job-1")

	inGit := submission(f, none(), selfservice.OperationCreate, "small")
	inGit.Request.Ref.Name, inGit.Revision.Document.Name = "in-git", "in-git"
	inGit.Request.UnitName = "databases/in-git"
	inGit.Request.Unit = none().Unit
	inGit.Request.Home.Kind = selfservice.HomeGit

	req, _ := submit(t, h, inGit, f)
	closed := change(&req, selfservice.StateApplied)
	closed.Job, closed.JobVersion, closed.Applied = "job-1", 1, applied(own)

	_, err := h.Requests.Change(t.Context(), closed, f.fence, saying(changed()[0], closed.Applied))
	if !errors.Is(err, selfservice.ErrInvalid) {
		t.Errorf("Change(a request in git with no state write) = %v, want ErrInvalid", err)
	}

	served := submission(f, none(), selfservice.OperationCreate, "small")
	served.Request.Home = selfservice.Home{
		Kind: selfservice.HomeOpenDustpan, Connection: "", Repository: "", Ref: "", Delivery: "",
	}
	req, _ = submit(t, h, served, f)

	for _, id := range []job.ID{"", "job-2"} {
		c := change(&req, selfservice.StateApplied)
		c.Job, c.JobVersion, c.Applied = id, 1, applied(own)

		_, err := h.Requests.Change(t.Context(), c, f.fence, saying(changed()[0], c.Applied))
		if !errors.Is(err, selfservice.ErrInvalid) {
			t.Errorf("Change(no state write of another job than %q) = %v, want ErrInvalid", id, err)
		}
	}

	c := change(&req, selfservice.StateApplied)
	c.Job, c.JobVersion, c.Applied = "job-1", 1, applied(own)
	mustChange(t, h, f, c)
	wantFacts(t, h, req.ID, own)
}

func noWrite(id job.ID) selfservice.AppliedFacts {
	return selfservice.AppliedFacts{
		Version: "", Subject: "", PrincipalKind: "", Credential: "", TokenID: "", Job: id, NoWrite: true,
	}
}
