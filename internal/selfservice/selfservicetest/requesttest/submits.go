package requesttest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/policy"
	"opendustpan.org/opendustpan/internal/quota"
	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// runSubmits gives each hostile first submit to the store. The store refuses it
// and writes no row.
func runSubmits(t *testing.T, newHarness Factory) {
	t.Helper()

	for _, tc := range []struct {
		change func(h *Harness, s *selfservice.Submission)
		want   error
		name   string
	}{
		{func(_ *Harness, s *selfservice.Submission) {
			s.Request.Ref.Namespace, s.Revision.Document.Namespace = Theirs, Theirs
		}, namespace.ErrFenced, "a request in another namespace than the fence"},
		{func(h *Harness, _ *selfservice.Submission) {
			h.Fence.FailoverVersion--
		}, namespace.ErrFenced, "a stale fence"},
		{func(_ *Harness, s *selfservice.Submission) {
			s.Request.Ref.Name, s.Revision.Document.Name = "a/b", "a/b"
		}, selfservice.ErrInvalid, "a name that is not valid"},
		{func(_ *Harness, s *selfservice.Submission) {
			s.Revision.Document.Name = "other"
		}, selfservice.ErrInvalid, "a document of another request"},
		{func(_ *Harness, s *selfservice.Submission) {
			s.Revision.BlueprintVersion = 2
		}, selfservice.ErrInvalid, "a blueprint version that the document does not pin"},
		{func(_ *Harness, s *selfservice.Submission) {
			s.Revision.Origin = selfservice.OriginGit
		}, selfservice.ErrInvalid, "a revision from git with no commit"},
		{func(_ *Harness, s *selfservice.Submission) {
			s.Revision.Commit = commit
		}, selfservice.ErrInvalid, "a revision from the API with a commit"},
		{func(_ *Harness, s *selfservice.Submission) {
			s.Revision.Job = "job-1"
		}, selfservice.ErrInvalid, "a new revision with a job"},
		{func(_ *Harness, s *selfservice.Submission) {
			s.Revision.Reservation = "other"
		}, selfservice.ErrInvalid, "a reservation that the caller names"},
		{func(_ *Harness, s *selfservice.Submission) {
			s.Revision.Decision.Effect = "maybe"
		}, selfservice.ErrInvalid, "a decision with an unknown effect"},
		{func(_ *Harness, s *selfservice.Submission) {
			s.Revision.Decision.Effect = policy.EffectApprove
		}, selfservice.ErrInvalid, "an approve that names no requirement"},
		{func(_ *Harness, s *selfservice.Submission) {
			s.Revision.Decision.Approvals = []policy.Approvals{{Rule: "dba", Groups: nil, Count: 1}}
		}, selfservice.ErrInvalid, "an allow that names a requirement"},
		{func(_ *Harness, s *selfservice.Submission) {
			s.Request.QuotaKeys = []quota.Key{unitsKey(Theirs)}
		}, selfservice.ErrInvalid, "a quota key of another namespace"},
		{func(_ *Harness, s *selfservice.Submission) {
			s.Revision.Usage = []quota.Usage{{Key: unitsKey(Theirs), Settled: 0, Reserved: 0, Requests: 0}}
		}, selfservice.ErrInvalid, "a quota usage of another namespace"},
		{func(_ *Harness, s *selfservice.Submission) {
			s.Revision.Agent = "agent\x00"
		}, selfservice.ErrInvalid, "a text with a NUL"},
		{func(_ *Harness, s *selfservice.Submission) {
			s.Revision.SubmittedBy = "\xff"
		}, selfservice.ErrInvalid, "a text that is not UTF-8"},
		{func(_ *Harness, s *selfservice.Submission) {
			s.Revision.Agent = strings.Repeat("a", 64<<10+1)
		}, selfservice.ErrLimit, "a text above the limit"},
		{func(_ *Harness, s *selfservice.Submission) {
			s.Audit = []audit.Entry{entry(Theirs)}
		}, audit.ErrInvalidEntry, "an audit entry of another namespace"},
		{func(_ *Harness, s *selfservice.Submission) {
			s.Supersedes = 1
		}, selfservice.ErrInvalid, "a supersede through the API"},
		{func(_ *Harness, s *selfservice.Submission) {
			s.Revision.Origin, s.Revision.Commit, s.Supersedes = selfservice.OriginGit, commit, 1
		}, selfservice.ErrConflict, "a supersede of a request that does not exist"},
		{func(h *Harness, s *selfservice.Submission) {
			s.Request.Unit = h.TheirUnit
		}, namespace.ErrFenced, "a unit of another namespace"},
		{func(h *Harness, s *selfservice.Submission) {
			s.Request.Unit = h.Unit.WithUnitID("")
		}, selfservice.ErrInvalid, "a unit with no unit ID"},
		{func(h *Harness, s *selfservice.Submission) {
			s.Request.Unit = h.Unit.WithUnitID(h.TheirUnit.UnitID())
		}, selfservice.ErrInvalid, "the unit ID of a unit of another namespace"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			before := count(t, &h)
			s := create(name)
			tc.change(&h, s)

			_, _, err := h.Requests(nil).Submit(t.Context(), s, h.Fence)
			wantErr(t, "Submit()", err, tc.want)

			// Bad input is the fault of the caller, not of a stored row.
			if errors.Is(err, h.Corrupt) {
				t.Errorf("Submit() = %v, want an error that names no stored row", err)
			}

			if after := count(t, &h); after != before {
				t.Errorf("rows after a refused submit = %+v, want %+v", after, before)
			}
		})
	}
}

