package requesttest

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// write returns the final state write of the job job-1 on the unit of the
// request.
func write(h *Harness) selfservice.StateWrite {
	return selfservice.StateWrite{
		Unit: h.Unit, Version: "sv-1", Job: "job-1", Subject: "runner-1", PrincipalKind: audit.PrincipalKindWorkload,
		Credential: identity.CredentialJobToken, TokenID: "tok-1", Succeeded: true, Owned: true,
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
		"another job":       func(w *selfservice.StateWrite) { w.Job = "job-2" },
		"a failed apply":    func(w *selfservice.StateWrite) { w.Succeeded = false },
		"a unit of no one":  func(w *selfservice.StateWrite) { w.Unit = h.OtherUnit },
		"an unowned answer": func(w *selfservice.StateWrite) { w.Unit, w.Owned = h.OtherUnit, false },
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
		Credential: identity.CredentialJobToken, TokenID: "tok-1", Job: "job-1", NoWrite: false,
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
	try("no principal", h.Fence, audit.ErrInvalidEntry, func(w *selfservice.StateWrite) { w.Subject = "" })
	try("no kind of principal", h.Fence, audit.ErrInvalidEntry,
		func(w *selfservice.StateWrite) { w.PrincipalKind = "" })
	try("the credential of a person", h.Fence, selfservice.ErrInvalid,
		func(w *selfservice.StateWrite) { w.Credential = identity.CredentialAccessToken })
	try("no credential", h.Fence, selfservice.ErrInvalid, func(w *selfservice.StateWrite) { w.Credential = "" })
	try("no state version", h.Fence, audit.ErrInvalidEntry, func(w *selfservice.StateWrite) { w.Version = "" })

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
