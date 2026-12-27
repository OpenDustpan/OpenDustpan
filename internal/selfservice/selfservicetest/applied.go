package selfservicetest

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/quota"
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

	checkSecondReports(t, h, f)
	wantFacts(t, h, req.ID, workstation())
}

// checkSecondReports proves that a second report of an apply leaves the audit log
// as it is, unless it gives the same facts as the record in both places.
func checkSecondReports(t *testing.T, h Harness, f fixture) {
	t.Helper()

	req, before := get(t, h), entries(t, h)
	other := workstation()
	other.Subject, other.Version = "mallory", "sv-2"

	same, another, silent := change(&req, selfservice.StateApplied), change(&req, selfservice.StateApplied),
		change(&req, selfservice.StateApplied)
	another.Applied, silent.Applied = applied(other), nil

	forged := saying(changed()[0], same.Applied)
	forged[0].Changes = append(forged[0].Changes, audit.Change{
		Key: "apply-job", Old: nil, New: "job-9", Layer: "", TakesEffect: "",
	})

	for _, tc := range []struct {
		c       *selfservice.RevisionChange
		want    error
		name    string
		entries []audit.Entry
	}{
		{&another, selfservice.ErrConflict, "other facts", saying(changed()[0], another.Applied)},
		{&another, selfservice.ErrConflict, "other facts with the entry of the record", saying(changed()[0], same.Applied)},
		{&silent, selfservice.ErrInvalid, "no facts", saying(changed()[0], same.Applied)},
		{&same, audit.ErrInvalidEntry, "the entry of other facts", saying(changed()[0], another.Applied)},
		{&same, audit.ErrInvalidEntry, "an entry with no facts", changed()},
		{&same, audit.ErrInvalidEntry, "an entry with a forged job", forged},
	} {
		if _, err := h.Requests.Change(t.Context(), *tc.c, f.fence, tc.entries); !errors.Is(err, tc.want) {
			t.Errorf("Change(a second report with %s) = %v, want %v", tc.name, err, tc.want)
		}
	}

	if after := entries(t, h); len(after) != len(before) {
		t.Errorf("the refused reports appended %d entries, want 0", len(after)-len(before))
	}

	mustChange(t, h, f, same)

	if again := get(t, h); again.Version != req.Version {
		t.Errorf("the second report gave the request version %d, want %d", again.Version, req.Version)
	}

	after := entries(t, h)
	if len(after) != len(before)+1 {
		t.Fatalf("the second report appended %d entries, want 1", len(after)-len(before))
	}

	if err := selfservice.CheckAppliedEntry(after[len(after)-1:], same.Applied); err != nil {
		t.Errorf("the stored entry of the second report = %+v, %v, want the facts", after[len(after)-1], err)
	}
}

// testAppliedEntryOfOthers proves that no other write says how a revision was
// applied.
func testAppliedEntryOfOthers(t *testing.T, h Harness, f fixture) {
	t.Helper()

	claim := saying(changed()[0], applied(workstation()))

	s := submission(f, none(), selfservice.OperationCreate, "small")
	s.Audit = claim

	if _, _, err := h.Requests.Submit(t.Context(), s, f.fence); !errors.Is(err, audit.ErrInvalidEntry) {
		t.Errorf("Submit(an entry of an apply) = %v, want ErrInvalidEntry", err)
	}

	s = submission(f, none(), selfservice.OperationCreate, "small")
	s.Revision.Deadline = time.Now().UTC().Add(time.Hour)
	req, rev := submit(t, h, s, f)
	before := len(entries(t, h))

	_, err := h.Requests.Extend(t.Context(), selfservice.DeadlineChange{
		Ref: req.Ref, Deadline: rev.Deadline.Add(quota.ReservationGrace), Number: 1, Version: req.Version,
	}, f.fence, claim)
	if !errors.Is(err, audit.ErrInvalidEntry) {
		t.Errorf("Extend(an entry of an apply) = %v, want ErrInvalidEntry", err)
	}

	for range 2 {
		c := change(&req, selfservice.StateFailed)

		if _, err := h.Requests.Change(t.Context(), c, f.fence, claim); !errors.Is(err, audit.ErrInvalidEntry) {
			t.Errorf("Change(failed, an entry of an apply) = %v, want ErrInvalidEntry", err)
		}

		// The second time, the revision ended and has no record.
		withFacts := c
		withFacts.Applied = applied(workstation())

		_, err := h.Requests.Change(t.Context(), withFacts, f.fence, changed())
		if !errors.Is(err, selfservice.ErrInvalid) {
			t.Errorf("Change(failed, with facts) = %v, want ErrInvalid", err)
		}

		if after := len(entries(t, h)); after != before {
			t.Errorf("the refused entries of an apply: %d stored, want 0", after-before)
		}

		mustChange(t, h, f, c)

		req, before = get(t, h), before+1
	}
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

	refuseOtherJob(t, h, f, &req)

	c := change(&req, selfservice.StateApplied)
	c.Job, c.JobVersion, c.Applied = "job-1", 1, applied(own)
	mustChange(t, h, f, c)
	wantFacts(t, h, req.ID, own)
}

