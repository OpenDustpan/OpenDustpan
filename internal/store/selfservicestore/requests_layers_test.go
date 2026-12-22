package selfservicestore_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/policy"
	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/internal/store/selfservicestore"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// permissiveTx is a selfservicestore.RequestTx whose database takes every write
// and finds the same request for every unit. A test with it sees only the
// checks of the shared code, as if each check of the SQL failed. A method that
// it does not set panics.
type permissiveTx struct {
	selfservicestore.RequestTx

	req   selfservicestore.RequestRow
	rev   selfservicestore.RevisionRow
	wrote bool
}

func (*permissiveTx) Now(context.Context) (time.Time, error) {
	return time.UnixMilli(1_700_000_000_000).UTC(), nil
}

func (p *permissiveTx) Request(
	context.Context, selfservice.RequestRef,
) (selfservicestore.RequestRow, bool, error) {
	return p.req, true, nil
}

func (p *permissiveTx) RequestOfUnit(
	context.Context, identity.Object,
) (selfservicestore.RequestRow, bool, error) {
	return p.req, true, nil
}

func (p *permissiveTx) Revision(context.Context, string, int64) (selfservicestore.RevisionRow, bool, error) {
	return p.rev, true, nil
}

func (p *permissiveTx) UpdateRequest(context.Context, *selfservicestore.RequestRow) (bool, error) {
	p.wrote = true

	return true, nil
}

func (p *permissiveTx) UpdateRevision(context.Context, *selfservicestore.RevisionRow) (bool, error) {
	p.wrote = true

	return true, nil
}

func (*permissiveTx) VersionExists(context.Context, selfservice.BlueprintRef, int64) (bool, error) {
	return true, nil
}

func (*permissiveTx) UnitExists(context.Context, identity.Object) (bool, error) { return true, nil }

func (*permissiveTx) Append(context.Context, []audit.Entry) error { return nil }

// permissiveRunner runs each function with tx and checks no fence. A nil tx
// fails the call, so a test sees that a check comes before the transaction.
type permissiveRunner struct {
	tx *permissiveTx
}

var errOpened = errors.New("the store opened a transaction")

func (r permissiveRunner) Write(
	_ context.Context, _ namespace.Fence, fn func(selfservicestore.RequestTx) error,
) error {
	if r.tx == nil {
		return errOpened
	}

	return fn(r.tx)
}

func (r permissiveRunner) Read(ctx context.Context, fn func(selfservicestore.RequestTx) error) error {
	return r.Write(ctx, namespace.Fence{Namespace: "", FailoverVersion: 0}, fn)
}

func layerRef() selfservice.RequestRef {
	return selfservice.RequestRef{Namespace: "payments", Blueprint: "postgres", Name: "orders-db"}
}

func layerFence() namespace.Fence {
	return namespace.Fence{Namespace: "payments", FailoverVersion: 1}
}

func layerSubmission() *selfservice.Submission {
	var s selfservice.Submission

	s.Request.Ref, s.Request.UnitName = layerRef(), "databases/orders-db"
	s.Revision.Origin, s.Revision.Operation = selfservice.OriginAPI, selfservice.OperationCreate
	s.Revision.Decision.Effect, s.Revision.BlueprintVersion = policy.EffectAllow, 1
	s.Revision.Deadline = time.UnixMilli(1_800_000_000_000).UTC()
	s.Revision.Document = selfservice.Document{
		Blueprint: selfservice.BlueprintPin{Name: "postgres", Version: 1}, Ensure: "", Home: nil,
		Inputs: map[string]json.RawMessage{}, Name: "orders-db", Namespace: "payments", SchemaVersion: 1,
	}

	s.Audit = layerEntries()

	return &s
}

func layerEntries() []audit.Entry {
	var e audit.Entry

	e.At, e.Namespace, e.Subject = time.UnixMilli(1_700_000_000_000).UTC(), "payments", "alice"
	e.Action, e.Object = string(selfservice.ActionSelfServiceRequest), "payments/postgres"
	e.Channel, e.Kind, e.Outcome = audit.ChannelAPI, audit.KindChange, audit.OutcomeSuccess

	return []audit.Entry{e}
}

// TestRequestStoreChecksSubmitsBeforeTheTransaction proves that the check of the
// submission alone stops a hostile submit, with no help from the check of the
// rows or from the database.
func TestRequestStoreChecksSubmitsBeforeTheTransaction(t *testing.T) {
	t.Parallel()

	store := selfservicestore.NewRequestStore(permissiveRunner{tx: nil})

	if _, _, err := store.Submit(t.Context(), layerSubmission(), layerFence()); !errors.Is(err, errOpened) {
		t.Fatalf("Submit(valid) = %v, want a transaction", err)
	}

	for _, tc := range []struct {
		change func(s *selfservice.Submission)
		name   string
	}{
		{func(s *selfservice.Submission) { s.Revision.Document.Name = "other" }, "a document of another request"},
		{func(s *selfservice.Submission) { s.Revision.Deadline = time.Time{} }, "no deadline"},
	} {
		s := layerSubmission()
		tc.change(s)

		if _, _, err := store.Submit(t.Context(), s, layerFence()); !errors.Is(err, selfservice.ErrInvalid) {
			t.Errorf("Submit(%s) = %v, want ErrInvalid", tc.name, err)
		}
	}
}

