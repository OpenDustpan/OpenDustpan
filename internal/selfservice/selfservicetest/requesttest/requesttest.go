// Package requesttest holds the hostile cases of the SQL store of self-service
// requests. Each dialect runs them on its own database. The suite in package
// selfservicetest holds the contract of the port. This package holds the
// guards of the adapter: each case gives hostile input or a hostile row
// straight to the store, as if the service and the handler checked nothing.
package requesttest

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/policy"
	"opendustpan.org/opendustpan/internal/quota"
	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// The names of the fixture. Ours is the namespace of the request, and Theirs
// another namespace of the same database.
const (
	Ours   namespace.Name = "payments"
	Theirs namespace.Name = "billing"
	// UnitName is the name of the unit of the request.
	UnitName = "databases/orders-db"
	// OtherUnitName is the name of a second unit in Ours.
	OtherUnitName = "databases/other-db"

	tool      = "opentofu"
	blueprint = "postgres"
	name      = "orders-db"
	commit    = "c0ffee"
)

// Harness is one database of a dialect, with the namespaces Ours and Theirs, and
// the units UnitName and OtherUnitName in Ours and UnitName in Theirs.
type Harness struct {
	// Requests returns the store with a writer of units that returns the
	// answer of units, or with no writer for nil.
	Requests func(units selfservice.UnitTx) selfservice.Store
	Quota    quota.Counter
	// Starts subscribes to the starts of the kinds, as the durable worker does.
	Starts func(kinds []durable.Kind) (<-chan struct{}, func())
	// Apply runs a statement that both dialects accept, on the database
	// itself.
	Apply func(ctx context.Context, statement string) error
	// Corrupt is the error of the adapter for a stored row that fails its
	// checks.
	Corrupt error
	// CheckStaged runs the check of a staged backup on the tables.
	CheckStaged func(ctx context.Context) error
	// Count returns the count of rows of a table.
	Count func(ctx context.Context, table string) (int, error)
	// StateWrite writes a final state of the unit of w and gives w to the state
	// marker, in one transaction with fence. It reports the answer of the marker.
	StateWrite func(ctx context.Context, fence namespace.Fence, w *selfservice.StateWrite) (bool, error)
	// Entries returns the audit entries of a namespace, oldest first.
	Entries func(ctx context.Context, ns namespace.Name) ([]audit.Entry, error)
	// Unit, OtherUnit and TheirUnit are the units, with their IDs.
	Unit, OtherUnit, TheirUnit identity.Object
	Fence, TheirFence          namespace.Fence
}

// Factory returns a new database for one case.
type Factory func(t *testing.T) Harness

// Run runs each case on a new database.
func Run(t *testing.T, newHarness Factory) {
	t.Helper()

	t.Run("submit", func(t *testing.T) {
		t.Parallel()
		runSubmits(t, newHarness)
	})
	t.Run("rows", func(t *testing.T) {
		t.Parallel()
		runRows(t, newHarness)
	})

	for _, tc := range []struct {
		run  func(t *testing.T, h *Harness)
		name string
	}{
		{testLimits, "limits of a namespace"},
		{testConcurrentLimit, "concurrent submits never both pass the last place"},
		{testMaintenance, "an installation in maintenance"},
		{testStarts, "a commit wakes the durable worker"},
		{testReservationNamespaces, "a reservation ID of another namespace"},
		{testSupersedeInFlightLimit, "a supersede passes at the limit of revisions in flight"},
		{testReservations, "a reservation counts for one create"},
		{testUnitWriter, "answers of the writer of units"},
		{testSupersede, "refused supersedes"},
		{testChange, "refused changes"},
		{testTerminalChange, "a terminal revision stays a record"},
		{testExtend, "refused deadlines"},
		{testStateWriteOfOthers, "a state write of another writer applies no revision"},
		{testStateWriteApplies, "the state write of the job applies its revision"},
		{testStateWriteUnrecorded, "facts that cannot be recorded do not fail the state write"},
		{testStateWriteSubjects, "each subject of a state write has one safe form"},
		{testReportAfterMark, "the end of the job after its state write"},
		{testNoWriteAfterWrite, "a job that wrote a state cannot say that it wrote none"},
		{testStateWriteFailsWhole, "a failed mark fails the state write"},
		{testKeyID, "the key ID of a revision is random"},
		{testList, "filters and pages"},
		{testRename, "a renamed unit"},
		{testInFlightIndex, "the database refuses a second revision in flight"},
		{testUnitIndex, "the database refuses a second owner of a unit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			tc.run(t, &h)
		})
	}
}

