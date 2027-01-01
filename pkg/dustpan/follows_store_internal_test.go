package dustpan

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/serviceclass"
	"opendustpan.org/opendustpan/internal/token"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/principal/principaltest"
	"opendustpan.org/opendustpan/pkg/store/storetest"
	"opendustpan.org/opendustpan/pkg/trigger"
	"opendustpan.org/opendustpan/pkg/workspace"
)

func TestStoredFollowsFinalVersion(t *testing.T) {
	t.Parallel()
	t.Run("sqlite", func(t *testing.T) {
		t.Parallel()
		checkStoredFollows(t, openSQLiteForJobTokens(t))
	})
	t.Run("postgres", func(t *testing.T) {
		t.Parallel()
		checkStoredFollows(t, openPostgresForJobTokens(t))
	})
}

// followsTrace records the reads of the dispatcher and forwards each to the server port.
type followsTrace struct {
	trigger.Store
	followsAccess
	trigger.Starter

	entries audit.Store
	calls   []string
	advance func()
}

// The job starter can return the same refusal as the dispatcher.
func (r *followsTrace) StartPlan(
	ctx context.Context,
	actor job.Actor,
	unit graph.Unit,
	req trigger.PlanRequest,
) (job.ID, error) {
	r.calls = append(r.calls, "start plan")
	return r.Starter.StartPlan(ctx, actor, unit, req)
}

func (r *followsTrace) Followers(ctx context.Context, u graph.Unit) ([]trigger.Trigger, error) {
	r.calls = append(r.calls, "followers "+u.ID)
	return r.Store.Followers(ctx, u)
}

func (r *followsTrace) GetPrincipal(ctx context.Context, id string) (principal.Principal, error) {
	r.calls = append(r.calls, "service "+id)
	return r.RecordStore.GetPrincipal(ctx, id)
}

func (r *followsTrace) Authorize(
	ctx context.Context,
	p identity.Principal,
	a identity.Action,
	o identity.Object,
) error {
	r.calls = append(r.calls, p.Subject+" "+string(a)+" "+o.UnitID())
	err := r.Authorizer.Authorize(ctx, p, a, o)
	if err == nil && a == identity.ActionUnitRead && r.advance != nil {
		r.advance()
		r.advance = nil
	}
	return err
}

func followsWorkspace(t *testing.T, st *BuiltinStore, ns namespace.Namespace) workspace.ID {
	t.Helper()
	var w workspace.Workspace
	w.ID = workspace.ID(ident.NewID("ws-"))
	w.NamespaceID, w.Ref = ns.ID, workspace.Ref{Namespace: ns.Name, Name: "source"}
	w.CreatedAt, w.UpdatedAt, w.Revision = ns.CreatedAt, ns.CreatedAt, 1
	w.Overrides.Unlocked = true
	recorder, ok := st.StorePorts.(audit.NamespaceRecorder)
	if !ok {
		t.Fatalf("store %T does not record the changes of a namespace", st.StorePorts)
	}
	e := nsChange(ns.CreatedAt, ns.Name, ns.Name.String())
	if err := recorder.SetOverridesRecording(t.Context(), ns.Name, w.Overrides, ns.Fence(), e); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateWorkspace(t.Context(), w, ns.Fence()); err != nil {
		t.Fatal(err)
	}
	return w.ID
}

func followsFinal(t *testing.T, st *BuiltinStore, ns namespace.Namespace, id workspace.ID, serial int64) string {
	t.Helper()
	tok, err := token.New()
	if err != nil {
		t.Fatal(err)
	}
	var v workspace.StateVersion
	v.ID, v.Workspace, v.Serial = workspace.StateVersionID(ident.NewID("sv-")), id, serial
	v.CreatedAt = ns.CreatedAt.Add(time.Duration(serial) * time.Minute)
	v.Upload, v.UploadExpiresAt = tok.Digest(), v.CreatedAt.Add(workspace.UploadWindow)
	v.Holder, v.Lineage, v.Status = "ci", "line", workspace.StatusPending
	v.MD5, v.Sealed, v.UnlockedWrite, v.ClientEncrypted = [16]byte{1}, true, true, workspace.ClientEncryptedNo
	if err = st.CreateStateVersion(t.Context(), v, ns.Fence(), 10); err != nil {
		t.Fatal(err)
	}
	v.Status, v.FinalizedAt, v.Size = workspace.StatusFinalized, v.CreatedAt.Add(time.Second), 1
	v.Content = blob.Key("namespaces/" + ns.ID.String() + "/tofu/" + id.String() + "/" + v.ID.String() + "/a1")
	if _, err = st.RecordUploadAttempt(t.Context(), v.ID, v.Content, ns.Fence()); err != nil {
		t.Fatal(err)
	}
	if err = st.FinalizeStateVersion(t.Context(), v, ns.Fence()); err != nil {
		t.Fatal(err)
	}
	return v.ID.String()
}

