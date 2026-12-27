// Package selfservicetest is the conformance suite for selfservice.Store and
// selfservice.BlueprintStore implementations, and, in RunUnitTx, for
// selfservice.UnitTx. Every store adapter runs it:
//
//	func TestSelfServiceConformance(t *testing.T) {
//		t.Parallel()
//		selfservicetest.Run(t, func(t *testing.T) selfservicetest.Harness { return newHarness(t) })
//	}
//
// The suite comes before the first SQL adapter. Its cases state the rules
// of the ports, and a reference adapter in memory, in the tests of this
// package, runs them.
package selfservicetest

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/policy"
	"opendustpan.org/opendustpan/internal/quota"
	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Harness is one fresh, empty database for one case. The stores share the
// database, as the store adapters of one installation do.
type Harness struct {
	Requests   selfservice.Store
	Blueprints selfservice.BlueprintStore
	Domain     Domain
}

// Domain makes the rows that the Self-service needs and that other ports own,
// and reads what the stores write to other ports.
type Domain interface {
	BlueprintDomain
	UnitDomain

	// Operation returns the kind of the durable operation with the start
	// key key, and false when none exists.
	Operation(ctx context.Context, key string) (durable.Kind, bool, error)
	// EndOperation ends the durable operation of kind whose start key is key.
	// It creates the operation first when none exists, as a
	// restore leaves one behind.
	EndOperation(ctx context.Context, key string, kind durable.Kind) error
	// QuotaUsage returns the usage of the key of each of checks at when, as
	// quota.Counter.Usage gives it from the counter that shares the
	// database of the stores.
	QuotaUsage(ctx context.Context, checks []quota.Check, when time.Time) ([]quota.Usage, error)
	// CreateCollection creates the collection name in the namespace of fence
	// and returns its stable ID.
	CreateCollection(ctx context.Context, fence namespace.Fence, name collection.Name) (string, error)
}

// UnitDomain makes and reads the units of the cases.
type UnitDomain interface {
	// CreateUnit creates a unit of tool in the namespace of fence, with its
	// inventory entry, and returns its reference, with its stable unit ID set.
	CreateUnit(ctx context.Context, fence namespace.Fence, tool, name string) (identity.Object, error)
	// DeleteUnit deletes the unit u of the namespace of fence, as a person does.
	// Its name is then free, and its unit ID stays with the deleted unit.
	DeleteUnit(ctx context.Context, fence namespace.Fence, u identity.Object) error
	// RestoreUnit brings the deleted unit u back under its name.
	RestoreUnit(ctx context.Context, fence namespace.Fence, u identity.Object) error
	// Unit returns the unit of tool with the tool's own name in the
	// namespace ns, with its stable unit ID set, and false when none exists.
	Unit(ctx context.Context, ns namespace.Name, tool, name string) (identity.Object, bool, error)
}

// Factory returns a fresh harness for one case.
type Factory func(t *testing.T) Harness

// The namespace of the cases.
const ns = namespace.Name("payments")