func unitsKey(ns namespace.Name) quota.Key {
	return quota.Key{Namespace: ns, Blueprint: blueprint, Kind: quota.KindUnits, Scope: "namespace"}
}

// copies writes n copies of the stored request orders-db, with its revision in state.
func copies(t *testing.T, h *Harness, n int, state selfservice.RevisionState) {
	t.Helper()

	exec(t, h, fmt.Sprintf(`INSERT INTO self_service_requests (id, namespace_id, blueprint, name, home_json, ensure,
unit_name, unit_tool, unit_id, unit_revision, quota_scopes_json, last_revision, applied_revision, version, created_at_ms, updated_at_ms)
WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM seq WHERE n < %d)
SELECT 'req-seed' || seq.n, namespace_id, blueprint, 'seed-' || seq.n, home_json, ensure, unit_name, '', '', 0,
quota_scopes_json, 1, 0, 1, created_at_ms, updated_at_ms FROM self_service_requests CROSS JOIN seq
WHERE name = 'orders-db'`, n))
	exec(t, h, fmt.Sprintf(`INSERT INTO self_service_revisions (request_id, number, origin, state, operation,
blueprint_version, git_commit, job_id, job_version, submitted_by, agent, reason, reservation_id, key_id, deadline_at_ms,
document_json, record_json, created_at_ms, updated_at_ms)
SELECT r.id, 1, v.origin, '%s', v.operation, v.blueprint_version, v.git_commit, v.job_id, v.job_version,
v.submitted_by, v.agent, v.reason, v.reservation_id, v.key_id, v.deadline_at_ms,
replace(v.document_json, '"name":"orders-db"', '"name":"' || r.name || '"'), v.record_json, v.created_at_ms,
v.updated_at_ms FROM self_service_requests AS r CROSS JOIN self_service_revisions AS v
WHERE r.id LIKE 'req-seed%%' AND v.request_id = (
SELECT id FROM self_service_requests WHERE name = 'orders-db')`, state))
}

func testLimits(t *testing.T, h *Harness) {
	t.Helper()

	req, _ := submit(t, h, create(name))
	copies(t, h, selfservice.MaxInFlight-2, selfservice.StateQueued)
	submit(t, h, create("last-in-flight"))

	_, _, err := h.Requests(nil).Submit(t.Context(), create("too-many"), h.Fence)
	wantErr(t, "Submit(above the revisions in flight)", err, selfservice.ErrLimit)

	exec(t, h, `DELETE FROM self_service_revisions WHERE request_id LIKE 'req-seed%'`)
	exec(t, h, `DELETE FROM self_service_requests WHERE id LIKE 'req-seed%'`)

	req = change(t, h, move(&req, selfservice.StateApplied))
	copies(t, h, selfservice.MaxRequests-3, selfservice.StateApplied)
	submit(t, h, create("last-request"))

	_, _, err = h.Requests(nil).Submit(t.Context(), create("too-many"), h.Fence)
	wantErr(t, "Submit(above the requests)", err, selfservice.ErrLimit)

	// The limit of the requests does not stop a new revision of a request.
	s := create(name)
	s.Request, s.Revision.Operation = req, selfservice.OperationUpdate
	submit(t, h, s)
}