// refuseOtherJob proves that a record with a cause cannot name another job than
// the one of the revision, for a request that only its own job applies.
func refuseOtherJob(t *testing.T, h Harness, f fixture, req *selfservice.Request) {
	t.Helper()

	var kept selfservice.AppliedFacts

	kept.Job = "job-2"

	other, err := selfservice.NewUnrecorded(selfservice.ApplyCauseConflict, kept)
	if err != nil {
		t.Fatalf("NewUnrecorded() = %v, want nil", err)
	}

	c := change(req, selfservice.StateApplied)
	c.Job, c.JobVersion, c.Applied = "job-1", 1, other

	_, err = h.Requests.Change(t.Context(), c, f.fence, saying(changed()[0], other))
	if !errors.Is(err, selfservice.ErrInvalid) {
		t.Errorf("Change(a cause with another job) = %v, want ErrInvalid", err)
	}
}

func noWrite(id job.ID) selfservice.AppliedFacts {
	return selfservice.AppliedFacts{
		Version:       "",
		Subject:       "",
		PrincipalKind: "",
		Credential:    "",
		TokenID:       "",
		Bootstrap:     false,
		Job:           id,
		NoWrite:       true,
	}
}

// testUnrecorded proves that a change with a cause in place of the writer applies
// the revision, and that the store keeps the cause and the state version.
func testUnrecorded(t *testing.T, h Harness, f fixture) {
	t.Helper()

	facts := workstation()
	facts.PrincipalKind = "robot"

	a := selfservice.RecordApplied(selfservice.HomeGit, facts)
	rev := applyAs(t, h, f, a)

	if rev.Applied == nil || rev.Applied.Cause() != selfservice.ApplyCauseKind || *rev.Applied != *a ||
		rev.Applied.Facts().Version != facts.Version {
		t.Errorf("Revision() applied = %+v, want the cause %s and the version", rev.Applied, selfservice.ApplyCauseKind)
	}
}

// testBootstrapApplied proves that the store keeps the bootstrap administrator as
// a kind of its own.
func testBootstrapApplied(t *testing.T, h Harness, f fixture) {
	t.Helper()

	facts := workstation()
	facts.Subject, facts.PrincipalKind, facts.TokenID, facts.Bootstrap = "admin", "", "", true

	rev := applyAs(t, h, f, selfservice.RecordApplied(selfservice.HomeGit, facts))
	if rev.Applied == nil || rev.Applied.Facts() != facts ||
		rev.Applied.PrincipalKind() != selfservice.ApplyKindBootstrap {
		t.Errorf("Revision() applied = %+v, want %+v", rev.Applied, facts)
	}
}

// applyAs applies the first revision of a new request as a, with a in the entry,
// and returns the stored revision.
func applyAs(t *testing.T, h Harness, f fixture, a *selfservice.Applied) selfservice.Revision {
	t.Helper()

	req, _ := submit(t, h, submission(f, none(), selfservice.OperationCreate, "small"), f)
	c := change(&req, selfservice.StateApplied)
	c.Applied = a

	if _, err := h.Requests.Change(t.Context(), c, f.fence, changed()); !errors.Is(err, audit.ErrInvalidEntry) {
		t.Errorf("Change(an entry that does not say how) = %v, want ErrInvalidEntry", err)
	}

	mustChange(t, h, f, c)

	if got := get(t, h); got.Applied != 1 {
		t.Errorf("Get() = %+v, want revision 1 applied", got)
	}

	rev, err := h.Requests.Revision(t.Context(), req.ID, 1)
	if err != nil {
		t.Fatalf("Revision() = %v, want nil", err)
	}

	return rev
}
