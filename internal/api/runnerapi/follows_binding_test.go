package runnerapi_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/triggers"
	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/internal/testutil/schedulepools"
	"opendustpan.org/opendustpan/internal/triggersvc"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/principal/principaltest"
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
	pools := schedulepools.New()
	pools.Rows[0].Namespace = p.row.Unit.Namespace
	m, err := trigger.NewManager(
		trigger.ManagerConfig{
			Pools:   pools,
			Records: p, Tokens: svc,
			Fences:     p,
			Dispatcher: p.dispatch,
			Units:      p,
			Savers:     check,
			Authorizer: auth,
			Store:      p.Store,
			Limits:     p.bindingLimits(t),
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
	actor = principaltest.AsNamespaceService(actor)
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

func (p *followsPlan) delegate(t *testing.T, id, mode string) {
	t.Helper()
	var g access.Grant
	g.ID, g.Object, g.Role = "grt-act-as", identity.PrincipalObject(id), access.RoleTokenManager
	if mode == "reach" {
		g.Object = identity.ServerObject()
	}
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
	in.Frequency = p.row.Frequency
	in.Namespace, in.Enabled = p.row.Unit.Namespace, true
	if mode != "missing" && mode != "restored" {
		in.RunAsID = p.service(t)
		_, err = m.Create(ctx, caller.Principal, info, in)
		if !errors.Is(err, trigger.ErrRunAs) || p.sourceReads+p.actorReads != 0 {
			t.Fatal("save without act-as reached the source or succeeded")
		}
		p.delegate(t, in.RunAsID, mode)
	}
	if in.Kind == trigger.KindSchedule {
		p.row.RunAsID = in.RunAsID
		p.saveScheduleHTTP(t, m, auth, caller.Principal, http.MethodPost)
		return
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
		for _, mode := range []string{"revoked", "different row", "disabled", "clear", "pool deleted"} {
			t.Run(b.name+"/"+mode, func(t *testing.T) {
				t.Parallel()
				checkLateBinding(t, b, mode, trigger.KindFollows)
			})
		}
	}
}

func TestScheduleBindingAtWrite(t *testing.T) {
	t.Parallel()
	for _, b := range backends() {
		for _, mode := range []string{"revoked", "different row", "disabled", "clear", "replace", "reach", "saver", "pool deleted"} {
			t.Run(b.name+"/"+mode, func(t *testing.T) {
				t.Parallel()
				checkLateBinding(t, b, mode, trigger.KindSchedule)
			})
		}
	}
}

// TestCheckBindingAlone calls the check of the manager with one wrong condition
// at a time. The write transaction, which checks again, does not run.
func TestCheckBindingAlone(t *testing.T) {
	t.Parallel()
	for _, b := range backends() {
		for _, mode := range []string{"valid", "kind", "disabled", "reach"} {
			t.Run(b.name+"/"+mode, func(t *testing.T) {
				t.Parallel()
				checkBindingAlone(t, b, mode)
			})
		}
	}
}

func checkBindingAlone(t *testing.T, b backend, mode string) {
	t.Helper()
	session := newFollowsSession(t, b)
	p := newFollowsPlan(t, session.env, session.st, createTokenPool(t, session.env, 0))
	wire := "manual"
	if mode == "reach" {
		wire = mode // the caller holds the action on the installation, so the reach counts
	}
	p.wire(t, session.env, session.auth, wire)
	resolver := triggersvc.SaverRecords{Records: p.records}
	caller, err := resolver.Saver(t.Context(), p.row.LastSaver)
	if err != nil {
		t.Fatal(err)
	}
	check, err := trigger.NewSaverCheck(
		trigger.SaverCheckConfig{Resolver: resolver, Authorizer: session.auth, Units: p},
	)
	if err != nil {
		t.Fatal(err)
	}
	var in trigger.SaveInput
	in.Namespace, in.UnitID, in.Kind = p.row.Unit.Namespace, p.row.Unit.ID, trigger.KindSchedule
	in.RunAsID, in.Frequency.Preset = p.row.RunAsID, "daily"
	switch mode {
	case "kind":
		in.Kind, in.Frequency.Preset = trigger.KindReviewRequestPush, ""
	case "disabled", "reach":
		p.changeBinding(t, mode, &p.row)
	default:
	}
	err = p.manager(t, session.auth, check).CheckBinding(t.Context(), caller.Principal, &in)
	if mode == "valid" && err != nil {
		t.Fatalf("a valid selection: %v", err)
	}
	if mode != "valid" && !errors.Is(err, trigger.ErrRunAs) {
		t.Fatalf("check = %v, want ErrRunAs", err)
	}
}

func checkLateBinding(t *testing.T, b backend, mode string, kind trigger.Kind) {
	t.Helper()
	session := newFollowsSession(t, b)
	p := newFollowsPlan(t, session.env, session.st, createTokenPool(t, session.env, 0))
	if kind == trigger.KindSchedule {
		var source graph.Unit
		p.row.Kind, p.row.Source, p.row.Frequency.Preset = kind, source, "daily"
	}
	p.wire(t, session.env, session.auth, mode)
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
		if mode != "replace" && !called {
			p.changeBinding(t, mode, row)
		}
		called = true
	}}
	m := p.manager(t, session.auth, check)
	checkSelectionView(t, m, caller.Principal, p.row)
	if mode == "replace" {
		p.checkScheduleRefused(t)
		p.row.Enabled = false
		p.saveScheduleHTTP(t, m, session.auth, caller.Principal, http.MethodPut)
		if !called {
			t.Fatal("replacement skipped the binding check")
		}
		return
	}
	p.checkReplaceDenied(t, m, caller.Principal, mode, &called)
}

