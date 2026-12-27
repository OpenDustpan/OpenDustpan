package requesttest

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// write returns the final state write of the job job-1 on the unit of the
// request.
func write(h *Harness) selfservice.StateWrite {
	return selfservice.StateWrite{
		Unit: h.Unit, Version: "sv-1", Job: "job-1", Subject: "runner-1", PrincipalKind: audit.PrincipalKindWorkload,
		Credential: identity.CredentialJobToken, TokenID: "tok-1", Bootstrap: false, Succeeded: true, Owned: true,
	}
}

// running stores a create with the unit of the harness and the job job-1, in
// state.
func running(t *testing.T, h *Harness, state selfservice.RevisionState) selfservice.Request {
	t.Helper()

	s := create(name)
	s.Request.Unit = h.Unit
	req, _ := submit(t, h, s)

	c := move(&req, state)
	c.Job, c.JobVersion = "job-1", 3

	return change(t, h, c)
}

func states(t *testing.T, h *Harness) int {
	t.Helper()

	n, err := h.Count(t.Context(), "unit_state")
	if err != nil {
		t.Fatalf("count the states: %v", err)
	}

	return n
}

// testStateWriteOfOthers proves that only the state write of the job of the
// revision applies it. Each other state write commits and changes no request.
func testStateWriteOfOthers(t *testing.T, h *Harness) {
	t.Helper()

	req := running(t, h, selfservice.StateRunning)
	before := count(t, h)

	for what, edit := range map[string]func(w *selfservice.StateWrite){
		"a person": func(w *selfservice.StateWrite) {
			w.Job, w.Subject, w.PrincipalKind = "", "alice", audit.PrincipalKindPerson
		},
		"another job": func(w *selfservice.StateWrite) { w.Job = "job-2" },
		"another job with facts that cannot be recorded": func(w *selfservice.StateWrite) {
			w.Job, w.PrincipalKind, w.Version = "job-2", "robot", ""
		},
		"no job with facts that cannot be recorded": func(w *selfservice.StateWrite) { w.Job, w.PrincipalKind = "", "robot" },
		"an access token that names the job": func(w *selfservice.StateWrite) {
			w.Credential = identity.CredentialAccessToken
		},
		"no credential that names the job": func(w *selfservice.StateWrite) { w.Credential = "" },
		"a failed apply":                   func(w *selfservice.StateWrite) { w.Succeeded = false },
		"a unit of no one":                 func(w *selfservice.StateWrite) { w.Unit = h.OtherUnit },
		"an unowned answer":                func(w *selfservice.StateWrite) { w.Owned = false },
	} {
		w := write(h)
		edit(&w)

		if applied, err := h.StateWrite(t.Context(), h.Fence, &w); err != nil || applied {
			t.Errorf("state write of %s = %v, %v, want no mark", what, applied, err)
		}
	}

	if after := count(t, h); after != before || get(t, h, name).Version != req.Version {
		t.Errorf("rows after the state writes of others = %+v, want %+v", after, before)
	}

	if states(t, h) != 2 {
		t.Errorf("%d units have state, want the 2 units of the writes", states(t, h))
	}

	checkGitWithoutJob(t, h, &req)
}

// A Git revision and a write can both have an empty job ID. Equality of
// those IDs is no proof that the write belongs to the revision.
func checkGitWithoutJob(t *testing.T, h *Harness, previous *selfservice.Request) {
	t.Helper()

	req, _ := submit(t, h, fromGit(previous))
	req = change(t, h, move(&req, selfservice.StateAwaitingState))
	rev, readErr := h.Requests(nil).Revision(t.Context(), req.ID, req.Last)
	if readErr != nil || rev.State != selfservice.StateAwaitingState || rev.Job != "" ||
		rev.Commit != commit || req.Unit != h.Unit {
		t.Fatal("want a Git revision with a commit and an owned unit, waiting for state without a job")
	}

	before := count(t, h)
	w := write(h)
	w.Job = ""

	if marked, err := h.StateWrite(t.Context(), h.Fence, &w); err != nil || marked {
		t.Fatalf("state write without a job = %t, %v, want false and no error", marked, err)
	}

	got, err := h.Requests(nil).Revision(t.Context(), req.ID, rev.Number)
	if err != nil || !reflect.DeepEqual(got, rev) || !reflect.DeepEqual(get(t, h, name), req) {
		t.Errorf("state write without a job changed the Git request or revision: %v", err)
	}

	if count(t, h) != before {
		t.Error("state write without a job changed the request, quota, operation or audit counts")
	}
}

