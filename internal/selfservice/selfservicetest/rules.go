package selfservicetest

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/policy"
	"opendustpan.org/opendustpan/internal/quota"
	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
)

// testEndedOperation proves that a write never takes an operation that ended
// for its own start: the operation never runs again. The start key of a submit
// is random, so only the end of a create can meet such an operation here.
func testEndedOperation(t *testing.T, h Harness, f fixture) {
	t.Helper()

	req, rev := submit(t, h, submission(f, none(), selfservice.OperationCreate, "small"), f)
	before := entries(t, h)

	end := func(key string, kind durable.Kind) {
		t.Helper()

		if err := h.Domain.EndOperation(t.Context(), key, kind); err != nil {
			t.Fatalf("EndOperation(%s) = %v", key, err)
		}
	}

	end(selfservice.QuotaKey(rev.Key()), selfservice.KindQuota)

	_, err := h.Requests.Change(t.Context(), change(&req, selfservice.StateFailed), f.fence, changed())
	if !errors.Is(err, durable.ErrFinished) {
		t.Fatalf("Change(an ended quota operation) = %v, want durable.ErrFinished", err)
	}

	stored, err := h.Requests.Revision(t.Context(), req.ID, 1)
	if err != nil || stored.State != selfservice.StateAccepted || len(entries(t, h)) != len(before) {
		t.Fatalf("Revision() after the refusal = %+v, %v, want accepted and no audit entry", stored, err)
	}
}

func changed() []audit.Entry {
	return []audit.Entry{entry(selfservice.ActionSelfServiceRequest, "changed")}
}

func scoped(scope string) quota.Key {
	k := unitsKey()
	k.Scope = scope

	return k
}

// testQuotaKeys proves that a request counts in exactly the keys that its
// create reserved, also when a later create reserves other keys.
func testQuotaKeys(t *testing.T, h Harness, f fixture) {
	t.Helper()

	alice, bob := scoped("requester:alice"), scoped("requester:bob")

	with := func(req selfservice.Request, id string, keys, held []quota.Key) *selfservice.Submission {
		s := withQuota(submission(f, req, selfservice.OperationCreate, "small"), id, 5, 5)
		s.Request.QuotaKeys, s.Quota.Reservation.Keys = held, keys
		s.Quota.Units = nil

		for _, k := range keys {
			s.Quota.Units = append(s.Quota.Units, quota.Check{Key: k, Window: 0, Max: 5})
		}

		return s
	}

	for what, s := range map[string]*selfservice.Submission{
		"a key that the request lacks":  with(none(), "a", []quota.Key{unitsKey(), alice}, []quota.Key{unitsKey()}),
		"a key that is not reserved":    with(none(), "b", []quota.Key{unitsKey()}, []quota.Key{unitsKey(), alice}),
		"a request with no key at all":  with(none(), "c", []quota.Key{unitsKey()}, nil),
		"as many keys, but another one": with(none(), "d", []quota.Key{alice}, []quota.Key{bob}),
	} {
		if _, _, err := h.Requests.Submit(t.Context(), s, f.fence); !errors.Is(err, selfservice.ErrInvalid) {
			t.Errorf("Submit(%s) = %v, want ErrInvalid", what, err)
		}
	}

	wantQuota(t, h, 0, 0)

	first := with(none(), "first", []quota.Key{unitsKey(), alice}, []quota.Key{alice, unitsKey()})
	req, _ := submit(t, h, first, f)
	mustChange(t, h, f, change(&req, selfservice.StateFailed))

	// A stored key must not stay for the new create, which reserves other keys.
	again := with(get(t, h), "second", []quota.Key{bob}, []quota.Key{unitsKey(), alice})
	if _, _, err := h.Requests.Submit(t.Context(), again, f.fence); !errors.Is(err, selfservice.ErrInvalid) {
		t.Fatalf("Submit(the keys of the first create) = %v, want ErrInvalid", err)
	}

	submit(t, h, with(get(t, h), "second", []quota.Key{bob}, []quota.Key{bob}), f)

	if got := get(t, h); len(got.QuotaKeys) != 1 || got.QuotaKeys[0] != bob {
		t.Fatalf("Get() quota keys = %v, want %v", got.QuotaKeys, bob)
	}
}

