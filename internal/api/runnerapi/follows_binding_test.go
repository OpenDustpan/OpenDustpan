package runnerapi_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/internal/triggersvc"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/store/storetest"
	"opendustpan.org/opendustpan/pkg/trigger"
)

func (p *followsPlan) manager(t *testing.T, auth identity.Authorizer, check trigger.SaverCheck) *trigger.Manager {
	t.Helper()
	st := p.records
	var cfg accesstoken.Config
	cfg.Store, cfg.Audit, cfg.Principals, cfg.Authorizer, cfg.Now = st, st, st, auth, followsNow
	cfg.Reach = access.ReachConfig{
		Grants:      st,
		Roles:       st,
		Callers:     st,
		Principals:  st,
		Collections: nil,
		Units:       nil,
		Settings:    access.FixedSettings(true),
		Now:         followsNow,
	}
	guard, err := job.NewFreshGuard(nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Guard = guard
	svc, err := accesstoken.NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var limits trigger.LimitReader
	switch db := st.(type) {
	case *sqlite.Store:
		limits = db.TriggerLimits()
	case *postgres.Store:
		limits = db.TriggerLimits()
	default:
		t.Fatal("missing trigger limits")
	}
	m, err := trigger.NewManager(
		trigger.ManagerConfig{
			Records: p, Tokens: svc,
			Fences:     p,
			Dispatcher: p.dispatch,
			Units:      p,
			Savers:     check,
			Authorizer: auth,
			Store:      p.Store,
			Limits:     limits,
			Pools:      jobsPoolOf{},
			Now:        followsNow,
			NewID:      func() trigger.ID { return p.row.ID },
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func (p *followsPlan) service(t *testing.T) string {
	t.Helper()
	var actor principal.Principal
	actor.ID, actor.Subject, actor.DisplayName = "prn-ci", "ci-plan", "CI"
	actor.Namespace, actor.Kind, actor.Source = p.row.Unit.Namespace, principal.KindService, principal.SourceLocal
	actor.CreatedAt, actor.UpdatedAt = followsNow(), followsNow()
	f, entry := storetest.GrantWrite(
		t,
		p.records,
		identity.NamespaceObject(actor.Namespace),
		followsNow(),
		principal.Ref(actor.ID),
	)
	if err := p.records.CreateNamespacePrincipal(t.Context(), actor, f, entry); err != nil {
		t.Fatal(err)
	}
	return actor.ID
}

func (p *followsPlan) delegate(t *testing.T, id string) {
	t.Helper()
	var g access.Grant
	g.ID, g.Object, g.Role = "grt-act-as", identity.PrincipalObject(id), access.RoleTokenManager
	g.Subject = access.Subject{Kind: access.SubjectPrincipal, ID: p.row.LastSaverID}
	g.CreatedBy, g.CreatedAt = "admin", followsNow()
	f, entry := storetest.GrantWrite(t, p.records, g.Object, followsNow(), "grant:test")
	if err := p.records.CreateGrant(t.Context(), g, f, entry, nil); err != nil {
		t.Fatal(err)
	}
}

func (p *followsPlan) save(t *testing.T, auth identity.Authorizer, check trigger.SaverCheck, mode string) {
	t.Helper()
	m := p.manager(t, auth, check)
	ctx := t.Context()
	caller, err := (triggersvc.SaverRecords{Records: p.records}).Saver(ctx, p.row.LastSaver)
	if err != nil {
		t.Fatal(err)
	}
	var in trigger.SaveInput
	var info trigger.RequestInfo
	in.Kind, in.UnitID, in.SourceID = p.row.Kind, p.row.Unit.ID, p.row.Source.ID
	in.Namespace, in.Enabled = p.row.Unit.Namespace, true
	if mode != "missing" && mode != "restored" {
		in.RunAsID = p.service(t)
		_, err = m.Create(ctx, caller.Principal, info, in)
		if !errors.Is(err, trigger.ErrRunAs) || p.sourceReads+p.actorReads != 0 {
			t.Fatal("save without act-as reached the source or succeeded")
		}
		p.delegate(t, in.RunAsID)
	}
	saved, err := m.Create(ctx, caller.Principal, info, in)
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	row, err := p.Store.Get(ctx, in.Namespace, saved.ID)
	if err != nil || row != saved || row.RunAsID != in.RunAsID || row.LastSaverID != caller.ID {
		t.Fatal("wrong stored binding")
	}
	p.row = row
	p.sourceReads = 0
}

// lateBinding changes one precondition after all manager checks pass.
type lateBinding struct {
	trigger.Store

	before func(*trigger.Trigger)
}

func (s lateBinding) PutBound(
	ctx context.Context,
	row trigger.Trigger,
	f namespace.Fence,
	e audit.Entry,
	b trigger.Binding,
) error {
	s.before(&row)
	return s.Store.PutBound(ctx, row, f, e, b)
}

// Defense in depth: bypass the manager and try to replace a bound row
// with an unbound row through the ordinary store method.
func TestFollowsBindingCannotBeCleared(t *testing.T) {
	t.Parallel()
	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()
			session := newFollowsSession(t, b)
			p := newFollowsPlan(t, session.env, session.st, createTokenPool(t, session.env, 0))
			p.wire(t, session.env, session.auth, "manual")
			row := p.row
			row.RunAsID = ""
			f, entry := storetest.GrantWrite(
				t,
				p.records,
				identity.NamespaceObject(row.Unit.Namespace),
				followsNow(),
				"trigger:put",
			)
			entry.Subject = row.LastSaver
			if err := p.Put(t.Context(), row, f, entry); !errors.Is(err, trigger.ErrRunAs) {
				t.Fatal("ordinary put did not refuse a cleared binding")
			}
			p.checkUnchanged(t)
		})
	}
}

func TestFollowsBindingAtWrite(t *testing.T) {
	t.Parallel()
	for _, b := range backends() {
		for _, mode := range []string{"revoked", "different row", "disabled", "clear"} {
			t.Run(b.name+"/"+mode, func(t *testing.T) {
				t.Parallel()
				checkLateBinding(t, b, mode)
			})
		}
	}
}

func checkLateBinding(t *testing.T, b backend, mode string) {
	t.Helper()
	session := newFollowsSession(t, b)
	p := newFollowsPlan(t, session.env, session.st, createTokenPool(t, session.env, 0))
	p.wire(t, session.env, session.auth, "manual")
	ctx := t.Context()
	resolver := triggersvc.SaverRecords{Records: p.records}
	caller, err := resolver.Saver(ctx, p.row.LastSaver)
	if err != nil {
		t.Fatal(err)
	}
	check, err := trigger.NewSaverCheck(
		trigger.SaverCheckConfig{Resolver: resolver, Authorizer: session.auth, Units: p},
	)
	if err != nil {
		t.Fatal(err)
	}
	called := false
	p.Store = lateBinding{Store: p.Store, before: func(row *trigger.Trigger) {
		called = true
		p.changeBinding(t, mode, row)
	}}
	m := p.manager(t, session.auth, check)
	checkSelectionView(t, m, caller.Principal, p.row)
	in := trigger.SaveInput{
		Namespace: p.row.Unit.Namespace,
		UnitID:    p.row.Unit.ID,
		Kind:      p.row.Kind,
		Frequency: p.row.Frequency,
		SourceID:  p.row.Source.ID,
		RunAsID:   p.row.RunAsID,
		Enabled:   false,
	}
	if mode == "clear" {
		in.RunAsID = ""
	}
	var info trigger.RequestInfo
	var zero trigger.Trigger
	got, err := m.Replace(ctx, caller.Principal, info, p.row.ID, in)
	if !errors.Is(err, trigger.ErrRunAs) || got != zero || called != (mode != "clear") {
		t.Fatal("wrong binding refusal or write stage")
	}
	p.checkUnchanged(t)
	if mode == "revoked" {
		want := p.row
		want.RunAsID = ""
		checkSelectionView(t, m, caller.Principal, want)
	}
}

func checkSelectionView(t *testing.T, m *trigger.Manager, caller identity.Principal, want trigger.Trigger) {
	t.Helper()
	got, obj, err := m.Get(t.Context(), caller, want.Unit.Namespace, want.ID)
	if err != nil || got != want || obj.UnitID() != want.Unit.ID {
		t.Fatal("wrong selection or trigger identity on get")
	}
	list, err := m.List(t.Context(), caller, want.Unit.Namespace, want.Unit.ID)
	if err != nil || len(list) != 1 || list[0] != want {
		t.Fatal("wrong selection or trigger identity on list")
	}
}

func (p *followsPlan) checkUnchanged(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	stored, err := p.Store.Get(ctx, p.row.Unit.Namespace, p.row.ID)
	if err != nil || stored != p.row {
		t.Fatal("refusal changed the trigger")
	}
	list, err := p.records.List(ctx, p.row.Unit.Namespace, tokenAuditPage())
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for i := range list.Entries {
		if holdsChange(list.Entries[i], "trigger", string(p.row.ID)) {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("trigger entries = %d, want the initial save only", count)
	}
}

func (p *followsPlan) changeBinding(t *testing.T, mode string, row *trigger.Trigger) {
	t.Helper()
	switch mode {
	case "revoked":
		f, e := storetest.GrantWrite(t, p.records, identity.PrincipalObject(row.RunAsID), followsNow(), "grant:test")
		if err := p.records.RevokeGrant(t.Context(), "grt-act-as", f, e, nil); err != nil {
			t.Fatal(err)
		}
	case "disabled":
		p.disableActor(t)
	case "different row":
		row.ID = "trg-canary"
	default:
		t.Fatal("unexpected binding write")
	}
}

func (p *followsPlan) disableActor(t *testing.T) {
	t.Helper()
	entry := storetest.ServerChange(followsNow(), principal.Ref(p.row.RunAsID))
	if err := p.records.DisablePrincipal(t.Context(), p.row.RunAsID, entry); err != nil {
		t.Fatal(err)
	}
}

// GetPrincipal counts selected service lookups independently of the
// authorizer's own reads of the grants.
func (p *followsPlan) GetPrincipal(ctx context.Context, id string) (principal.Principal, error) {
	p.actorReads++
	return p.records.GetPrincipal(ctx, id)
}

// jobsPoolOf gives each namespace one runner pool for jobs, so that a trigger
// save passes the pool check.
type jobsPoolOf struct{}

// Pools implements trigger.PoolReader.
func (jobsPoolOf) Pools(_ context.Context, ns namespace.Name) ([]runner.Pool, error) {
	return []runner.Pool{
		{
			ID:             "pool-1",
			Namespace:      ns,
			Name:           "jobs",
			Purpose:        runner.PurposeJobs,
			Lease:          0,
			Concurrency:    0,
			Isolation:      nil,
			GitCredentials: runner.GitCredentials{Mode: "", Helper: ""},
			CreatedAt:      time.Time{},
			UpdatedAt:      time.Time{},
		},
	}, nil
}