func testSupersedeInFlightLimit(t *testing.T, h *Harness) {
	t.Helper()

	req, _ := submit(t, h, create(name))
	copies(t, h, selfservice.MaxInFlight-1, selfservice.StateQueued)
	submit(t, h, fromGit(&req))
}

func reserve(id quota.ReservationID) *selfservice.QuotaWrite {
	return &selfservice.QuotaWrite{
		Reservation: &quota.Reservation{
			ID: id, Namespace: Ours, State: quota.ReservationOpen, Keys: []quota.Key{unitsKey(Ours)}, At: at(),
			EndsAt: deadline(),
		},
		Units:    []quota.Check{{Key: unitsKey(Ours), Window: 0, Max: 5}},
		Requests: nil,
	}
}

// reserving adds the reservation id to s, with its key as the key of the
// request.
func reserving(s *selfservice.Submission, id quota.ReservationID) *selfservice.Submission {
	s.Quota = reserve(id)
	s.Request.QuotaKeys = s.Quota.Reservation.Keys

	return s
}

// testReservationNamespaces proves that a reservation of one namespace does not
// block the same ID in another one.
func testReservationNamespaces(t *testing.T, h *Harness) {
	t.Helper()

	s := reserving(create(name), "shared")
	s.Request.Ref.Namespace, s.Revision.Document.Namespace = Theirs, Theirs
	s.Audit = []audit.Entry{entry(Theirs)}
	s.Quota.Reservation.Namespace = Theirs
	s.Quota.Reservation.Keys = []quota.Key{unitsKey(Theirs)}
	s.Quota.Units[0].Key = unitsKey(Theirs)
	s.Request.QuotaKeys = s.Quota.Reservation.Keys

	if _, _, err := h.Requests(nil).Submit(t.Context(), s, h.TheirFence); err != nil {
		t.Fatalf("Submit(%s) = %v, want nil", Theirs, err)
	}

	submit(t, h, reserving(create(name), "shared"))
}

func testReservations(t *testing.T, h *Harness) {
	t.Helper()

	submit(t, h, reserving(create(name), "shared"))

	second := reserving(create("second"), "shared")
	_, _, submitErr := h.Requests(nil).Submit(t.Context(), second, h.Fence)
	wantErr(t, "Submit(the reservation of another request)", submitErr, quota.ErrConflict)

	for id, end := range map[quota.ReservationID]func(ctx context.Context, id quota.ReservationID,
		fence namespace.Fence) error{"settled": h.Quota.Settle, "released": h.Quota.Release} {
		store(t, h, reserve(id))

		if err := end(t.Context(), id, h.Fence); err != nil {
			t.Fatalf("end the reservation %s: %v", id, err)
		}

		second.Quota = reserve(id)
		_, _, submitErr = h.Requests(nil).Submit(t.Context(), second, h.Fence)
		wantErr(t, "Submit(a "+string(id)+" reservation)", submitErr, quota.ErrConflict)
	}

	early := reserve("early")
	early.Reservation.EndsAt = early.Reservation.At.AddDate(0, 0, 1)
	store(t, h, early)

	second.Quota = reserve("early")
	_, _, submitErr = h.Requests(nil).Submit(t.Context(), second, h.Fence)
	wantErr(t, "Submit(a reservation that ends before the deadline)", submitErr, quota.ErrConflict)
}

func store(t *testing.T, h *Harness, q *selfservice.QuotaWrite) {
	t.Helper()

	err := h.Quota.InTx(t.Context(), h.Fence, func(tx quota.Tx) error {
		_, err := tx.Reserve(t.Context(), *q.Reservation, q.Units)

		return err
	})
	if err != nil {
		t.Fatalf("Reserve(%s) = %v, want nil", q.Reservation.ID, err)
	}
}

// answer is a selfservice.UnitTx that returns one unit and records the
// provision that it got.
type answer struct {
	got  *selfservice.Provision
	unit identity.Object
}

// Provision implements selfservice.UnitTx.
func (a answer) Provision(_ context.Context, p *selfservice.Provision) (identity.Object, error) {
	*a.got = *p

	return a.unit, nil
}