// testStateWriteApplies proves that the state write of the job applies the
// revision once, with one entry that names the principal, the state version,
// the request and the revision.
func testStateWriteApplies(t *testing.T, h *Harness) {
	t.Helper()

	req := running(t, h, selfservice.StateRunning)
	before := count(t, h)
	w := write(h)

	if applied, err := h.StateWrite(t.Context(), h.Fence, &w); err != nil || !applied {
		t.Fatalf("state write of the job = %v, %v, want a mark", applied, err)
	}

	checkMarked(t, h, &req)

	before.entries++
	before.operations++

	if after := count(t, h); after != before {
		t.Errorf("rows = %+v, want one entry and the quota operation of the create, %+v", after, before)
	}

	checkMarkEntry(t, h, &req)

	if applied, err := h.StateWrite(t.Context(), h.Fence, &w); err != nil || applied {
		t.Errorf("second state write = %v, %v, want no mark", applied, err)
	}
}

func checkMarked(t *testing.T, h *Harness, was *selfservice.Request) {
	t.Helper()

	got := get(t, h, name)
	if got.Applied != 1 || got.Ensure != selfservice.EnsurePresent || got.Version != was.Version+1 {
		t.Errorf("Get() = %+v, want revision 1 applied", got)
	}

	rev, err := h.Requests(nil).Revision(t.Context(), was.ID, 1)
	if err != nil || rev.State != selfservice.StateApplied || rev.Job != "job-1" || rev.JobVersion != 3 {
		t.Errorf("Revision() = %+v, %v, want applied with its job", rev, err)
	}

	want := selfservice.AppliedFacts{
		Version: "sv-1", Subject: "runner-1", PrincipalKind: identity.KindWorkload,
		Credential: identity.CredentialJobToken, TokenID: "tok-1", Bootstrap: false, Job: "job-1", NoWrite: false,
	}
	if rev.Applied == nil || rev.Applied.Facts() != want || rev.Applied.Origin() != selfservice.ApplyOriginJob {
		t.Errorf("Revision() applied = %+v, want %+v from the job", rev.Applied, want)
	}
}

func checkMarkEntry(t *testing.T, h *Harness, req *selfservice.Request) {
	t.Helper()

	entries, err := h.Entries(t.Context(), Ours)
	if err != nil || len(entries) == 0 {
		t.Fatalf("Entries() = %d entries, %v, want the entry of the mark", len(entries), err)
	}

	type names struct{ subject, kind, token, job, version, object, objectID, action, changes string }

	e := &entries[len(entries)-1]
	got := names{
		e.Subject, e.PrincipalKind, e.TokenID, e.JobID, e.Version, e.Object, e.ObjectID, e.Action, changesOf(e),
	}
	want := names{
		"runner-1",
		audit.PrincipalKindWorkload,
		"tok-1",
		"job-1",
		"sv-1",
		req.Ref.String(),
		string(req.ID),
		selfservice.ActionStateApply,
		"apply-credential=job-token apply-job=job-1 apply-origin=job apply-principal-kind=workload " +
			"apply-state-version=sv-1 apply-subject=runner-1 apply-token=tok-1 revision=1 state=applied",
	}

	if got != want {
		t.Errorf("audit entry = %+v, want %+v", got, want)
	}
}