// Run executes the suite against harnesses from newHarness.
func Run(t *testing.T, newHarness Factory) {
	t.Helper()

	cases := []struct {
		name string
		run  func(t *testing.T, h Harness, f fixture)
	}{
		{"a first submit creates the request and an accepted revision", testSubmitCreates},
		{"a submit starts the start operation and appends its audit entries", testSubmitStarts},
		{"an unknown request or revision is ErrNotFound", testNotFound},
		{"a read by ID needs the namespace of the request", testGetByID},
		{"a submit while a revision is in flight is ErrInFlight", testInFlight},
		{"a create of a request that exists is ErrConflict", testCreateExists},
		{"a submit on a stale version is ErrConflict", testSubmitStale},
		{"a change to applied sets the applied revision", testChangeApplied},
		{"an applied revision says how it was applied", testApplied},
		{"an apply that is not recorded has its cause", testUnrecorded},
		{"only an apply has the entry of an apply", testAppliedEntryOfOthers},
		{"the bootstrap administrator has its own kind", testBootstrapApplied},
		{"an apply with no state write is the one of its own job", testAppliedNoWrite},
		{"a terminal create starts the quota operation", testChangeQuota},
		{"a terminal revision does not change", testChangeFinished},
		{"a change on a stale version is ErrConflict", testChangeStale},
		{"a revision after a terminal one gets the next number", testNextRevision},
		{"a stale fence writes nothing", testSubmitFenced},
		{"a submit reserves and records in its transaction", testSubmitQuota},
		{"a failed submit keeps no reservation and no request", testSubmitQuotaFails},
		{"a reservation key that no check covers is ErrInvalid and stores nothing", testSubmitKeyWithoutCheck},
		{"a submit refused by a units limit records no request", testSubmitExceeded},
		{"a revision needs a deadline, and its reservation ends at it", testSubmitDeadline},
		{"a revision from git supersedes a create and takes its unit and reservation", testSupersedeCreate},
		{"a supersede of a change that is in git is ErrConflict", testSupersedeDelivered},
		{"a create from git makes its unit in the submit", testSubmitProvisions},
		{"a change makes the unit of a create one time", testChangeProvisions},
		{"a change makes no second unit in place of a deleted one", testChangeDeletedUnit},
		{"a submit of a new create makes a unit in place of a deleted one", testSubmitDeletedUnit},
		{"a revision that took over a unit gets no other one", testTakenOverUnit},
		{"an update does not move from a deleted unit to another one", testUpdateDeletedUnit},
		{"a new create records a unit in place of a deleted one", testRecordDeletedUnit},
		{"a new create keeps a unit that a person restored", testChangeRestoredUnit},
		{"a refused change makes no unit", testChangeProvisionRefused},
		{"a revision past its deadline with a running job keeps its unit and its reservation", testExpireRunning},
		{"list selects by blueprint and by state", testList},
		{"a write never takes an operation that ended for its start", testEndedOperation},
		{"a request counts in the keys that its create reserved", testQuotaKeys},
		{"a change and an extension append their audit entries", testChangeAudit},
		{"a write with no audit entry is ErrInvalidEntry", testNoAudit},
		{"a create that no create supersedes starts its quota operation", testSupersedeByNone},
		{"only a create holds a reservation", testReservationOfNoCreate},
		{"a create that supersedes a create with no reservation can hold one", testSupersedeReserves},
		{"a create that takes over a reservation holds no second one", testSupersedeHolds},
		{"a submit counts in its window at the time of its reservation", testRecordTime},
		{"a deadline moves only from the lead before it", testExtendEarly},
		{"a submit that changes the home or the unit name is ErrInvalid", testFixedFields},
		{"a denied revision is ErrInvalid", testDenied},
		{"a submit that pins no blueprint version is ErrInvalid", testUnknownVersion},
		{"a long reason does not keep a revision in flight", testLongReason},
		{"no text of an end keeps a revision in flight", testHostileEnd},
		{"a submit with no new reservation that changes the quota keys is ErrInvalid", testFixedKeys},
		{"a list has pages of the default and of at most the maximum", testPages},
		{"a request takes a unit that exists and keeps it", testUnits},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			tc.run(t, h, setUp(t, h))
		})
	}

	RunBlueprints(t, func(t *testing.T) BlueprintHarness {
		t.Helper()

		h := newHarness(t)

		return BlueprintHarness{Blueprints: h.Blueprints, Domain: h.Domain}
	})
}

// BlueprintHarness is one fresh, empty database for one case of the
// blueprint cases. An adapter that has no request store yet runs
// RunBlueprints with it.
type BlueprintHarness struct {
	Blueprints selfservice.BlueprintStore
	Domain     BlueprintDomain
}

// BlueprintDomain is the part of Domain that the blueprint cases use.
type BlueprintDomain interface {
	// CreateNamespace creates the namespace name and returns its fence.
	CreateNamespace(ctx context.Context, name namespace.Name) (namespace.Fence, error)
	// BumpFence increments the failover version of the namespace of fence,
	// as a failover does, and returns the new fence.
	BumpFence(ctx context.Context, fence namespace.Fence) (namespace.Fence, error)
	// AuditEntries returns the audit entries of the namespace ns, in the
	// order of their append.
	AuditEntries(ctx context.Context, ns namespace.Name) ([]audit.Entry, error)
}

