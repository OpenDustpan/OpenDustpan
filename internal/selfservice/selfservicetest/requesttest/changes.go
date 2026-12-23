package requesttest

import (
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

func testChange(t *testing.T, h *Harness) {
	t.Helper()

	owner := create("owner")
	owner.Request.Unit, owner.Request.UnitName = h.OtherUnit, OtherUnitName
	submit(t, h, owner)

	req, _ := submit(t, h, create(name))
	before := count(t, h)
	stale := h.Fence
	stale.FailoverVersion--

	for _, tc := range []struct {
		change func(c *selfservice.RevisionChange)
		want   error
		name   string
		fence  namespace.Fence
		entry  namespace.Name
	}{
		{nil, namespace.ErrFenced, "the fence of another namespace", h.TheirFence, Theirs},
		{nil, namespace.ErrFenced, "a stale fence", stale, Ours},
		{nil, audit.ErrInvalidEntry, "an audit entry of another namespace", h.Fence, Theirs},
		{
			func(c *selfservice.RevisionChange) { c.To = selfservice.StateSuperseded },
			selfservice.ErrTransition, "a supersede", h.Fence, Ours,
		},
		{
			func(c *selfservice.RevisionChange) { c.Unit = h.TheirUnit },
			namespace.ErrFenced, "a unit of another namespace", h.Fence, Ours,
		},
		{
			func(c *selfservice.RevisionChange) { c.Unit = h.Unit.WithUnitID("") },
			selfservice.ErrInvalid, "a unit with no unit ID", h.Fence, Ours,
		},
		{
			func(c *selfservice.RevisionChange) { c.Unit = identity.NamespaceObject(Ours) },
			selfservice.ErrInvalid, "an object that is no unit", h.Fence, Ours,
		},
		{
			func(c *selfservice.RevisionChange) { c.Unit = h.OtherUnit },
			selfservice.ErrUnitName, "the unit of another request", h.Fence, Ours,
		},
		{
			func(c *selfservice.RevisionChange) { c.Unit = ofTool("pulumi", h.OtherUnit) },
			selfservice.ErrInvalid, "the unit ID of another request with another tool", h.Fence, Ours,
		},
		{
			func(c *selfservice.RevisionChange) { c.Reason = "\x00" },
			selfservice.ErrInvalid, "a reason that is not text", h.Fence, Ours,
		},
		{
			func(c *selfservice.RevisionChange) { c.Ref.Name = "a\x00" },
			selfservice.ErrNotFound, "a name that is not valid", h.Fence, Ours,
		},
	} {
		c := move(&req, selfservice.StateFailed)
		if tc.change != nil {
			tc.change(&c)
		}

		_, err := h.Requests(nil).Change(t.Context(), c, tc.fence, []audit.Entry{entry(tc.entry)})
		wantErr(t, "Change("+tc.name+")", err, tc.want)
	}

	if after := count(t, h); after != before || get(t, h, name).Version != req.Version {
		t.Errorf("rows after the refused changes = %+v, want %+v and version %d", after, before, req.Version)
	}

	c := move(&req, selfservice.StateRunning)
	c.Unit = h.Unit

	if got := change(t, h, c); got.Unit != h.Unit {
		t.Errorf("Get() unit = %v, want %v", got.Unit, h.Unit)
	}
}

func testTerminalChange(t *testing.T, h *Harness) {
	t.Helper()

	req, _ := submit(t, h, create(name))
	c := move(&req, selfservice.StateFailed)
	c.Reason = "the plan failed"
	req = change(t, h, c)
	before := count(t, h)

	c = move(&req, selfservice.StateFailed)
	c.Reason, c.Job, c.JobVersion = "another reason", "job-9", 9

	rev, err := h.Requests(nil).Change(t.Context(), c, h.Fence, []audit.Entry{entry(Ours)})
	if err != nil || rev.Reason != "the plan failed" || rev.Job != "" {
		t.Errorf("Change(same terminal state) = %+v, %v, want the stored record", rev, err)
	}

	before.entries++

	if after := count(t, h); after != before || get(t, h, name).Version != req.Version {
		t.Errorf("rows = %+v, want %+v and version %d", after, before, req.Version)
	}
}

func testExtend(t *testing.T, h *Harness) {
	t.Helper()

	s := create(name)
	s.Revision.Deadline = time.Now().UTC().Add(time.Hour).Truncate(time.Millisecond)
	req, _ := submit(t, h, s)
	entries := []audit.Entry{entry(Ours)}
	later := selfservice.DeadlineChange{
		Ref: req.Ref, Deadline: s.Revision.Deadline.Add(time.Hour), Number: 1, Version: req.Version,
	}
	stale := h.Fence
	stale.FailoverVersion--

	_, err := h.Requests(nil).Extend(t.Context(), later, h.TheirFence, []audit.Entry{entry(Theirs)})
	wantErr(t, "Extend(the fence of another namespace)", err, namespace.ErrFenced)

	_, err = h.Requests(nil).Extend(t.Context(), later, stale, entries)
	wantErr(t, "Extend(a stale fence)", err, namespace.ErrFenced)

	// The table keeps milliseconds, so a move below one is no move.
	same := later
	same.Deadline = s.Revision.Deadline.Add(time.Microsecond)
	_, err = h.Requests(nil).Extend(t.Context(), same, h.Fence, entries)
	wantErr(t, "Extend(the same millisecond)", err, selfservice.ErrInvalid)

	rev, err := h.Requests(nil).Extend(t.Context(), later, h.Fence, entries)
	if err != nil || !rev.Deadline.Equal(later.Deadline) {
		t.Errorf("Extend() = %v, %v, want %v", rev.Deadline, err, later.Deadline)
	}
}

func testList(t *testing.T, h *Harness) {
	t.Helper()

	for _, f := range []selfservice.ListFilter{
		{Namespace: Ours, Blueprint: "", UnitID: "", States: nil, After: "", Limit: -1},
		{Namespace: Ours, Blueprint: "", UnitID: "", States: nil, After: "", Limit: 1001},
		{Namespace: Ours, Blueprint: "", UnitID: "", States: []selfservice.RevisionState{"x"}, After: "", Limit: 0},
		{Namespace: Ours, Blueprint: "\x00", UnitID: "", States: nil, After: "", Limit: 0},
	} {
		_, err := h.Requests(nil).ListRequests(t.Context(), f)
		wantErr(t, "ListRequests()", err, selfservice.ErrInvalid)
	}

	submit(t, h, create(name))
	copies(t, h, 120, selfservice.StateQueued)

	page := func(f selfservice.ListFilter) []selfservice.RequestID {
		t.Helper()

		reqs, err := h.Requests(nil).ListRequests(t.Context(), f)
		if err != nil {
			t.Fatalf("ListRequests(%+v) = %v, want nil", f, err)
		}

		ids := make([]selfservice.RequestID, 0, len(reqs))
		for i := range reqs {
			ids = append(ids, reqs[i].ID)
		}

		return ids
	}

	all := selfservice.ListFilter{Namespace: Ours, Blueprint: "", UnitID: "", States: nil, After: "", Limit: 0}

	first := page(all)
	all.After = first[len(first)-1]
	rest := page(all)

	if len(first) != 100 || len(rest) != 21 || !slices.IsSorted(append(first, rest...)) {
		t.Errorf("pages of %d and %d requests, want 100 and 21 by ID", len(first), len(rest))
	}

	other := selfservice.ListFilter{Namespace: Theirs, Blueprint: "", UnitID: "", States: nil, After: "", Limit: 0}
	if got := page(other); len(got) != 0 {
		t.Errorf("ListRequests(%s) = %v, want no request of %s", Theirs, got, Ours)
	}
}

func testRename(t *testing.T, h *Harness) {
	t.Helper()

	s := create(name)
	s.Request.Unit = h.Unit
	submit(t, h, s)

	exec(t, h, `UPDATE inventory SET name = 'databases/renamed' WHERE unit_id = '`+h.Unit.UnitID()+`'`)

	got := get(t, h, name)
	if got.Unit.UnitID() != h.Unit.UnitID() || got.Unit.UnitName() != "databases/renamed" || got.UnitName != UnitName {
		t.Errorf("Get() = unit %v with the first name %q, want the new name on the same ID", got.Unit, got.UnitName)
	}
}
