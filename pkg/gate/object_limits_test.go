package gate_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/gate/cedargo"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	principalpkg "opendustpan.org/opendustpan/pkg/principal"
)

// objectOf returns the object that ParseObject reads from ref, and fails the
// test when ref names none.
func objectOf(t *testing.T, ref string) identity.Object {
	t.Helper()

	obj, err := identity.ParseObject(ref)
	if err != nil {
		t.Fatalf("parse object %q: %v", ref, err)
	}

	return obj
}

// profileOf returns a profile of the namespace acme.
func profileOf(t *testing.T) identity.Object {
	t.Helper()

	obj, err := identity.ProfileObject("acme", "prf-a1b2c3")
	if err != nil {
		t.Fatal(err)
	}

	return obj
}

// putScopeLimit stores a limit at scope. A limit of the installation takes the
// zero fence.
func (e swEnv) putScopeLimit(t *testing.T, scope gate.Scope, policy string) {
	t.Helper()

	if scope != gate.InstallationScope() {
		e.putLimit(t, scope, "limit-1", policy)

		return
	}

	var none namespace.Fence

	entry := swEntry()
	entry.Namespace, entry.Action, entry.Object = audit.ServerScope, "installation:manage-gates", "@server"

	l := gate.AccessLimit{Scope: scope, ID: "limit-1", Version: 0, Policy: policy}
	if _, err := e.store.AccessLimits().Put(t.Context(), l, 0, none, entry); err != nil {
		t.Fatalf("put limit of the installation: %v", err)
	}
}

// TestObjectChain proves which scopes hold each kind of object, and that the
// zero object is refused: it must never read as an object with no limit.
func TestObjectChain(t *testing.T) {
	t.Parallel()

	inst, ns := gate.InstallationScope(), gate.NamespaceScope("acme")

	for name, tc := range map[string]struct {
		obj  identity.Object
		want []gate.Scope
	}{
		"the installation": {identity.ServerObject(), []gate.Scope{inst}},
		"the caller":       {identity.CallerObject(), []gate.Scope{inst}},
		"a principal":      {identity.PrincipalObject("prn-1"), []gate.Scope{inst}},
		"a namespace":      {identity.NamespaceObject("acme"), []gate.Scope{inst, ns}},
		"a profile":        {profileOf(t), []gate.Scope{inst, ns}},
		"a collection": {
			identity.CollectionObject("acme", "Prod"), []gate.Scope{inst, ns, gate.CollectionScope("acme", "prod")},
		},
		"a unit": {objectOf(t, "opentofu:acme/web"), []gate.Scope{inst, ns, swUnitScope(t, "web")}},
	} {
		got, err := gate.ObjectChain(tc.obj, "")
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%s: ObjectChain() = %v, %v, want %v", name, got, err, tc.want)
		}
	}

	var zero identity.Object
	if got, err := gate.ObjectChain(zero, ""); !errors.Is(err, gate.ErrInvalid) {
		t.Fatalf("ObjectChain(zero object) = %v, %v, want ErrInvalid", got, err)
	}
}

const forbidServiceCalls = `forbid (principal, action, resource) when { context.principal.kind == "service" };`

// wantAccessRecord fails the test when the record id of ns does not explain the
// refusal of a call on obj by one limit.
func (e swEnv) wantAccessRecord(t *testing.T, ns namespace.Name, id gate.RecordID, obj identity.Object) {
	t.Helper()

	rec, err := e.store.Records().Get(t.Context(), ns, id)
	if err != nil {
		t.Fatalf("read the record of the refusal: %v", err)
	}

	if rec.Access == nil || len(rec.Access.Limits) != 1 {
		t.Fatalf("record = %+v, want the object and one limit", rec)
	}

	if rec.Access.Object != obj.String() || !rec.Access.Limits[0].Matched || rec.Access.Digest == "" {
		t.Fatalf("access = %+v, want %s, the digest and the limit that matched", rec.Access, obj)
	}

	if len(rec.Units) != 0 || rec.Action != string(identity.ActionNamespaceRead) {
		t.Fatalf("record = %+v, want no unit and the action of the call", rec)
	}
}

