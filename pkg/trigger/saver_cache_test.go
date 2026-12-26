package trigger_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/testutil/schedulepools"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/trigger"
	"opendustpan.org/opendustpan/pkg/trigger/triggertest"
)

type manualGrants struct {
	dispatchGrants

	change  string
	groups  []access.Subject
	failure error
}

func (g *manualGrants) SubjectsOf(ctx context.Context, subject string) ([]access.Subject, error) {
	if g.failure != nil {
		return nil, g.failure
	}
	subjects, err := g.dispatchGrants.SubjectsOf(ctx, subject)
	return slices.Concat(subjects, g.groups), err
}

// Saver runs after Fire checks the caller. Replace the slices so that the
// request cache still has the grants that the caller had before this change.
func (g *manualGrants) Saver(_ context.Context, subject string) (trigger.SaverRecord, error) {
	switch g.change {
	case "settings":
		g.role.Actions = []identity.Action{identity.ActionUnitRead, trigger.StartAction}
	case "plan":
		g.role.Actions = []identity.Action{identity.ActionUnitRead, trigger.SettingsAction}
	case "source":
		g.groups = nil
	case "store":
		g.failure = errGrantDown
	default:
		// Keep all permissions for the control case.
	}
	return trigger.SaverRecord{Principal: person(subject), ID: saverID(subject)}, nil
}

func (g *manualGrants) grantUnit(t *testing.T, id, role string, subject access.Subject) identity.Object {
	t.Helper()
	obj, err := newUnits().Object(t.Context(), unit(id))
	if err != nil {
		t.Fatal(err)
	}
	var grant access.Grant
	grant.Subject, grant.Object, grant.Role, grant.ID = subject, obj, role, "grant-"+id
	g.grants[id] = grant
	return obj
}

func manualClock() time.Time { return time.UnixMilli(1_800_000_000_000).UTC() }

func (g *manualGrants) manager(
	t *testing.T,
	store *fakeStore,
	starter *countingStarter,
	log *triggertest.Doubles,
) *trigger.Manager {
	t.Helper()
	auth, err := access.NewAuthorizer(
		access.AuthorizerConfig{Store: g, Callers: g, Collections: nil, Units: nil, Principals: g, Now: manualClock},
	)
	if err != nil {
		t.Fatal(err)
	}
	units := newUnits()
	savers, err := trigger.NewSaverCheck(trigger.SaverCheckConfig{Resolver: g, Authorizer: auth, Units: units})
	if err != nil {
		t.Fatal(err)
	}
	d, err := trigger.NewDispatcher(trigger.DispatcherConfig{
		Follows: log, Store: store, Starter: starter, Savers: savers, Units: units, Audit: log,
		Fences: newFences(), Versions: nil, Now: manualClock,
	})
	if err != nil {
		t.Fatal(err)
	}
	m, err := trigger.NewManager(trigger.ManagerConfig{
		Pools:      schedulepools.New(),
		Records:    nil,
		Tokens:     nil,
		Store:      store,
		Dispatcher: d,
		Authorizer: auth,
		Savers:     savers,
		Units:      units,
		Fences:     newFences(),
		Limits:     newLimits(),
		Now:        manualClock,
		NewID:      nil,
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

type manualCase struct {
	change string
	action identity.Action
}

func TestManualSaverRequestCache(t *testing.T) {
	t.Parallel()
	for _, tc := range []manualCase{
		{"current", ""},
		{"settings", trigger.SettingsAction},
		{"plan", trigger.StartAction},
		{"source", identity.ActionUnitRead},
		{"store", ""},
	} {
		t.Run(tc.change, func(t *testing.T) {
			t.Parallel()
			tc.run(t)
		})
	}
}

func (tc manualCase) run(t *testing.T) {
	t.Helper()
	g := new(manualGrants)
	g.change = tc.change
	g.service.ID, g.service.Subject = saverID(ada), ada
	g.role.ID = "role-target"
	g.role.Actions = []identity.Action{identity.ActionUnitRead, trigger.SettingsAction, trigger.StartAction}
	g.groups = []access.Subject{{Kind: access.SubjectGroup, ID: "grp-canary"}}
	g.grants = make(map[string]access.Grant)
	target := g.grantUnit(t, "b", g.role.ID, access.Subject{Kind: access.SubjectPrincipal, ID: g.service.ID})
	source := g.grantUnit(t, "a", access.RoleViewer, g.groups[0])
	store, starter, log := newStore(), newStarter(), triggertest.NewDoubles()
	saved := savedFollows()
	store.triggers[saved.ID] = saved
	m := g.manager(t, store, starter, log)
	var in trigger.FireInput
	in.Request, in.IdempotencyKey = reqInfo(), "retry-key"
	id, err := m.Fire(access.WithRequestCache(t.Context()), person(ada), acme, saved.ID, in)
	entries := log.Refusals(acme)
	if len(store.calls) != 0 || !reflect.DeepEqual(store.triggers[saved.ID], saved) {
		t.Fatal("fire changed the trigger")
	}
	if tc.change == "current" {
		if err != nil || id != "job-1" || starter.started != 1 || len(entries) != 0 {
			t.Fatalf("fire = %q, %v, starts %d, entries %v", id, err, starter.started, entries)
		}
		return
	}
	if id != "" || starter.started != 0 {
		t.Fatalf("fire = %q, %v, starts %d, want saver denial and no start", id, err, starter.started)
	}
	checkManualAudit(t, entries, target)
	tc.checkCause(t, err, target, source)
}

func (tc manualCase) checkCause(t *testing.T, err error, target, source identity.Object) {
	t.Helper()
	if !errors.Is(err, trigger.ErrSaverDenied) {
		t.Fatalf("want saver denial, got %v", err)
	}
	if tc.change == "store" {
		if !errors.Is(err, errGrantDown) {
			t.Fatalf("lost store error: %v", err)
		}
		return
	}
	obj := target
	if tc.change == "source" {
		obj = source
	}
	denied, ok := errors.AsType[*identity.DeniedError](err)
	if !ok || denied.Subject != ada || denied.Action != tc.action || denied.Object != obj {
		t.Fatalf("wrong denial: %v", err)
	}
}

func checkManualAudit(t *testing.T, entries []audit.Entry, target identity.Object) {
	t.Helper()
	var want audit.Entry
	req := reqInfo()
	want.At, want.Namespace, want.Subject, want.TokenID = manualClock(), acme, ada, person(ada).TokenID
	want.Action, want.Object, want.ObjectID = string(trigger.StartAction), target.String(), "b"
	want.Changes = []audit.Change{
		{Key: "trigger", Old: nil, New: "f1", Layer: "", TakesEffect: ""},
		{Key: "trigger-saver", Old: nil, New: ada, Layer: "", TakesEffect: ""},
	}
	want.SourceIP, want.UserAgent, want.Channel, want.RequestID = req.SourceIP, req.UserAgent, req.Channel, req.RequestID
	want.Kind, want.Outcome, want.PrincipalKind = audit.KindChange, audit.OutcomeDenied, string(identity.KindPerson)
	want.Reason = "the last saver of the trigger no longer holds the actions of a start"
	if !reflect.DeepEqual(entries, []audit.Entry{want}) {
		t.Fatalf("entries = %+v, want only %+v", entries, want)
	}
}