// BlueprintFactory returns a fresh blueprint harness for one case.
type BlueprintFactory func(t *testing.T) BlueprintHarness

// RunBlueprints executes the blueprint cases of the suite against harnesses
// from newHarness. Run executes them too.
func RunBlueprints(t *testing.T, newHarness BlueprintFactory) {
	t.Helper()

	cases := []struct {
		name string
		run  func(t *testing.T, h BlueprintHarness, f fixture)
	}{
		{"a new draft gets version 1, and a stale one is ErrConflict", testDraft},
		{"a publish stores the next version, and a version never changes", testPublish},
		{"a publish of a stale draft is ErrConflict", testPublishStale},
		{"a retire marks a version, once", testRetire},
		{"a list of blueprints gives the newest version of each", testListBlueprints},
		{"a blueprint write on a stale fence writes nothing", testBlueprintFenced},
		{"a blueprint write appends its audit entries, and a refused write appends none", testBlueprintAudit},
		{"a publish of a draft that does not exist is ErrConflict", testPublishNoDraft},
		{"a blueprint of one namespace is not read in another", testBlueprintNamespaces},
		{"a document keeps every field through a draft and a publish", testBlueprintRoundTrip},
		{"a draft above the blueprint limit is ErrLimit", testBlueprintLimit},
		{"a publish above the version limit is ErrLimit", testVersionLimit},
		{"a reference of another namespace writes nothing under the fence", testRefOfAnotherNamespace},
		{"a publish refuses a document that fails its checks", testPublishRefusals},
		{"a write refuses an audit entry that fails its checks", testBadEntries},
		{"a version below 1 and a bad Expr version are refused", testBadVersionInput},
		{"a publish records the stored draft once, and a retire is for one version", testPublishStoredDraft},
		{"concurrent publishes of one draft give one winner, and versions 1 to 12", testPublishRace},
		{"concurrent writes of one draft version give one winner", testDraftRace},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			fence, err := h.Domain.CreateNamespace(t.Context(), ns)
			if err != nil {
				t.Fatalf("CreateNamespace() = %v", err)
			}

			tc.run(t, h, fixture{unit: identity.Object{}, fence: fence, collection: ""})
		})
	}
}

// fixture is the namespace, the unit and the ID of the collection of one case.
type fixture struct {
	unit       identity.Object
	fence      namespace.Fence
	collection string
}

func setUp(t *testing.T, h Harness) fixture {
	t.Helper()

	fence, err := h.Domain.CreateNamespace(t.Context(), ns)
	if err != nil {
		t.Fatalf("CreateNamespace() = %v", err)
	}

	u, err := h.Domain.CreateUnit(t.Context(), fence, "opentofu", "databases-orders-db")
	if err != nil {
		t.Fatalf("CreateUnit() = %v", err)
	}

	id, err := h.Domain.CreateCollection(t.Context(), fence, unitCollection)
	if err != nil {
		t.Fatalf("CreateCollection() = %v", err)
	}

	f := fixture{unit: u, fence: fence, collection: id}

	// Each document of the suite pins version 1 of this blueprint.
	b := BlueprintHarness{Blueprints: h.Blueprints, Domain: h.Domain}
	putDraft(t, b, f, blueprint("postgres", "PostgreSQL"), 0)
	publish(t, b, f, "postgres", 1)

	return f
}

func ref() selfservice.RequestRef {
	return selfservice.RequestRef{Namespace: ns, Blueprint: "postgres", Name: "orders-db"}
}

func document(size string) selfservice.Document {
	return selfservice.Document{
		Blueprint: selfservice.BlueprintPin{Name: "postgres", Version: 1},
		Ensure:    selfservice.EnsurePresent,
		Home: &selfservice.Home{
			Kind: selfservice.HomeGit, Connection: "", Repository: "payments/infra", Ref: "main", Delivery: "",
		},
		Inputs:        map[string]json.RawMessage{"size": json.RawMessage(`"` + size + `"`)},
		Name:          "orders-db",
		Namespace:     ns,
		SchemaVersion: 1,
	}
}