func provision(s *selfservice.Submission) *selfservice.Provision {
	var p selfservice.Provision

	p.Tool, p.Unit, p.Ref, p.Version = tool, UnitName, s.Request.Ref, 1
	p.Blueprint = selfservice.BlueprintRef{Namespace: Ours, Name: blueprint}

	return &p
}

func testUnitWriter(t *testing.T, h *Harness) {
	t.Helper()

	owner := create("owner")
	owner.Request.Unit, owner.Request.UnitName = h.OtherUnit, OtherUnitName
	submit(t, h, owner)

	before := count(t, h)

	cases := []struct {
		change func(s *selfservice.Submission)
		want   error
		name   string
		unit   identity.Object
	}{
		{nil, namespace.ErrFenced, "a unit of another namespace", h.TheirUnit},
		{nil, selfservice.ErrInvalid, "a unit with no unit ID", h.Unit.WithUnitID("")},
		{nil, selfservice.ErrInvalid, "a unit of another name", h.OtherUnit},
		{nil, selfservice.ErrInvalid, "a unit of another tool", ofTool("pulumi", h.Unit)},
		{nil, selfservice.ErrUnitName, "the unit ID of another request", h.Unit.WithUnitID(h.OtherUnit.UnitID())},
		{
			func(s *selfservice.Submission) { s.Provision.Unit = OtherUnitName },
			selfservice.ErrInvalid, "a provision of another unit name", h.OtherUnit,
		},
		{
			func(s *selfservice.Submission) { s.Provision.Ref.Namespace = Theirs },
			selfservice.ErrInvalid, "a provision for another namespace", h.Unit,
		},
		{
			func(s *selfservice.Submission) { s.Provision.Blueprint.Name = "redis" },
			selfservice.ErrInvalid, "a provision of another blueprint", h.Unit,
		},
		{
			func(s *selfservice.Submission) { s.Provision.Version = 2 },
			selfservice.ErrInvalid, "a provision of another blueprint version", h.Unit,
		},
		{
			func(s *selfservice.Submission) { s.Revision.Operation = selfservice.OperationUpdate },
			selfservice.ErrInvalid, "a provision of an update", h.Unit,
		},
	}

	for i := range cases {
		tc := &cases[i]
		s := fromGit(nil)
		s.Provision = provision(s)

		if tc.change != nil {
			tc.change(s)
		}

		var got selfservice.Provision

		_, _, err := h.Requests(answer{unit: tc.unit, got: &got}).Submit(t.Context(), s, h.Fence)
		wantErr(t, "Submit("+tc.name+")", err, tc.want)
	}

	s := fromGit(nil)
	s.Provision = provision(s)
	_, _, err := h.Requests(nil).Submit(t.Context(), s, h.Fence)
	wantErr(t, "Submit(a provision with no collection)", err, selfservice.ErrInvalid)

	if after := count(t, h); after != before {
		t.Errorf("rows after the refused submits = %+v, want %+v", after, before)
	}

	var got selfservice.Provision

	req, _, err := h.Requests(answer{unit: h.Unit, got: &got}).Submit(t.Context(), s, h.Fence)
	if err != nil || req.Unit != h.Unit || got.Request != req.ID {
		t.Errorf("Submit() = %+v, %v with the provision %+v, want the unit and the request ID", req, err, got)
	}
}

// ofTool returns the reference to u with another tool and the same unit ID.
func ofTool(other string, u identity.Object) identity.Object {
	o, err := identity.UnitObject(other, u.Namespace(), u.UnitName())
	if err != nil {
		panic(err)
	}

	return o.WithUnitID(u.UnitID())
}

func testSupersede(t *testing.T, h *Harness) {
	t.Helper()

	req, _ := submit(t, h, create(name))

	s := fromGit(&req)
	s.Supersedes = 2
	_, _, err := h.Requests(nil).Submit(t.Context(), s, h.Fence)
	wantErr(t, "Submit(a supersede of another revision)", err, selfservice.ErrConflict)

	req = change(t, h, move(&req, selfservice.StateFailed))
	_, _, err = h.Requests(nil).Submit(t.Context(), fromGit(&req), h.Fence)
	wantErr(t, "Submit(a supersede of an ended revision)", err, selfservice.ErrConflict)
	wantErr(t, "Submit(a supersede of an ended revision)", err, selfservice.ErrFinished)
}