func (p *followsPlan) checkReplaceDenied(
	t *testing.T,
	m *trigger.Manager,
	caller identity.Principal,
	mode string,
	called *bool,
) {
	t.Helper()
	ctx := t.Context()
	in := trigger.SaveInput{
		Namespace: p.row.Unit.Namespace,
		UnitID:    p.row.Unit.ID,
		Kind:      p.row.Kind,
		Frequency: p.row.Frequency,
		SourceID:  p.row.Source.ID,
		Paths:     p.row.Paths,
		RunAsID:   p.row.RunAsID,
		Enabled:   false,
	}
	if mode == "clear" {
		in.RunAsID = ""
	}
	var info trigger.RequestInfo
	var zero trigger.Trigger
	want := trigger.ErrRunAs
	if mode == "pool deleted" {
		// A trigger that is off needs no pool, so this save leaves it on.
		in.Enabled = true
		want = runner.ErrPoolRequired
	}
	got, err := m.Replace(ctx, caller, info, p.row.ID, in)
	if !errors.Is(err, want) || got != zero || *called != (mode != "clear") {
		t.Fatal("wrong binding refusal or write stage")
	}
	p.checkUnchanged(t)
	if mode == "pool deleted" {
		p.checkTurnOff(t, m, caller, &in)
	}
	if mode == "revoked" {
		want := p.row
		want.RunAsID = ""
		checkSelectionView(t, m, caller, want)
	}
}