func entry(action identity.Action, object string) audit.Entry {
	return audit.Entry{
		At: time.Now().UTC(), Namespace: ns, Subject: "alice", IDPSubject: "", TokenID: "",
		Action: string(action), Object: object, Version: "", ValuePath: "", ValueCount: nil, Changes: nil,
		SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange,
		Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion:  0,
		Reason:        "",
		PrincipalKind: "",
		JobID:         "",
		Origin:        nil,
	}
}

// submission returns a submit of size on req, which is the zero request for
// a first submit.
func submission(f fixture, req selfservice.Request, op selfservice.Operation, size string) *selfservice.Submission {
	if req.ID == "" {
		req = selfservice.Request{
			CreatedAt: time.Time{},
			UpdatedAt: time.Time{},
			Unit:      f.unit,
			ID:        "",
			Ref:       ref(),
			Home: selfservice.Home{
				Kind:       selfservice.HomeGit,
				Connection: "",
				Repository: "payments/infra",
				Ref:        "main",
				Delivery:   "",
			},
			Ensure:    "",
			UnitName:  "databases-orders-db",
			QuotaKeys: nil,
			Last:      0,
			Applied:   0,
			Version:   0,
		}
	}

	return &selfservice.Submission{
		Request: req,
		Revision: selfservice.Revision{
			CreatedAt: time.Time{}, UpdatedAt: time.Time{}, BreakGlass: nil, Request: req.ID,
			Origin: selfservice.OriginAPI, State: selfservice.StateAccepted, Operation: op, Job: "", JobVersion: 0,
			Commit: "", Reason: "", SubmittedBy: "alice", Agent: "", Reservation: "", KeyID: "",
			Document:  document(size),
			Decision:  policy.Combined{Effect: policy.EffectAllow, Reasons: nil, Approvals: nil},
			Decisions: nil, Applied: nil, Failures: nil, Usage: nil, Number: 0, BlueprintVersion: 1,
			Deadline: selfservice.RevisionDeadline(selfservice.OriginAPI, time.Now().UTC()),
		},
		Audit:      []audit.Entry{entry(selfservice.ActionSelfServiceRequest, "payments/postgres")},
		Quota:      nil,
		Provision:  nil,
		Supersedes: 0,
	}
}

func submit(t *testing.T, h Harness, s *selfservice.Submission, f fixture) (selfservice.Request, selfservice.Revision) {
	t.Helper()

	req, rev, err := h.Requests.Submit(t.Context(), s, f.fence)
	if err != nil {
		t.Fatalf("Submit() = %v", err)
	}

	return req, rev
}

// change returns a change of the first revision of req to to.
func change(req *selfservice.Request, to selfservice.RevisionState) selfservice.RevisionChange {
	c := selfservice.RevisionChange{
		Ref: req.Ref, To: to, Job: "", JobVersion: 0, Reason: "", Failures: nil, Applied: nil, Unit: identity.Object{},
		Provision: nil, Number: 1, Version: req.Version,
	}

	if to == selfservice.StateApplied {
		c.Applied = applied(workstation())
	}

	return c
}

// workstation returns the facts of a state write of a person with an access
// token.
func workstation() selfservice.AppliedFacts {
	return selfservice.AppliedFacts{
		Version: "sv-1", Subject: "bob", PrincipalKind: identity.KindPerson,
		Credential: identity.CredentialAccessToken, TokenID: "tok-1", Bootstrap: false, Job: "", NoWrite: false,
	}
}

func applied(f selfservice.AppliedFacts) *selfservice.Applied {
	a, err := selfservice.NewApplied(f)
	if err != nil {
		panic(err)
	}

	return a
}

// saying returns e with the changes of a, as the caller of Change writes them.
func saying(e audit.Entry, a *selfservice.Applied) []audit.Entry {
	if a != nil {
		e.Changes = a.Changes()
	}

	return []audit.Entry{e}
}

// none is the zero request, for a first submit.
func none() selfservice.Request {
	var r selfservice.Request

	return r
}

func get(t *testing.T, h Harness) selfservice.Request {
	t.Helper()

	req, err := h.Requests.Get(t.Context(), ref())
	if err != nil {
		t.Fatalf("Get() = %v", err)
	}

	return req
}