// at is the time of the fixture. deadline is after each time that a case uses.
func at() time.Time       { return time.UnixMilli(1_700_000_000_000).UTC() }
func deadline() time.Time { return time.UnixMilli(4_100_000_000_000).UTC() }

func ref() selfservice.RequestRef {
	return selfservice.RequestRef{Namespace: Ours, Blueprint: blueprint, Name: name}
}

func home() selfservice.Home {
	return selfservice.Home{
		Kind: selfservice.HomeGit, Connection: "", Repository: "payments/infra", Ref: "main", Delivery: "",
	}
}

func entry(ns namespace.Name) audit.Entry {
	var e audit.Entry

	e.At, e.Namespace, e.Subject = at(), ns, "alice"
	e.Action, e.Object = string(selfservice.ActionSelfServiceRequest), "payments/postgres"
	e.Channel, e.Kind, e.Outcome = audit.ChannelAPI, audit.KindChange, audit.OutcomeSuccess

	return e
}

// create returns a valid create through the API of the request r of Ours, whose
// unit does not exist yet.
func create(r string) *selfservice.Submission {
	var s selfservice.Submission

	doc := home()

	s.Request.Ref = selfservice.RequestRef{Namespace: Ours, Blueprint: blueprint, Name: r}
	s.Request.Home, s.Request.UnitName = home(), UnitName
	s.Revision.Origin, s.Revision.Operation = selfservice.OriginAPI, selfservice.OperationCreate
	s.Revision.SubmittedBy, s.Revision.Deadline, s.Revision.BlueprintVersion = "alice", deadline(), 1
	s.Revision.Decision.Effect = policy.EffectAllow
	s.Revision.Document = selfservice.Document{
		Blueprint: selfservice.BlueprintPin{Name: blueprint, Version: 1}, Ensure: selfservice.EnsurePresent,
		Home: &doc, Inputs: map[string]json.RawMessage{"size": json.RawMessage(`"small"`)},
		Name: r, Namespace: Ours, SchemaVersion: 1,
	}
	s.Audit = []audit.Entry{entry(Ours)}

	return &s
}

// fromGit returns a create from git that follows req, or the first one.
func fromGit(req *selfservice.Request) *selfservice.Submission {
	s := create(name)
	s.Revision.Origin, s.Revision.Commit = selfservice.OriginGit, commit

	if req != nil {
		s.Request, s.Supersedes = *req, req.Last
	}

	return s
}

func submit(
	t *testing.T, h *Harness, s *selfservice.Submission,
) (selfservice.Request, selfservice.Revision) {
	t.Helper()

	req, rev, err := h.Requests(nil).Submit(t.Context(), s, h.Fence)
	if err != nil {
		t.Fatalf("Submit() = %v, want nil", err)
	}

	return req, rev
}

func move(req *selfservice.Request, to selfservice.RevisionState) selfservice.RevisionChange {
	c := selfservice.RevisionChange{
		Ref: req.Ref, To: to, Job: "", JobVersion: 0, Reason: "", Failures: nil, Applied: nil, Unit: identity.Object{},
		Provision: nil, Number: req.Last, Version: req.Version,
	}

	if to == selfservice.StateApplied {
		c.Applied = applied(pipeline())
	}

	return c
}