// checkTurnOff turns the bound trigger off after the last jobs pool is gone.
func (p *followsPlan) checkTurnOff(
	t *testing.T, m *trigger.Manager, caller identity.Principal, in *trigger.SaveInput,
) {
	t.Helper()
	off := *in
	off.Enabled = false
	var info trigger.RequestInfo
	got, err := m.Replace(t.Context(), caller, info, p.row.ID, off)
	if err != nil {
		t.Fatalf("turn off a bound trigger without a jobs pool = %v", err)
	}
	stored, err := p.Store.Get(t.Context(), p.row.Unit.Namespace, p.row.ID)
	if err != nil || stored != got || stored.Enabled || stored.RunAsID != p.row.RunAsID || stored.RunAsID == "" {
		t.Fatal("want the trigger off with the same run-as principal")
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
	case "saver":
		entry := storetest.ServerChange(followsNow(), principal.Ref(row.LastSaverID))
		if err := p.records.DisablePrincipal(t.Context(), row.LastSaverID, entry); err != nil {
			t.Fatal(err)
		}
	case "reach":
		var g access.Grant
		g.ID, g.Object, g.Role = "grt-admin", identity.NamespaceObject(row.Unit.Namespace), access.RoleAdmin
		g.Subject = access.Subject{Kind: access.SubjectPrincipal, ID: row.RunAsID}
		g.CreatedBy, g.CreatedAt = "admin", followsNow()
		f, entry := storetest.GrantWrite(t, p.records, g.Object, followsNow(), "grant:test")
		if err := p.records.CreateGrant(t.Context(), g, f, entry, nil); err != nil {
			t.Fatal(err)
		}
	case "disabled":
		p.disableActor(t)
	case "pool deleted":
		// The preflight read its own snapshot of the pools, so only the check
		// of the write transaction can refuse this save.
		deleteJobsPool(t, p)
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

func (p *followsPlan) checkScheduleRefused(t *testing.T) {
	t.Helper()
	slot, err := trigger.NextSlot(p.row, followsNow())
	if err != nil {
		t.Fatal(err)
	}
	id, err := p.dispatch.Scheduled(t.Context(), p.row.Unit.Namespace, p.row.ID, slot)
	if id != "" || !errors.Is(err, trigger.ErrRunAs) {
		t.Fatalf("scheduled: %v", err)
	}
	list, err := p.records.List(t.Context(), p.row.Unit.Namespace, tokenAuditPage())
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for i := range list.Entries {
		e := list.Entries[i]
		if e.Outcome != audit.OutcomeDenied {
			continue
		}
		count++
		p.checkDeniedEntry(t, e)
	}
	if count != 1 {
		t.Fatalf("denials = %d", count)
	}
}

func (p *followsPlan) checkDeniedEntry(t *testing.T, e audit.Entry) {
	t.Helper()
	if e.Reason != "trigger.run-as-denied" || e.Namespace != p.row.Unit.Namespace || e.ObjectID != p.row.Unit.ID ||
		e.Object != p.row.Unit.String() ||
		e.Subject != "system" ||
		e.PrincipalKind != "" ||
		e.Action != string(trigger.StartAction) ||
		e.JobID != "" ||
		len(e.Changes) != 1 ||
		!holdsChange(e, "trigger", string(p.row.ID)) {
		t.Fatal("wrong schedule refusal")
	}
}

func (p *followsPlan) bindingLimits(t *testing.T) bindingLimitReader {
	t.Helper()
	var limits trigger.LimitReader
	switch db := p.records.(type) {
	case *sqlite.Store:
		limits = db.TriggerLimits()
	case *postgres.Store:
		limits = db.TriggerLimits()
	default:
		t.Fatal("missing trigger limits")
	}

	return bindingLimitReader{limits}
}

type (
	bindingLimitReader struct{ trigger.LimitReader }
	bindingCaller      struct{ caller identity.Principal }
)

func (a bindingCaller) AuthenticateToken(context.Context, string) (identity.Principal, error) {
	return a.caller, nil
}

func (p *followsPlan) saveScheduleHTTP(
	t *testing.T,
	m *trigger.Manager,
	auth identity.Authorizer,
	caller identity.Principal,
	method string,
) {
	t.Helper()
	ns, err := namespace.NewService(namespace.Config{Store: p.records, Installation: "test-region", Now: followsNow})
	if err != nil {
		t.Fatal(err)
	}
	units, ok := p.records.(inventory.Reader)
	if !ok {
		t.Fatal("missing inventory")
	}
	var cfg triggers.Config
	cfg.Namespaces, cfg.Units, cfg.Store, cfg.Manager, cfg.Limits = ns, units, p.Store, m, p.bindingLimits(t)
	cfg.Authenticator, cfg.Authorizer, cfg.Audit, cfg.Logger = bindingCaller{
		caller: caller,
	}, auth, p.records, slog.New(
		slog.DiscardHandler,
	)
	h, err := triggers.NewHandler(cfg)
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/dustpan/v1/namespaces/" + p.row.Unit.Namespace.String() + "/units/" + p.row.Unit.ID + "/triggers"
	status := http.StatusCreated
	enabled := "true"
	if method == http.MethodPut {
		path += "/" + string(p.row.ID)
		status = http.StatusOK
		enabled = "false"
	}
	field := `"runAsPrincipal":"` + p.row.RunAsID + `"`
	body := `{"kind":"schedule","frequency":{"preset":"daily"},` + field + `,"enabled":` + enabled + `}`
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "token test")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != status || strings.Count(rec.Body.String(), field) != 1 {
		t.Fatalf("schedule %s: %d %s", method, rec.Code, rec.Body.String())
	}
	stored, err := p.Store.Get(t.Context(), p.row.Unit.Namespace, p.row.ID)
	if err != nil || stored != p.row {
		t.Fatal("wrong stored schedule or saver")
	}
}

// deleteJobsPool deletes the pool of the plan p in its own transaction. Each store
// has its own type of pool store.
func deleteJobsPool(t *testing.T, p *followsPlan) {
	t.Helper()

	var pools runner.PoolStore
	switch s := p.records.(type) {
	case *sqlite.Store:
		pools = s.Runners()
	case *postgres.Store:
		pools = s.Runners()
	default:
		t.Fatalf("no runner pools for %T", s)
	}

	object := identity.NamespaceObject(p.row.Unit.Namespace)
	f, e := storetest.GrantWrite(t, p.records, object, followsNow(), "runner-pool:test")
	if err := pools.DeletePool(t.Context(), p.pool, f, []audit.Entry{e}); err != nil {
		t.Fatal(err)
	}
}