// testChangeAudit proves that a change and an extension append their audit
// entries, and that a refused change appends none.
func testChangeAudit(t *testing.T, h Harness, f fixture) {
	t.Helper()

	s := submission(f, none(), selfservice.OperationCreate, "small")
	s.Revision.Deadline = time.Now().UTC().Add(time.Hour)
	req, rev := submit(t, h, s, f)

	wantAppended := func(what string, want int, write func() error) {
		t.Helper()

		before := entries(t, h)
		err := write()

		if got := len(entries(t, h)) - len(before); got != want || (err == nil) != (want > 0) {
			t.Fatalf("%s = %v and appended %d entries, want %d", what, err, got, want)
		}
	}

	move := func(to selfservice.RevisionState) error {
		c := change(&req, to)
		_, err := h.Requests.Change(t.Context(), c, f.fence, saying(changed()[0], c.Applied))

		return err
	}

	wantAppended("Change(running)", 1, func() error { return move(selfservice.StateRunning) })
	wantAppended("Change(stale)", 0, func() error { return move(selfservice.StateRunning) })

	d := selfservice.DeadlineChange{
		Ref: req.Ref, Deadline: rev.Deadline.Add(quota.ReservationGrace), Number: 1, Version: get(t, h).Version,
	}

	wantAppended("Extend()", 1, func() error {
		_, err := h.Requests.Extend(t.Context(), d, f.fence, changed())

		return err
	})

	req = get(t, h)
	wantAppended("Change(applied)", 1, func() error { return move(selfservice.StateApplied) })

	last := entries(t, h)
	if got := last[len(last)-1]; got.Object != changed()[0].Object {
		t.Fatalf("last audit entry = %+v, want the one of the change", got)
	}
}

// testNoAudit proves that a write with no audit entry is refused.
func testNoAudit(t *testing.T, h Harness, f fixture) {
	t.Helper()

	s := submission(f, none(), selfservice.OperationCreate, "small")
	s.Revision.Deadline = time.Now().UTC().Add(time.Hour)
	s.Audit = nil

	if _, _, err := h.Requests.Submit(t.Context(), s, f.fence); !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("Submit(no audit entry) = %v, want ErrInvalidEntry", err)
	}

	s.Audit = changed()
	req, rev := submit(t, h, s, f)

	_, err := h.Requests.Change(t.Context(), change(&req, selfservice.StateRunning), f.fence, nil)
	if !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("Change(no audit entry) = %v, want ErrInvalidEntry", err)
	}

	_, err = h.Requests.Extend(t.Context(), selfservice.DeadlineChange{
		Ref: req.Ref, Deadline: rev.Deadline.Add(time.Hour), Number: 1, Version: req.Version,
	}, f.fence, nil)
	if !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("Extend(no audit entry) = %v, want ErrInvalidEntry", err)
	}

	if got := get(t, h); got.Version != req.Version {
		t.Fatalf("Get() = version %d, want %d", got.Version, req.Version)
	}
}

// testSupersedeByNone proves that a create whose successor is no create frees
// its reservation: its quota operation starts, and the successor holds none.
func testSupersedeByNone(t *testing.T, h Harness, f fixture) {
	t.Helper()

	req, first := submit(t, h, withQuota(submission(f, none(), selfservice.OperationCreate, "small"), "first", 1, 5), f)

	s := gitSubmission(f, req, 1)
	s.Revision.Operation = selfservice.OperationNone
	_, rev := submit(t, h, s, f)

	if rev.Reservation != "" {
		t.Fatalf("Submit(git, no change) reservation = %q, want none", rev.Reservation)
	}

	kind, ok, err := h.Domain.Operation(t.Context(), selfservice.QuotaKey(first.Key()))
	if err != nil || !ok || kind != selfservice.KindQuota {
		t.Fatalf(
			"Operation(quota of the superseded create) = %q, %v, %v, want %s",
			kind,
			ok,
			err,
			selfservice.KindQuota,
		)
	}
}