// testStateWriteUnrecorded proves that no fact of the writer fails the state
// write of the job: the revision is applied, and its record and its entry have
// the cause, the job and the version, and nothing of the writer. The bootstrap administrator has a kind of
// its own.
func testStateWriteUnrecorded(t *testing.T, h *Harness) {
	t.Helper()

	req := running(t, h, selfservice.StateRunning)

	for i, tc := range []struct {
		edit func(w *selfservice.StateWrite)
		want string
	}{
		{func(w *selfservice.StateWrite) { w.Version = "" }, unrecorded(selfservice.ApplyCauseVersion, "")},
		{func(w *selfservice.StateWrite) { w.Subject = "" }, unrecorded(selfservice.ApplyCausePrincipal, "sv-1")},
		{func(w *selfservice.StateWrite) { w.PrincipalKind = "" }, unrecorded(selfservice.ApplyCauseKind, "sv-1")},
		{func(w *selfservice.StateWrite) { w.PrincipalKind = "robot" }, unrecorded(selfservice.ApplyCauseKind, "sv-1")},
		{func(w *selfservice.StateWrite) { w.TokenID = "tok\x00" }, unrecorded(selfservice.ApplyCauseID, "sv-1")},
		{func(w *selfservice.StateWrite) { w.Version = "sv\x00" }, unrecorded(selfservice.ApplyCauseID, "")},
		{func(w *selfservice.StateWrite) { w.Bootstrap = true }, unrecorded(selfservice.ApplyCauseConflict, "sv-1")},
		{
			func(w *selfservice.StateWrite) {
				w.Subject, w.PrincipalKind, w.TokenID, w.Bootstrap = "admin", "", "", true
			},
			"admin   job-1 sv-1 apply-credential=job-token apply-job=job-1 apply-origin=job " +
				"apply-principal-kind=bootstrap-administrator apply-state-version=sv-1 apply-subject=admin",
		},
	} {
		w := write(h)
		tc.edit(&w)

		if applied, err := h.StateWrite(t.Context(), h.Fence, &w); err != nil || !applied {
			t.Fatalf("state write %d = %v, %v, want a mark", i, applied, err)
		}

		checkRecorded(t, h, req.ID, i+1, tc.want)

		req = runNext(t, h)
	}

	if err := h.CheckStaged(t.Context()); err != nil {
		t.Errorf("CheckStaged() = %v, want nil", err)
	}
}

func unrecorded(cause selfservice.ApplyCause, version string) string {
	changes := "apply-cause=" + string(cause) + " apply-job=job-1 apply-origin=not-recorded"
	if version != "" {
		changes += " apply-state-version=" + version
	}

	return strings.Join([]string{history.ServerSubject, "", "", "job-1", version, changes}, " ")
}

// checkRecorded checks that revision n is applied, and that its record and the
// last entry say the same.
func checkRecorded(t *testing.T, h *Harness, id selfservice.RequestID, n int, want string) {
	t.Helper()

	rev, err := h.Requests(nil).Revision(t.Context(), id, n)
	if err != nil || rev.State != selfservice.StateApplied || rev.Applied == nil {
		t.Fatalf("Revision(%d) = %+v, %v, want applied", n, rev, err)
	}

	entries, err := h.Entries(t.Context(), Ours)
	if err != nil || len(entries) == 0 {
		t.Fatalf("Entries() = %d entries, %v, want the entry of the mark", len(entries), err)
	}

	e := &entries[len(entries)-1]

	got := strings.Join([]string{e.Subject, e.PrincipalKind, e.TokenID, e.JobID, e.Version, changesOf(e)}, " ")
	if got != fmt.Sprintf("%s revision=%d state=applied", want, n) {
		t.Errorf("entry of revision %d = %q, want %q", n, got, want)
	}

	if err := selfservice.CheckAppliedEntry([]audit.Entry{*e}, rev.Applied); err != nil {
		t.Errorf("the entry of revision %d does not say what its record says: %v", n, err)
	}

	if cause := string(rev.Applied.Cause()); cause != "" && !strings.HasSuffix(e.Reason, cause) {
		t.Errorf("the reason %q does not say the cause %s", e.Reason, cause)
	}
}