func layerTx(state selfservice.RevisionState) *permissiveTx {
	const document = `{"blueprint":{"name":"postgres","version":1},"inputs":{},"name":"orders-db",` +
		`"namespace":"payments","schemaVersion":1}`

	return &permissiveTx{
		RequestTx: nil,
		req: selfservicestore.RequestRow{
			Namespace:       "payments",
			ID:              "req-1",
			Blueprint:       "postgres",
			Name:            "orders-db",
			HomeJSON:        `{"kind":"opendustpan"}`,
			Ensure:          "",
			UnitName:        "databases/orders-db",
			UnitTool:        "",
			UnitID:          "",
			UnitCurrentName: "",
			QuotaScopesJSON: "[]",
			LastRevision:    1,
			AppliedRevision: 0,
			Version:         1,
			CreatedAtMs:     1,
			UpdatedAtMs:     1,
		},
		rev: selfservicestore.RevisionRow{
			Namespace: "payments", Blueprint: "postgres", Name: "orders-db", RequestID: "req-1",
			Origin: string(selfservice.OriginGit), State: string(state), Operation: string(selfservice.OperationUpdate),
			GitCommit: "c0ffee", JobID: "", SubmittedBy: "alice", Agent: "", Reason: "", ReservationID: "",
			DocumentJSON: document, RecordJSON: `{"decision":{"effect":"allow"}}`, Number: 1, BlueprintVersion: 1,
			JobVersion: 0, DeadlineAtMs: 1_700_003_600_000, CreatedAtMs: 1, UpdatedAtMs: 1,
		},
		wrote: false,
	}
}

// TestRequestStoreExtendRefusesAnEndedRevision proves that the shared code alone
// refuses a new deadline of a terminal revision. The update has the same guard
// in its WHERE clause.
func TestRequestStoreExtendRefusesAnEndedRevision(t *testing.T) {
	t.Parallel()

	for state, want := range map[selfservice.RevisionState]error{
		selfservice.StateRunning: nil, selfservice.StateFailed: selfservice.ErrFinished,
	} {
		tx := layerTx(state)
		_, err := selfservicestore.NewRequestStore(permissiveRunner{tx: tx}).Extend(t.Context(),
			selfservice.DeadlineChange{
				Ref: layerRef(), Deadline: time.UnixMilli(1_900_000_000_000).UTC(), Number: 1, Version: 1,
			}, layerFence(), layerEntries())

		if !errors.Is(err, want) || tx.wrote != (want == nil) {
			t.Errorf("Extend(%s) = %v and wrote %v, want %v", state, err, tx.wrote, want)
		}
	}
}

// TestRequestStoreObserveNeedsAUnitID proves that the shared code alone never
// matches a unit with no ID. The query has the same guard.
func TestRequestStoreObserveNeedsAUnitID(t *testing.T) {
	t.Parallel()

	u, err := identity.UnitObject("opentofu", "payments", "databases/orders-db")
	if err != nil {
		t.Fatalf("unit reference: %v", err)
	}

	for id, want := range map[string]bool{"": false, "ws-1": true} {
		tx := layerTx(selfservice.StateAwaitingState)
		_, ok, observeErr := selfservicestore.NewRequestStore(permissiveRunner{tx: tx}).ObserveStateVersion(t.Context(),
			job.StateVersion{
				Unit: u.WithUnitID(id), VersionID: "", Commit: "c0ffee", Job: "",
				At: time.UnixMilli(1_700_000_000_000).UTC(), Final: true,
			}, layerFence())

		if observeErr != nil || ok != want || tx.wrote != want {
			t.Errorf(
				"ObserveStateVersion(unit ID %q) = %v, %v and wrote %v, want %v",
				id,
				ok,
				observeErr,
				tx.wrote,
				want,
			)
		}
	}
}

// otherToolTx is a permissiveTx with no stored request, whose writer of units
// makes a unit of another tool.
type otherToolTx struct{ permissiveTx }

func (*otherToolTx) Request(context.Context, selfservice.RequestRef) (selfservicestore.RequestRow, bool, error) {
	var none selfservicestore.RequestRow

	return none, false, nil
}

func (*otherToolTx) CountRequests(context.Context, namespace.Name) (int64, error) { return 0, nil }
func (*otherToolTx) CountInFlight(context.Context, namespace.Name) (int64, error) { return 0, nil }

func (*otherToolTx) Provision(_ context.Context, p selfservice.Provision) (identity.Object, error) {
	u, err := identity.UnitObject("pulumi", p.Ref.Namespace, p.Unit)
	if err != nil {
		return identity.Object{}, err
	}

	return u.WithUnitID("ws-1"), nil
}

type otherToolRunner struct{ permissiveRunner }

func (otherToolRunner) Write(_ context.Context, _ namespace.Fence, fn func(selfservicestore.RequestTx) error) error {
	return fn(&otherToolTx{permissiveTx: *layerTx(selfservice.StateFailed)})
}

// TestRequestStoreRefusesAUnitOfAnotherTool proves that the shared code alone
// refuses the answer of a writer of units for another tool, when the inventory
// check finds the unit.
func TestRequestStoreRefusesAUnitOfAnotherTool(t *testing.T) {
	t.Parallel()

	s := layerSubmission()
	s.Request.Home.Kind = selfservice.HomeOpenDustpan
	s.Provision = &selfservice.Provision{
		Request: "", Tool: "opentofu", Unit: s.Request.UnitName, Ref: s.Request.Ref,
		Blueprint: selfservice.BlueprintRef{Namespace: "payments", Name: "postgres"}, Version: 1,
	}

	store := selfservicestore.NewRequestStore(otherToolRunner{permissiveRunner{tx: nil}})
	if _, _, err := store.Submit(t.Context(), s, layerFence()); !errors.Is(err, selfservice.ErrInvalid) {
		t.Errorf("Submit(a unit of another tool) = %v, want ErrInvalid", err)
	}
}