// testReservationOfNoCreate proves that only a create reserves a unit.
func testReservationOfNoCreate(t *testing.T, h Harness, f fixture) {
	t.Helper()

	for _, op := range []selfservice.Operation{
		selfservice.OperationUpdate, selfservice.OperationDestroy, selfservice.OperationNone,
	} {
		s := withQuota(submission(f, none(), op, "small"), "first", 5, 5)
		if _, _, err := h.Requests.Submit(t.Context(), s, f.fence); !errors.Is(err, selfservice.ErrInvalid) {
			t.Errorf("Submit(a reservation of %s) = %v, want ErrInvalid", op, err)
		}
	}

	wantQuota(t, h, 0, 0)
}

// testSupersedeReserves proves that a create that supersedes a create with no
// reservation can hold a new one.
func testSupersedeReserves(t *testing.T, h Harness, f fixture) {
	t.Helper()

	req, _ := submit(t, h, submission(f, none(), selfservice.OperationCreate, "small"), f)
	s := withQuota(gitSubmission(f, req, 1), "second", 1, 5)

	_, rev := submit(t, h, s, f)
	if rev.Reservation != "second" {
		t.Fatalf("Submit(git) reservation = %q, want the one of the submit", rev.Reservation)
	}

	wantQuota(t, h, 1, 1)
}

// testSupersedeHolds proves that a create cannot take over a reservation and
// hold a second one.
func testSupersedeHolds(t *testing.T, h Harness, f fixture) {
	t.Helper()

	req, _ := submit(t, h, withQuota(submission(f, none(), selfservice.OperationCreate, "small"), "first", 5, 5), f)

	s := withQuota(gitSubmission(f, req, 1), "second", 5, 5)
	if _, _, err := h.Requests.Submit(t.Context(), s, f.fence); !errors.Is(err, selfservice.ErrInvalid) {
		t.Fatalf("Submit(a second reservation) = %v, want ErrInvalid", err)
	}

	wantQuota(t, h, 1, 1)
}

// testRecordTime proves that a submit counts in its window at the time of its
// reservation, the time at which its limits were checked.
func testRecordTime(t *testing.T, h Harness, f fixture) {
	t.Helper()

	s := withQuota(submission(f, none(), selfservice.OperationCreate, "small"), "first", 5, 5)
	s.Quota.Reservation.At = s.Quota.Reservation.At.Add(-2 * time.Hour)
	submit(t, h, s, f)

	// The submit is out of the window of one hour that ends now.
	wantQuota(t, h, 1, 0)
}

func testExtendEarly(t *testing.T, h Harness, f fixture) {
	t.Helper()

	s := submission(f, none(), selfservice.OperationCreate, "small")
	s.Revision.Deadline = time.Now().UTC().Add(selfservice.ExtendLead + time.Hour)
	req, rev := submit(t, h, s, f)

	_, err := h.Requests.Extend(t.Context(), selfservice.DeadlineChange{
		Ref: req.Ref, Deadline: rev.Deadline.Add(quota.ReservationGrace), Number: 1, Version: req.Version,
	}, f.fence, changed())
	if !errors.Is(err, selfservice.ErrInvalid) {
		t.Fatalf("Extend(before the lead) = %v, want ErrInvalid", err)
	}
}

// testFixedFields proves that a submit cannot change the home or the unit name
// of a stored request, and that the store does not drop the change in silence.
func testFixedFields(t *testing.T, h Harness, f fixture) {
	t.Helper()

	req, _ := submit(t, h, submission(f, none(), selfservice.OperationCreate, "small"), f)
	mustChange(t, h, f, change(&req, selfservice.StateApplied))

	moved, renamed := get(t, h), get(t, h)
	moved.Home.Repository = "payments/other"
	renamed.UnitName = "databases/other"

	for what, r := range map[string]*selfservice.Request{"another home": &moved, "another unit name": &renamed} {
		_, _, err := h.Requests.Submit(t.Context(), submission(f, *r, selfservice.OperationUpdate, "large"), f.fence)
		if !errors.Is(err, selfservice.ErrInvalid) {
			t.Errorf("Submit(%s) = %v, want ErrInvalid", what, err)
		}
	}
}