// TestAccessLimitsOfObjects proves that a limit holds for each kind of object
// in its scope, for no object outside it, and that a grant alone never passes
// it.
func TestAccessLimitsOfObjects(t *testing.T) {
	t.Parallel()

	inst, ns := gate.InstallationScope(), gate.NamespaceScope("acme")
	prod := gate.CollectionScope("acme", "prod")

	for name, tc := range map[string]struct {
		scope   gate.Scope
		subject string
		obj     identity.Object
		record  namespace.Name
	}{
		"installation limit, installation":    {inst, "ci", identity.ServerObject(), audit.ServerScope},
		"installation limit, principal":       {inst, "ci", identity.PrincipalObject("prn-1"), audit.ServerScope},
		"installation limit, namespace":       {inst, "ci", identity.NamespaceObject("acme"), "acme"},
		"installation limit, person":          {inst, "alice", identity.ServerObject(), ""},
		"installation limit, break-glass":     {inst, "glass", identity.ServerObject(), ""},
		"namespace limit, namespace":          {ns, "ci", identity.NamespaceObject("acme"), "acme"},
		"namespace limit, profile":            {ns, "ci", profileOf(t), "acme"},
		"namespace limit, collection":         {ns, "ci", identity.CollectionObject("acme", "prod"), "acme"},
		"namespace limit, installation":       {ns, "ci", identity.ServerObject(), ""},
		"namespace limit, other namespace":    {ns, "ci", identity.NamespaceObject("globex"), ""},
		"collection limit, collection":        {prod, "ci", identity.CollectionObject("acme", "Prod"), "acme"},
		"collection limit, its namespace":     {prod, "ci", identity.NamespaceObject("acme"), ""},
		"collection limit, other collection":  {prod, "ci", identity.CollectionObject("acme", "dev"), ""},
		"namespace limit, job token, profile": {ns, "runner", profileOf(t), "acme"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newSWEnv(t, swUnits{collections: nil, labels: nil}, nil)
			e.putScopeLimit(t, tc.scope, forbidServiceCalls)

			auth := gate.LimitedAuthorizer(grants{allow: map[string]bool{tc.subject: true}}, e.svc)
			err := auth.Authorize(t.Context(), swWrite(t, tc.subject, "web", gate.OperationLock).Principal,
				identity.ActionNamespaceRead, tc.obj)

			if tc.record == "" && err == nil {
				return
			}

			if tc.record == "" || !errors.Is(err, gate.ErrLimited) || !errors.Is(err, identity.ErrDenied) {
				t.Fatalf("Authorize() = %v, want a refusal of the limit: %v", err, tc.record != "")
			}

			refusal, ok := errors.AsType[*gate.RefusalError](err)
			if !ok {
				t.Fatalf("Authorize() = %v, want a refusal with a record", err)
			}

			e.wantAccessRecord(t, tc.record, refusal.Record, tc.obj)
		})
	}
}

// TestNarrowLimitsNeverHoldForTheInstallation proves that the server evaluates
// no limit of a namespace, a collection or a unit for an action on the
// installation, so such a limit cannot take installation:manage-gates away.
func TestNarrowLimitsNeverHoldForTheInstallation(t *testing.T) {
	t.Parallel()

	for name, scope := range map[string]gate.Scope{
		"namespace": gate.NamespaceScope("acme"), "collection": gate.CollectionScope("acme", "prod"),
		"unit": swUnitScope(t, "web"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newSWEnv(t, swUnits{collections: nil, labels: nil}, nil)
			e.putScopeLimit(t, scope, `forbid (principal, action, resource);`)

			for _, action := range []identity.Action{
				identity.ActionInstallationManageGates, identity.ActionInstallationReadGates,
			} {
				err := e.svc.CheckAccess(t.Context(), gate.AccessCall{
					Principal: principal("alice", false), Action: action, Object: identity.ServerObject(),
				})
				if err != nil {
					t.Fatalf("CheckAccess(%s) = %v, want nil", action, err)
				}
			}
		})
	}
}