func followsServices(t *testing.T, st *BuiltinStore, cfg *settings, ns namespace.Namespace) services {
	t.Helper()
	var svc services
	var err error
	svc.namespaces, err = namespace.NewService(namespace.Config{Store: st, Now: cfg.now, Installation: "eu-west"})
	if err != nil {
		t.Fatal(err)
	}
	var s automaticStart
	s.env.ns = ns
	s.grants = wireAccess(t, cfg)
	svc.tokens, err = newTokenService(cfg, s.grants)
	if err != nil {
		t.Fatal(err)
	}
	var person principal.Principal
	person.CreatedAt, person.UpdatedAt = ns.CreatedAt, ns.CreatedAt
	person.ID, person.Subject, person.DisplayName = "prn-admin", "admin", "Admin"
	person.Kind, person.Source = principal.KindPerson, principal.SourceLocal
	serverChange := storetest.ServerChange(ns.CreatedAt, principal.Ref(person.ID))
	if err = st.CreatePrincipal(t.Context(), person, serverChange); err != nil {
		t.Fatal(err)
	}
	in := access.GrantInput{
		Object:    identity.NamespaceObject(ns.Name),
		Role:      access.RoleAdmin,
		ExpiresAt: nil,
		Subject:   access.Subject{Kind: access.SubjectPrincipal, ID: person.ID},
	}
	change := nsChange(ns.CreatedAt, ns.Name, "grant:admin")
	if _, err = s.grants.Grant(t.Context(), change, driftActor().Principal, in); err != nil {
		t.Fatal(err)
	}
	s.service = person
	s.service.ID, s.service.Subject, s.service.DisplayName = "prn-ci", "ci-plan", "Plan service"
	s.service.Kind, s.service.Namespace = principal.KindService, ns.Name
	s.service = principaltest.AsNamespaceService(s.service)
	entry := nsChange(ns.CreatedAt, ns.Name, principal.Ref(s.service.ID))
	if err = st.CreateNamespacePrincipal(t.Context(), s.service, ns.Fence(), entry); err != nil {
		t.Fatal(err)
	}
	s.grant(t)
	return svc
}

func checkStoredFollows(t *testing.T, st *BuiltinStore) {
	t.Helper()
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Error(err)
		}
	})
	cfg := defaultSettings()
	WithBuiltinStore(st)(cfg)
	if err := applyBuiltinStore(cfg); err != nil {
		t.Fatal(err)
	}
	cfg.settingsConfig = settingsConfig{
		store:        st.SettingStore(),
		declarations: access.SettingDeclarations(),
		static:       nil,
	}
	ns := createCollectionNamespace(t, st, time.Unix(1700000000, 0).UTC())
	cfg.now = func() time.Time { return ns.CreatedAt.Add(time.Hour) }
	createJobPool(t, cfg.runners, ns, ns.CreatedAt)
	seedStack(t, st, ns, "app/prod", "stk-app")
	id := followsWorkspace(t, st, ns)
	svc := followsServices(t, st, cfg, ns)
	entries, ok := cfg.namespaceStore.(audit.Store)
	if !ok {
		t.Fatal("missing audit store")
	}
	classes, ok := cfg.namespaceStore.(serviceclass.ClassReader)
	if !ok {
		t.Fatal("missing the reader of the classifications")
	}
	ports := triggerPorts{records: st, entries: entries, classes: classes}
	var trace followsTrace
	var jobs countedStarts
	var d trigger.Dispatcher
	m, err := newTriggerManager(svc, cfg, &ports, &jobs, func(c trigger.DispatcherConfig) (trigger.Dispatcher, error) {
		trace.Store, trace.Starter, trace.entries = c.Store, c.Starter, entries
		trace.followsAccess, ok = c.Follows.(followsAccess)
		if !ok {
			t.Fatal("missing service access")
		}
		c.Store, c.Follows, c.Starter = &trace, &trace, &trace
		var buildErr error
		d, buildErr = trigger.NewDispatcher(c)
		return d, buildErr
	})
	if err != nil {
		t.Fatal(err)
	}
	var info trigger.RequestInfo
	row, err := m.Create(t.Context(), driftActor().Principal, info, trigger.SaveInput{
		Namespace: ns.Name,
		UnitID:    "stk-app",
		SourceID:  id.String(),
		Kind:      trigger.KindFollows,
		RunAsID:   "prn-ci",
		Enabled:   true,
		Paths:     trigger.StoredPaths(""),
		Frequency: trigger.Frequency{Preset: "", Cron: ""},
	})
	if err != nil {
		t.Fatal(err)
	}
	source := graph.Unit{Namespace: ns.Name, Tool: "opentofu", ID: id.String()}
	if row.Source != source {
		t.Fatal("wrong source")
	}
	if d == nil {
		t.Fatal("missing dispatcher")
	}
	trace.checkEvents(t, st, ns, row, d)
	var filter job.Filter
	filter.Namespace, filter.Limit = ns.Name, 10
	page, err := cfg.jobStore.List(t.Context(), filter)
	if err != nil || len(page.Jobs)+len(page.Damaged)+jobs.starts != 0 {
		t.Fatal("expected no jobs")
	}
}