// pipeline returns the facts of a state write of a workload that proved its
// identity to a trust rule.
func pipeline() selfservice.AppliedFacts {
	return selfservice.AppliedFacts{
		Version: "sv-9", Subject: "ci", PrincipalKind: identity.KindWorkload,
		Credential: identity.CredentialTrustToken, TokenID: "tok-9", Bootstrap: false, Job: "", NoWrite: false,
	}
}

func applied(f selfservice.AppliedFacts) *selfservice.Applied {
	a, err := selfservice.NewApplied(f)
	if err != nil {
		panic(err)
	}

	return a
}

// saying returns the entry of the change c.
func saying(c *selfservice.RevisionChange) []audit.Entry {
	e := entry(Ours)
	if c.Applied != nil {
		e.Changes = c.Applied.Changes()
	}

	return []audit.Entry{e}
}

func get(t *testing.T, h *Harness, r string) selfservice.Request {
	t.Helper()

	where := ref()
	where.Name = r

	req, err := h.Requests(nil).Get(t.Context(), where)
	if err != nil {
		t.Fatalf("Get(%s) = %v, want nil", r, err)
	}

	return req
}

func change(t *testing.T, h *Harness, c selfservice.RevisionChange) selfservice.Request {
	t.Helper()

	if _, err := h.Requests(nil).Change(t.Context(), c, h.Fence, saying(&c)); err != nil {
		t.Fatalf("Change(%s) = %v, want nil", c.To, err)
	}

	return get(t, h, c.Ref.Name)
}

func exec(t *testing.T, h *Harness, statement string) {
	t.Helper()

	if err := h.Apply(t.Context(), statement); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func wantErr(t *testing.T, what string, got, want error) {
	t.Helper()

	if !errors.Is(got, want) {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

// counts are the rows that a refused write must not change.
type counts struct{ requests, revisions, operations, entries, reservations int }

func count(t *testing.T, h *Harness) counts {
	t.Helper()

	var c counts

	for table, n := range map[string]*int{
		"self_service_requests": &c.requests, "self_service_revisions": &c.revisions,
		"durable_operations": &c.operations, "audit_entries": &c.entries, "quota_reservations": &c.reservations,
	} {
		var err error
		if *n, err = h.Count(t.Context(), table); err != nil {
			t.Fatalf("count the rows of %s: %v", table, err)
		}
	}

	return c
}

// Seed stores one create in the namespace of fence through store, and returns
// the stored request.
func Seed(t *testing.T, store selfservice.Store, fence namespace.Fence) selfservice.Request {
	t.Helper()

	s := create(name)
	s.Request.QuotaKeys = []quota.Key{unitsKey(Ours)}

	req, _, err := store.Submit(t.Context(), s, fence)
	if err != nil {
		t.Fatalf("Submit() = %v, want nil", err)
	}

	return req
}

// NewCreate returns the submission of a create of the request r in Ours, with one
// audit entry. Two creates with different names do not touch the same request.
func NewCreate(r string) *selfservice.Submission { return create(r) }

// CheckRestored checks that store holds the request of Seed after a restore,
// and that the restore ended its revision and kept its document.
func CheckRestored(t *testing.T, store selfservice.Store, want *selfservice.Request) {
	t.Helper()

	got, err := store.Get(t.Context(), want.Ref)
	if err != nil {
		t.Fatalf("Get() after the restore = %v, want nil", err)
	}

	end := *want
	end.Version, end.UpdatedAt = want.Version+1, got.UpdatedAt

	if !reflect.DeepEqual(got, end) {
		t.Fatalf("Get() after the restore = %+v, want %+v", got, end)
	}

	rev, err := store.Revision(t.Context(), want.ID, 1)
	if err != nil || rev.State != selfservice.StateFailed || string(rev.Document.Inputs["size"]) != `"small"` {
		t.Fatalf("Revision() after the restore = %+v, %v, want failed with its document", rev, err)
	}
}