func testDenied(t *testing.T, h Harness, f fixture) {
	t.Helper()

	s := submission(f, none(), selfservice.OperationCreate, "small")
	s.Revision.Decision.Effect = policy.EffectDeny

	if _, _, err := h.Requests.Submit(t.Context(), s, f.fence); !errors.Is(err, selfservice.ErrInvalid) {
		t.Fatalf("Submit(a denied revision) = %v, want ErrInvalid", err)
	}
}

// testUnknownVersion proves that a submit pins a version that exists. The check
// of a staged backup refuses a revision with no version, so the store never
// writes one.
func testUnknownVersion(t *testing.T, h Harness, f fixture) {
	t.Helper()

	s := submission(f, none(), selfservice.OperationCreate, "small")
	s.Revision.BlueprintVersion, s.Revision.Document.Blueprint.Version = 2, 2

	if _, _, err := h.Requests.Submit(t.Context(), s, f.fence); !errors.Is(err, selfservice.ErrInvalid) {
		t.Fatalf("Submit(a version that does not exist) = %v, want ErrInvalid", err)
	}
}

// testLongReason proves that a long reason does not keep a revision in flight.
func testLongReason(t *testing.T, h Harness, f fixture) {
	t.Helper()

	req, _ := submit(t, h, submission(f, none(), selfservice.OperationCreate, "small"), f)
	c := change(&req, selfservice.StateFailed)
	c.Reason = strings.Repeat("ä", selfservice.MaxReasonBytes)

	rev := mustChange(t, h, f, c)
	if rev.State != selfservice.StateFailed || rev.Reason != selfservice.ClipReason(c.Reason) {
		t.Fatalf("Change(a long reason) = %s with %d bytes, want failed with the start of the reason",
			rev.State, len(rev.Reason))
	}
}

// testHostileEnd proves that a revision ends also when the reason and the
// failures are no text or are too long.
func testHostileEnd(t *testing.T, h Harness, f fixture) {
	t.Helper()

	req, _ := submit(t, h, submission(f, none(), selfservice.OperationCreate, "small"), f)
	hostile := selfservice.Failure{Input: "\xff", Code: "x\x00", Message: strings.Repeat("\x01", 1<<20)}
	c := change(&req, selfservice.StateFailed)
	c.Reason, c.Failures = "a\x00b\xffc", []selfservice.Failure{hostile, hostile, hostile, hostile}

	mustChange(t, h, f, c)

	rev, err := h.Requests.Revision(t.Context(), req.ID, 1)
	if err != nil || rev.State != selfservice.StateFailed || rev.Reason != "a\uFFFDb\uFFFDc" ||
		!slices.Equal(rev.Failures, selfservice.ClipFailures(c.Failures)) {
		t.Fatalf("Revision() after a hostile end = %s, reason %q, %d failures, %v, want failed with clean text",
			rev.State, rev.Reason, len(rev.Failures), err)
	}
}

// testFixedKeys proves that a submit never drops other quota keys in silence:
// not an update, and not a create that takes over a reservation.
func testFixedKeys(t *testing.T, h Harness, f fixture) {
	t.Helper()

	other := unitsKey()
	other.Scope = "submitter:alice"

	req, _ := submit(t, h, withQuota(submission(f, none(), selfservice.OperationCreate, "small"), "keys", 5, 5), f)

	takeOver := submission(f, req, selfservice.OperationCreate, "medium")
	takeOver.Revision.Origin, takeOver.Revision.Commit, takeOver.Supersedes = selfservice.OriginGit, "c0ffee", 1
	refuseKeys(t, h, f, takeOver, other)

	mustChange(t, h, f, change(&req, selfservice.StateApplied))

	req = get(t, h)
	update := submission(f, req, selfservice.OperationUpdate, "medium")
	refuseKeys(t, h, f, update, other)
	submit(t, h, update, f)
}