func (r *followsTrace) checkEvents(t *testing.T, st *BuiltinStore, ns namespace.Namespace, row trigger.Trigger,
	d trigger.Dispatcher,
) {
	t.Helper()
	id := workspace.ID(row.Source.ID)
	old := followsFinal(t, st, ns, id, 1)
	var current string
	r.advance = func() { current = followsFinal(t, st, ns, id, 2) }
	list := func() []audit.Entry {
		page, listErr := r.entries.List(t.Context(), ns.Name, audit.Page{Size: audit.MaxPageSize, Before: 0})
		if listErr != nil || page.More {
			t.Fatal("cannot read all entries")
		}
		return page.Entries
	}
	before := len(list())
	event := trigger.Applied{Unit: row.Source, Version: old}

	// Commit the next version between the source grant and the final recheck.
	out, err := d.Upstream(t.Context(), event)
	if !errors.Is(err, trigger.ErrVersionMismatch) || len(list()) != before {
		t.Fatalf("changed final: %v, audit delta %d", err, len(list())-before)
	}
	r.check(t, row, out, trigger.ErrVersionMismatch)

	// Replay the same event. This time even the follower lookup must not run.
	out, err = d.Upstream(t.Context(), event)
	if !errors.Is(err, trigger.ErrVersionMismatch) || out != nil || len(r.calls) != 0 || len(list()) != before {
		t.Fatalf("old final: %+v %v %v, audit delta %d", out, err, r.calls, len(list())-before)
	}

	// Only the current version reaches the automatic refusal.
	event.Version = current
	out, err = d.Upstream(t.Context(), event)
	if err != nil {
		t.Fatalf("current final: %v", err)
	}
	r.check(t, row, out, trigger.ErrRunAs)
	after := list()
	if len(after) != before+1 {
		t.Fatalf("audit delta %d, want one", len(after)-before)
	}
	checkFollowsDenial(t, row, current, &after[0])
}

func (r *followsTrace) check(t *testing.T, row trigger.Trigger, out []trigger.Outcome, want error) {
	t.Helper()
	subject := principal.NamespaceSubjectPrefix + "prn-ci"
	checks := []string{
		"followers " + row.Source.ID,
		"service prn-ci",
		subject + " " + string(trigger.StartAction) + " stk-app",
		subject + " " + string(identity.ActionUnitRead) + " " + row.Source.ID,
		"service prn-ci",
	}
	if !slices.Equal(r.calls, checks) {
		t.Fatalf("calls %v, want %v", r.calls, checks)
	}
	r.calls = nil
	if len(out) != 1 || out[0].Trigger != row.ID || out[0].Job != "" || !errors.Is(out[0].Err, want) {
		t.Fatalf("outcomes %+v, want one of %s with no job and the error %v", out, row.ID, want)
	}
}

func checkFollowsDenial(t *testing.T, row trigger.Trigger, current string, e *audit.Entry) {
	t.Helper()
	if e.Namespace != row.Unit.Namespace || e.Action != string(trigger.StartAction) ||
		e.Outcome != audit.OutcomeDenied ||
		e.Subject != principal.NamespaceSubjectPrefix+"prn-ci" {
		t.Fatal("wrong denial scope")
	}
	if e.ObjectID != "stk-app" || e.Object != row.Unit.String() || e.JobID != "" ||
		e.Reason != "trigger.run-as-denied" ||
		e.Version != current {
		t.Fatal("wrong run-as denial or scope")
	}
	want := audit.Change{Key: "trigger", Old: nil, New: string(row.ID), Layer: "", TakesEffect: ""}
	if len(e.Changes) != 1 || e.Changes[0] != want {
		t.Fatal("wrong trigger change")
	}
}