// TestObjectLimitRefusalsShareOneRecord proves that repeated refusals on an
// object that is not a unit count in one record, and that a refusal of another
// action has its own.
func TestObjectLimitRefusalsShareOneRecord(t *testing.T) {
	t.Parallel()

	e := newSWEnv(t, swUnits{collections: nil, labels: nil}, nil)
	e.putScopeLimit(t, gate.NamespaceScope("acme"), forbidServiceCalls)

	refuse := func(action identity.Action) gate.RecordID {
		err := e.svc.CheckAccess(t.Context(), gate.AccessCall{
			Principal: principal("ci", false), Action: action, Object: identity.NamespaceObject("acme"),
		})

		refusal, ok := errors.AsType[*gate.RefusalError](err)
		if !ok {
			t.Fatalf("CheckAccess() = %v, want a refusal", err)
		}

		return refusal.Record
	}

	first := refuse(identity.ActionNamespaceRead)
	if again := refuse(identity.ActionNamespaceRead); again != first {
		t.Fatalf("second refusal has the record %s, want %s", again, first)
	}

	if other := refuse(identity.ActionNamespaceReadGates); other == first {
		t.Fatal("a refusal of another action shares the record")
	}

	rec, err := e.store.Records().Get(t.Context(), "acme", first)
	if err != nil || rec.Count != 2 {
		t.Fatalf("record count = %d, %v, want 2", rec.Count, err)
	}
}

// TestObjectLimitsFailClosed proves that a call on an object that is not a
// unit is refused when the engine does not answer, when a limit gives an error
// and when the call names no object.
func TestObjectLimitsFailClosed(t *testing.T) {
	t.Parallel()

	ns := gate.NamespaceScope("acme")
	call := gate.AccessCall{
		Principal: principal(
			"alice",
			false,
		),
		Action: identity.ActionNamespaceRead,
		Object: identity.NamespaceObject("acme"),
	}

	broken := newSWEnv(t, swUnits{collections: nil, labels: nil}, errEngineDown)
	broken.putScopeLimit(t, ns, forbidServiceCalls)

	if err := broken.svc.CheckAccess(t.Context(), call); err == nil {
		t.Fatal("CheckAccess with an engine that does not answer = nil, want an error")
	}

	e := newSWEnv(t, swUnits{collections: nil, labels: nil}, nil)
	e.putScopeLimit(t, ns, `forbid (principal, action, resource) when { context.unit.nothing == "x" };`)

	if err := e.svc.CheckAccess(t.Context(), call); !errors.Is(err, gate.ErrRuleFailed) {
		t.Fatalf("CheckAccess with a limit in error = %v, want ErrRuleFailed", err)
	}

	var none identity.Object

	call.Object = none
	if err := e.svc.CheckAccess(t.Context(), call); !errors.Is(err, gate.ErrInvalid) {
		t.Fatalf("CheckAccess with no object = %v, want ErrInvalid", err)
	}
}

// TestObjectLimitRefusalsNameTheirLimit proves that calls that different limits
// refused have records of their own, and that a limit in error does not share
// the record of a limit that matched.
func TestObjectLimitRefusalsNameTheirLimit(t *testing.T) {
	t.Parallel()

	e := newSWEnv(t, swUnits{collections: nil, labels: nil}, nil)
	ns := gate.NamespaceScope("acme")
	onlyOn := func(coll string) string {
		return `forbid (principal, action, resource) when { resource == OpenDustpan::Object::"acme/` + coll + `" };`
	}
	e.putLimit(t, ns, "limit-prod", onlyOn("prod"))
	e.putLimit(t, ns, "limit-dev", onlyOn("dev"))

	refuse := func(coll string) gate.Record {
		err := e.svc.CheckAccess(t.Context(), gate.AccessCall{
			Principal: principal("alice", false), Action: identity.ActionNamespaceRead,
			Object: identity.CollectionObject("acme", coll),
		})

		refusal, ok := errors.AsType[*gate.RefusalError](err)
		if !ok {
			t.Fatalf("CheckAccess(%s) = %v, want a refusal", coll, err)
		}

		rec, err := e.store.Records().Get(t.Context(), "acme", refusal.Record)
		if err != nil {
			t.Fatalf("read the record of %s: %v", coll, err)
		}

		return rec
	}

	prod, dev := refuse("prod"), refuse("dev")
	if prod.ID == dev.ID || dev.Count != 1 || dev.Access.Object != "acme/dev" {
		t.Fatalf("records = %s and %s of %+v, want one for each limit", prod.ID, dev.ID, dev.Access)
	}
}