// testStateWriteSubjects proves that no subject fails the state write, and that
// the record and both places of the entry have the same safe form of it.
func testStateWriteSubjects(t *testing.T, h *Harness) {
	t.Helper()

	req := running(t, h, selfservice.StateRunning)

	for i, tc := range []struct{ subject, want string }{
		{"\u00e9lodie@example.com", "\u00e9lodie@example.com"},
		{"alice\nroot", `"alice\nroot"`},
		{"alice\u202e", `"alice\u202e"`},
		{"alice\x00", `"alice\x00"`},
		{"alice\xff", `"alice\xff"`},
		{
			`x" sha256:` + strings.Repeat("a", 1100),
			`"x\" sha256:` + strings.Repeat("a", 118) + `" sha256:` +
				"88862b66ee94ecca4f529dc13064b506ed8b5647e14a8b15ab479fe8c4f47cf7",
		},
	} {
		w := write(h)
		w.Subject = tc.subject

		if applied, err := h.StateWrite(t.Context(), h.Fence, &w); err != nil || !applied {
			t.Fatalf("state write of %q = %v, %v, want a mark", tc.subject, applied, err)
		}

		rev, err := h.Requests(nil).Revision(t.Context(), req.ID, i+1)
		if err != nil || rev.Applied == nil || rev.Applied.Facts().Subject != tc.want {
			t.Errorf("Revision(%d) = %+v, %v, want the subject %q", i+1, rev, err, tc.want)
		}

		e := lastEntry(t, h)
		if e.Subject != tc.want || !strings.Contains(changesOf(&e), "apply-subject="+tc.want+" ") {
			t.Errorf(
				"entry of %q = the subject %q and %q, want %q in both",
				tc.subject,
				e.Subject,
				changesOf(&e),
				tc.want,
			)
		}

		req = runNext(t, h)
	}
}

// runNext submits the next revision and gives it the job job-1.
func runNext(t *testing.T, h *Harness) selfservice.Request {
	t.Helper()

	s := create(name)
	s.Request, s.Revision.Operation = get(t, h, name), selfservice.OperationUpdate
	req, _ := submit(t, h, s)

	c := move(&req, selfservice.StateRunning)
	c.Job, c.JobVersion = "job-1", 3

	return change(t, h, c)
}

func lastEntry(t *testing.T, h *Harness) audit.Entry {
	t.Helper()

	entries, err := h.Entries(t.Context(), Ours)
	if err != nil || len(entries) == 0 {
		t.Fatalf("Entries() = %d entries, %v, want one", len(entries), err)
	}

	return entries[len(entries)-1]
}

// testReportAfterMark proves the usual order: the state write applies the
// revision, and then the handler reports the end of the job. The handler must
// read the revision again and give the facts of its record.
func testReportAfterMark(t *testing.T, h *Harness) {
	t.Helper()

	early := running(t, h, selfservice.StateRunning)
	w := write(h)

	if applied, err := h.StateWrite(t.Context(), h.Fence, &w); err != nil || !applied {
		t.Fatalf("state write of the job = %v, %v, want a mark", applied, err)
	}

	before := count(t, h)

	// The handler read the request before the state write.
	c := move(&early, selfservice.StateApplied)
	_, err := h.Requests(nil).Change(t.Context(), c, h.Fence, saying(&c))
	wantErr(t, "Change(before the state write)", err, selfservice.ErrConflict)

	// Its own facts are not the ones of the state write.
	req := get(t, h, name)
	c = move(&req, selfservice.StateApplied)
	_, err = h.Requests(nil).Change(t.Context(), c, h.Fence, saying(&c))
	wantErr(t, "Change(other facts)", err, selfservice.ErrConflict)

	rev, err := h.Requests(nil).Revision(t.Context(), req.ID, 1)
	if err != nil {
		t.Fatalf("Revision() = %v, want nil", err)
	}

	c.Applied = rev.Applied

	if got := change(t, h, c); got.Version != req.Version {
		t.Errorf("Get() version = %d, want %d", got.Version, req.Version)
	}

	before.entries++

	if after := count(t, h); after != before {
		t.Errorf("rows = %+v, want one entry of the report, %+v", after, before)
	}

	e := lastEntry(t, h)
	if err := selfservice.CheckAppliedEntry([]audit.Entry{e}, rev.Applied); err != nil {
		t.Errorf("the entry of the report = %+v, %v, want the facts of the state write", e, err)
	}
}