// refuseKeys submits s with other keys than the stored one, then puts the
// stored keys back.
func refuseKeys(t *testing.T, h Harness, f fixture, s *selfservice.Submission, other quota.Key) {
	t.Helper()

	stored := s.Request.QuotaKeys

	for name, keys := range map[string][]quota.Key{
		"no key": nil, "another key": {other}, "one key more": {stored[0], other},
	} {
		s.Request.QuotaKeys = keys
		if _, _, err := h.Requests.Submit(t.Context(), s, f.fence); !errors.Is(err, selfservice.ErrInvalid) {
			t.Errorf("Submit(%s of %s) = %v, want ErrInvalid", s.Revision.Operation, name, err)
		}
	}

	s.Request.QuotaKeys = stored

	if got := get(t, h); got.Last != s.Request.Last || !slices.Equal(got.QuotaKeys, stored) {
		t.Errorf("Get() after the refused keys = %+v, want no new revision and the keys %v", got, stored)
	}
}

// testPages proves the page sizes of ListRequests.
func testPages(t *testing.T, h Harness, f fixture) {
	t.Helper()

	for i := range selfservice.DefaultListLimit + 1 {
		s := submission(f, none(), selfservice.OperationCreate, "small")
		name := "page-" + strconv.Itoa(i)
		s.Request.Ref.Name, s.Revision.Document.Name = name, name
		s.Request.Unit = identity.Object{}
		submit(t, h, s, f)
	}

	filter := selfservice.ListFilter{Namespace: ns, Blueprint: "", UnitID: "", States: nil, After: "", Limit: 0}

	for limit, want := range map[int]int{0: 100, 1: 1, 101: 101, 1000: 101} {
		filter.Limit = limit

		got, err := h.Requests.ListRequests(t.Context(), filter)
		if err != nil || len(got) != want {
			t.Errorf("ListRequests(limit %d) = %d requests, %v, want %d", limit, len(got), err, want)
		}
	}

	for _, limit := range []int{-1, 1001} {
		filter.Limit = limit
		if _, err := h.Requests.ListRequests(t.Context(), filter); !errors.Is(err, selfservice.ErrInvalid) {
			t.Errorf("ListRequests(limit %d) = %v, want ErrInvalid", limit, err)
		}
	}

	filter.Limit, filter.States = 0, []selfservice.RevisionState{"x"}
	if _, err := h.Requests.ListRequests(t.Context(), filter); !errors.Is(err, selfservice.ErrInvalid) {
		t.Errorf("ListRequests(an unknown state) = %v, want ErrInvalid", err)
	}
}

// testUnits proves that a request takes only a unit that exists, and keeps it
// while it exists.
func testUnits(t *testing.T, h Harness, f fixture) {
	t.Helper()

	s := submission(f, none(), selfservice.OperationCreate, "small")
	s.Request.Unit = f.unit.WithUnitID("ws-unknown")

	if _, _, err := h.Requests.Submit(t.Context(), s, f.fence); !errors.Is(err, selfservice.ErrInvalid) {
		t.Fatalf("Submit(a unit that does not exist) = %v, want ErrInvalid", err)
	}

	req, _ := submit(t, h, submission(f, none(), selfservice.OperationCreate, "small"), f)

	other, err := h.Domain.CreateUnit(t.Context(), f.fence, "opentofu", "databases/other")
	if err != nil {
		t.Fatalf("CreateUnit() = %v", err)
	}

	unknown := f.unit.WithUnitID("ws-unknown")
	for what, u := range map[string]*identity.Object{"a unit that does not exist": &unknown, "another unit": &other} {
		c := change(&req, selfservice.StateRunning)
		c.Unit = *u

		_, err := h.Requests.Change(t.Context(), c, f.fence, changed())
		if !errors.Is(err, selfservice.ErrInvalid) {
			t.Errorf("Change(%s) = %v, want ErrInvalid", what, err)
		}
	}

	c := change(&req, selfservice.StateRunning)
	c.Unit = f.unit
	mustChange(t, h, f, c)

	if got := get(t, h); got.Unit.UnitID() != f.unit.UnitID() {
		t.Fatalf("Get() unit = %v, want %v", got.Unit, f.unit)
	}
}