// TestLimitRefusalOfAMissingNamespaceIsRecorded proves that the refusal of a
// call on a namespace that does not exist has a record at the installation.
func TestLimitRefusalOfAMissingNamespaceIsRecorded(t *testing.T) {
	t.Parallel()

	e := newSWEnv(t, swUnits{collections: nil, labels: nil}, nil)
	e.putScopeLimit(t, gate.InstallationScope(), forbidServiceCalls)

	obj := identity.NamespaceObject("nowhere")
	err := e.svc.CheckAccess(t.Context(), gate.AccessCall{
		Principal: principal("ci", false), Action: identity.ActionNamespaceRead, Object: obj,
	})

	refusal, ok := errors.AsType[*gate.RefusalError](err)
	if !ok || !errors.Is(err, gate.ErrLimited) {
		t.Fatalf("CheckAccess(missing namespace) = %v, want ErrLimited", err)
	}

	e.wantAccessRecord(t, audit.ServerScope, refusal.Record, obj)
}

// TestBreakGlassAccountNeedsNoLimitStore proves that a break-glass account
// keeps its access when the server cannot read the limits, and that no other
// principal does.
func TestBreakGlassAccountNeedsNoLimitStore(t *testing.T) {
	t.Parallel()

	e := newWrappedSWEnv(t, swUnits{collections: nil, labels: nil}, nil, func(st *sqlite.Store) gate.Store {
		return brokenSnapshotStore{Store: st}
	})
	check := func(subject string) error {
		return e.svc.CheckAccess(t.Context(), gate.AccessCall{
			Principal: swWrite(t, subject, "web", gate.OperationLock).Principal,
			Action:    identity.ActionNamespaceRead, Object: identity.ServerObject(),
		})
	}

	if err := check("glass"); err != nil {
		t.Fatalf("CheckAccess(break-glass account) = %v, want nil", err)
	}

	if err := check("alice"); !errors.Is(err, gate.ErrUnavailable) || !errors.Is(err, errSnapshotDown) {
		t.Fatalf("CheckAccess(person) = %v, want ErrUnavailable", err)
	}
}

// brokenSnapshotStore is a gate store that cannot read its configuration.
type brokenSnapshotStore struct{ gate.Store }

func (brokenSnapshotStore) Snapshot(context.Context, []gate.Scope) (gate.Config, error) {
	return gate.Config{}, errSnapshotDown
}

func (brokenSnapshotStore) HasAccessLimits(context.Context) (bool, error) {
	return false, errSnapshotDown
}

// brokenExistenceStore is a gate store that cannot say whether a limit exists,
// but reads the limits.
type brokenExistenceStore struct{ gate.Store }

func (brokenExistenceStore) HasAccessLimits(context.Context) (bool, error) {
	return false, errSnapshotDown
}

// TestUnknownExistenceOfLimitsReadsThem proves that a limit still refuses a call
// when the server cannot read whether a limit exists.
func TestUnknownExistenceOfLimitsReadsThem(t *testing.T) {
	t.Parallel()

	e := newWrappedSWEnv(t, swUnits{collections: nil, labels: nil}, nil, func(st *sqlite.Store) gate.Store {
		return brokenExistenceStore{Store: st}
	})
	e.putScopeLimit(t, gate.NamespaceScope("acme"), forbidServiceCalls)

	err := e.svc.CheckAccess(t.Context(), gate.AccessCall{
		Principal: principal("ci", false),
		Action:    identity.ActionNamespaceRead, Object: identity.NamespaceObject("acme"),
	})
	if !errors.Is(err, gate.ErrLimited) {
		t.Fatalf("CheckAccess with an unknown existence = %v, want ErrLimited", err)
	}

	if !gate.LimitsExist(t.Context(), gate.LimitedAuthorizer(nil, e.svc)) {
		t.Error("LimitsExist with an unknown existence = false, want true: a list would ask for no limit")
	}
}

// refusingSubjects refuses each subject, as the server refuses an agent.
type refusingSubjects struct{}

func (refusingSubjects) Subject(context.Context, identity.Principal) (gate.Subject, error) {
	return gate.Subject{}, identity.ErrDenied
}