// testNoWriteAfterWrite proves that a job that wrote a final state cannot apply
// its revision as a job that wrote none.
func testNoWriteAfterWrite(t *testing.T, h *Harness) {
	t.Helper()

	s := create(name)
	s.Request.Unit, s.Request.Home = h.Unit, selfservice.Home{
		Kind: selfservice.HomeOpenDustpan, Connection: "", Repository: "", Ref: "", Delivery: "",
	}
	req, _ := submit(t, h, s)

	c := move(&req, selfservice.StateRunning)
	c.Job, c.JobVersion = "job-1", 3
	req = change(t, h, c)

	w := write(h)
	w.Succeeded = false

	if applied, err := h.StateWrite(t.Context(), h.Fence, &w); err != nil || applied {
		t.Fatalf("state write of a failed apply = %v, %v, want no mark", applied, err)
	}

	before := count(t, h)
	c = move(&req, selfservice.StateApplied)
	noWrite := applied(selfservice.AppliedFacts{
		Version: "", Subject: "", PrincipalKind: "", Credential: "", TokenID: "", Bootstrap: false, Job: "job-1",
		NoWrite: true,
	})
	c.Applied = noWrite

	_, err := h.Requests(nil).Change(t.Context(), c, h.Fence, saying(&c))
	wantErr(t, "Change(no state write of a job that wrote one)", err, selfservice.ErrStateWritten)

	if after := count(t, h); after != before || get(t, h, name).Version != req.Version {
		t.Errorf("rows after the refused change = %+v, want %+v", after, before)
	}

	// The caller then says that the facts are in conflict, so the revision ends.
	var kept selfservice.AppliedFacts

	kept.Job = "job-1"

	if c.Applied, err = selfservice.NewUnrecorded(selfservice.ApplyCauseConflict, kept); err != nil {
		t.Fatalf("NewUnrecorded() = %v, want nil", err)
	}

	change(t, h, c)

	e := lastEntry(t, h)
	if err = selfservice.CheckAppliedEntry([]audit.Entry{e}, c.Applied); err != nil {
		t.Errorf("the entry of the conflict = %+v, %v, want the cause and the job", e, err)
	}

	rev, err := h.Requests(nil).Revision(t.Context(), req.ID, 1)
	if err != nil || rev.State != selfservice.StateApplied || rev.Applied == nil || *rev.Applied != *c.Applied {
		t.Errorf("Revision() = %+v, %v, want applied with the conflict and the job", rev, err)
	}

	// The final state of an earlier job does not count.
	req = runNext(t, h)
	exec(t, h, `UPDATE unit_state SET final_job = 'job-0'`)

	c = move(&req, selfservice.StateApplied)
	c.Applied = noWrite
	change(t, h, c)
}

// testStateWriteFailsWhole proves that a failure of the mark or of its entry
// fails the state write, so that no state commits.
func testStateWriteFailsWhole(t *testing.T, h *Harness) {
	t.Helper()

	req := running(t, h, selfservice.StateAwaitingState)
	before := count(t, h)
	stale := h.Fence
	stale.FailoverVersion--

	try := func(what string, fence namespace.Fence, want error, edit func(w *selfservice.StateWrite)) {
		t.Helper()

		w := write(h)
		edit(&w)

		applied, err := h.StateWrite(t.Context(), fence, &w)
		if !errors.Is(err, want) || applied {
			t.Errorf("state write with %s = %v, %v, want %v", what, applied, err, want)
		}

		if states(t, h) != 0 {
			t.Errorf("the state write with %s committed", what)
		}
	}
	keep := func(*selfservice.StateWrite) {}

	try("a stale fence", stale, namespace.ErrFenced, keep)
	try("the fence of another namespace", h.TheirFence, namespace.ErrFenced, keep)

	if after := count(t, h); after != before || get(t, h, name).Version != req.Version {
		t.Errorf("rows after the failed state writes = %+v, want %+v", after, before)
	}

	exec(t, h, `UPDATE self_service_revisions SET record_json = '{}'`)
	try("a damaged revision", h.Fence, h.Corrupt, keep)
}

// testKeyID proves that a caller cannot choose the start key of a revision, and
// that two revisions never get the same one.
func testKeyID(t *testing.T, h *Harness) {
	t.Helper()

	s := create(name)
	s.Revision.KeyID = "chosen"
	_, _, err := h.Requests(nil).Submit(t.Context(), s, h.Fence)
	wantErr(t, "Submit(a chosen key ID)", err, selfservice.ErrInvalid)

	_, one := submit(t, h, create(name))
	_, two := submit(t, h, create("second"))

	if one.KeyID == "" || one.KeyID == two.KeyID {
		t.Errorf("key IDs = %q and %q, want two random ones", one.KeyID, two.KeyID)
	}
}