// TestSubjectIsReadOnlyUnderALimit proves that a principal that the gates do
// not know keeps each call that no limit covers, and that a limit on the object
// refuses it.
func TestSubjectIsReadOnlyUnderALimit(t *testing.T) {
	t.Parallel()

	e := newSWEnv(t, swUnits{collections: nil, labels: nil}, nil)
	e.putScopeLimit(t, gate.NamespaceScope("acme"), forbidServiceCalls)

	svc, err := gate.NewService(gate.ServiceConfig{
		Store:      e.store,
		Engine:     cedargo.New(),
		Producers:  nil,
		Units:      swUnits{collections: nil, labels: nil},
		Subjects:   refusingSubjects{},
		Fences:     stubFences{},
		Namespaces: noNamespaces,
		KindReader: fixedKind("production"),
		IsDev:      principalpkg.IsDevSubject,
		BreakGlass: nil,
		Authorizer: nil,
		Now:        nil,
		Log:        slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	call := func(ns namespace.Name) error {
		return svc.CheckAccess(t.Context(), gate.AccessCall{
			Principal: principal(
				"dusty",
				false,
			),
			Action: identity.ActionNamespaceRead,
			Object: identity.NamespaceObject(ns),
		})
	}

	if err := call("globex"); err != nil {
		t.Fatalf("CheckAccess on an object with no limit = %v, want nil", err)
	}

	if err := call("acme"); !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("CheckAccess under a limit = %v, want identity.ErrDenied", err)
	}
}

// countingExistenceStore counts how often the service asks whether a limit
// exists.
type countingExistenceStore struct {
	gate.Store

	asked *atomic.Int64
}

func (c countingExistenceStore) HasAccessLimits(ctx context.Context) (bool, error) {
	c.asked.Add(1)

	exists, err := c.Store.HasAccessLimits(ctx)
	if err != nil {
		return false, fmt.Errorf("counting store: %w", err)
	}

	return exists, nil
}

// TestLimitMemoServesOneRequest proves that one request asks one time whether a
// limit exists, that a new limit holds for the next request and for a check
// that keeps no reads, and that a context without a memo asks for each call.
func TestLimitMemoServesOneRequest(t *testing.T) {
	t.Parallel()

	var asked atomic.Int64

	// The clock of the service: the seconds after start.
	var elapsed atomic.Int64

	start := configNow()
	e := newBreakGlassSWEnv(t, swSetup{
		log:   slog.New(slog.DiscardHandler),
		units: swUnits{collections: nil, labels: nil}, engineErr: nil, checkErr: nil,
		wrap:       func(st *sqlite.Store) gate.Store { return countingExistenceStore{Store: st, asked: &asked} },
		breakGlass: nil, producers: nil, kinds: fixedKind("production"),
		now: func() time.Time { return start.Add(time.Duration(elapsed.Load()) * time.Second) },
	})
	check := func(ctx context.Context) error {
		return e.svc.CheckAccess(ctx, gate.AccessCall{
			Principal: principal("ci", false),
			Action:    identity.ActionNamespaceRead, Object: identity.NamespaceObject("acme"),
		})
	}
	request := access.WithRequestCache(t.Context())

	for range 3 {
		if err := check(request); err != nil {
			t.Fatalf("CheckAccess with no limit = %v, want nil", err)
		}
	}

	if got := asked.Load(); got != 1 {
		t.Fatalf("one request asked %d times, want 1", got)
	}

	body := access.WithRequestCache(t.Context())
	if err := check(body); err != nil {
		t.Fatalf("check before the body = %v", err)
	}

	e.putScopeLimit(t, gate.NamespaceScope("acme"), forbidServiceCalls)
	access.ForgetRequestCache(body)

	for name, ctx := range map[string]context.Context{
		"end of the body": body,
		"next request":    access.WithRequestCache(t.Context()),
		"fresh check":     access.WithoutRequestCache(request),
		"no request":      t.Context(),
	} {
		if err := check(ctx); !errors.Is(err, gate.ErrLimited) {
			t.Errorf("CheckAccess(%s) after a new limit = %v, want ErrLimited", name, err)
		}
	}

	if err := check(request); err != nil {
		t.Errorf("CheckAccess of the same request = %v, want the answer that it keeps", err)
	}

	// A request that waits does not keep the answer, and neither does a request
	// under a clock that goes back.
	for _, seconds := range []int64{1, -1} {
		elapsed.Store(seconds)

		if err := check(request); !errors.Is(err, gate.ErrLimited) {
			t.Errorf("CheckAccess %d seconds later = %v, want ErrLimited", seconds, err)
		}
	}
}
