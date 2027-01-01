package profiletest_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// lifecycleNow is the clock of the lifecycle fixture.
func lifecycleNow() time.Time { return epochTime().Add(time.Hour) }

// newLifecycleFixture is newFixture with a fixed clock and the retention
// retention, over the store that wrap makes from the memory store.
func newLifecycleFixture(t *testing.T, retention time.Duration, wrap func(*mem) profile.Store) fixture {
	t.Helper()

	f := newFixture(t)

	var store profile.Store = f.m
	if wrap != nil {
		store = wrap(f.m)
	}

	svc, err := profile.NewService(profile.Config{
		Store: store, Namespaces: memNamespaces{m: f.m}, Sealer: scopedSealer{}, Audit: memAudit{m: f.m},
		Authorizer: grants{
			"writer":   {read, write},
			"reader":   {read},
			"manager":  {read, manage},
			"blind":    {manage, identity.ActionUnitRead},
			"operator": {read, manage, identity.ActionUnitRead},
			"auditor":  {read, manage, identity.ActionJobRead},
		},
		Sessions: memSessions{m: f.m}, Evaluator: stubEvaluator{}, Notifier: nil, Now: lifecycleNow, Logger: nil,
		Retention: retention,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	f.svc = svc

	return f
}

// addReader stores a live profile name whose first revision reads target,
// straight in the memory store.
func addReader(t *testing.T, f fixture, name string, target profile.ID) profile.Profile {
	t.Helper()

	id := profile.NewID()
	p := profile.Profile{
		ID: id, Namespace: f.ns, Name: profile.Name(name), Latest: 1, CreatedAt: epochTime(), CreatedBy: "writer",
		UpdatedAt: epochTime(), DeletionProtection: false,
	}
	r := profile.Revision{
		Profile: id, Number: 1, Document: []byte("schemaVersion: 1\n"), SHA256: "", Author: "writer",
		CreatedAt: epochTime(), Reason: "", Reads: []profile.ID{target}, Units: nil, Retracted: nil,
	}

	e := auditTemplate()
	e.At, e.Namespace, e.Subject, e.Action = epochTime(), f.ns, "writer", string(write)
	e.Object = identity.NamespaceObject(f.ns).String()

	got, err := f.m.Create(t.Context(), p, r, namespace.Fence{Namespace: f.ns, FailoverVersion: 1}, []audit.Entry{e})
	if err != nil {
		t.Fatalf("Create reader %s: %v", name, err)
	}

	return got
}

// lastEntryOf answers the newest audit entry of the fixture.
func lastEntryOf(t *testing.T, f fixture) audit.Entry {
	t.Helper()

	all := f.m.entries[f.ns]
	if len(all) == 0 {
		t.Fatal("no audit entry")
	}

	return all[len(all)-1]
}

// skipReferrers is a store that answers no referrers, as if the check of the
// service were removed. The store still refuses in its transaction.
type skipReferrers struct{ *mem }

func (skipReferrers) Referrers(context.Context, namespace.Name, profile.ID) ([]profile.Referrer, error) {
	return nil, nil
}

// hideProtection is a store that answers each profile with the deletion
// protection off, as if the check of the service were removed.
type hideProtection struct{ *mem }

func (h hideProtection) Get(ctx context.Context, ns namespace.Name, ref profile.Ref) (profile.Profile, error) {
	p, err := h.mem.Get(ctx, ns, ref)
	p.DeletionProtection = false

	return p, err
}

// acceptDelete is a store whose Delete answers success and changes nothing,
// as if the checks of the store were removed. A refusal with it comes from
// the service alone.
type acceptDelete struct{ *mem }

func (acceptDelete) Delete(context.Context, profile.Deletion, namespace.Fence, []audit.Entry) error {
	return nil
}

func TestDeleteRefusals(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		wrap   func(*mem) profile.Store
		setup  func(t *testing.T, f fixture, p profile.Profile)
		caller string
		want   error
		// audited is the outcome of the entry that the refusal writes, or ""
		// for a refusal that writes no entry in the service.
		audited audit.Outcome
	}{
		{
			name: "in use", wrap: nil, setup: func(t *testing.T, f fixture, p profile.Profile) {
				t.Helper()
				addReader(t, f, "app", p.ID)
			},
			caller: "manager", want: profile.ErrInUse, audited: audit.OutcomeFailure,
		},
		{
			name: "in use, the service check removed", wrap: func(m *mem) profile.Store { return skipReferrers{m} },
			setup: func(t *testing.T, f fixture, p profile.Profile) {
				t.Helper()
				addReader(t, f, "app", p.ID)
			},
			caller: "manager", want: profile.ErrInUse, audited: audit.OutcomeFailure,
		},
		{
			name: "deletion protection", wrap: nil, setup: func(t *testing.T, f fixture, p profile.Profile) {
				t.Helper()
				protect(t, f, p, true)
			},
			caller: "manager", want: profile.ErrDeletionProtected, audited: audit.OutcomeFailure,
		},
		{
			name: "deletion protection, the service check removed",
			wrap: func(m *mem) profile.Store { return hideProtection{m} },
			setup: func(t *testing.T, f fixture, p profile.Profile) {
				t.Helper()
				protect(t, f, p, true)
			},
			caller: "manager", want: profile.ErrDeletionProtected, audited: audit.OutcomeFailure,
		},
		{
			name: "in use, the store check removed", wrap: func(m *mem) profile.Store { return acceptDelete{m} },
			setup: func(t *testing.T, f fixture, p profile.Profile) {
				t.Helper()
				addReader(t, f, "app", p.ID)
			},
			caller: "manager", want: profile.ErrInUse, audited: audit.OutcomeFailure,
		},
		{
			name: "deletion protection, the store check removed",
			wrap: func(m *mem) profile.Store { return acceptDelete{m} },
			setup: func(t *testing.T, f fixture, p profile.Profile) {
				t.Helper()
				protect(t, f, p, true)
			},
			caller: "manager", want: profile.ErrDeletionProtected, audited: audit.OutcomeFailure,
		},
		{name: "no profile:manage", wrap: nil, setup: nil, caller: "writer", want: identity.ErrDenied, audited: ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newLifecycleFixture(t, 0, tc.wrap)
			p := f.create(t)

			if tc.setup != nil {
				tc.setup(t, f, p)
			}

			before := len(f.m.entries[f.ns])

			err := f.svc.Delete(t.Context(), actor(tc.caller), f.target(profile.RefByID(p.ID)),
				profile.Removal{IfLatest: 0, Reason: ""})
			if !errors.Is(err, tc.want) {
				t.Fatalf("Delete error = %v, want %v", err, tc.want)
			}

			if _, getErr := f.m.Get(t.Context(), f.ns, profile.RefByID(p.ID)); getErr != nil {
				t.Errorf("the profile is gone after a refused delete: %v", getErr)
			}

			checkRefusalEntry(t, f, before, tc.audited, p.ID)
		})
	}
}

// checkRefusalEntry checks that the refusal wrote one entry with outcome on
// the profile id, or none when outcome is "".
func checkRefusalEntry(t *testing.T, f fixture, before int, outcome audit.Outcome, id profile.ID) {
	t.Helper()

	after := len(f.m.entries[f.ns])

	if outcome == "" {
		if after != before {
			t.Errorf("audit entries = %d, want %d", after, before)
		}

		return
	}

	if after != before+1 {
		t.Fatalf("audit entries = %d, want %d", after, before+1)
	}

	e := lastEntryOf(t, f)
	if e.Outcome != outcome || e.ObjectID != string(id) || e.Action != string(manage) {
		t.Errorf("refusal entry = %+v, want %s of %s by profile:manage", e, outcome, id)
	}
}

func anchorOf(f fixture, id profile.ID, latest int) profile.Anchor {
	return profile.Anchor{Namespace: f.ns, ID: id, Latest: latest}
}

func protect(t *testing.T, f fixture, p profile.Profile, on bool) {
	t.Helper()

	_, err := f.svc.SetSettings(t.Context(), actor("manager"), anchorOf(f, p.ID, 0),
		profile.Settings{DeletionProtection: on}, "")
	if err != nil {
		t.Fatalf("SetSettings(%t): %v", on, err)
	}
}

func TestDeleteInUseNamesEachReferrer(t *testing.T) {
	t.Parallel()

	f := newLifecycleFixture(t, 0, nil)
	p := f.create(t)
	addReader(t, f, "b-app", p.ID)
	addReader(t, f, "a-app", p.ID)

	err := f.svc.Delete(t.Context(), actor("manager"), f.target(profile.RefByID(p.ID)),
		profile.Removal{IfLatest: 0, Reason: ""})

	inUse, ok := errors.AsType[*profile.InUseError](err)
	if !ok || len(inUse.Referrers) != 2 || inUse.Referrers[0].Name != "a-app" || inUse.Referrers[1].Name != "b-app" {
		t.Fatalf("Delete error = %v, want an InUseError that names a-app and b-app", err)
	}

	want := "profile aws-prod is in use: a-app (revision 1), b-app (revision 1) import or read it: " +
		"remove each read, then delete the profile"
	if inUse.Error() != want {
		t.Errorf("message = %q, want %q", inUse.Error(), want)
	}
}

// attachedStore refuses each delete of a profile with a list of objects.
type attachedStore struct {
	*mem

	objects []identity.Object
	jobs    map[job.ID]identity.Object
}

func (s attachedStore) Delete(
	context.Context, profile.Deletion, namespace.Fence, []audit.Entry,
) error {
	return &profile.InUseError{
		Profile: "aws-prod", Referrers: nil, Attached: s.objects, AttachedCount: len(s.objects),
		Jobs: s.jobs, JobsCount: len(s.jobs), JobsUnchecked: false,
	}
}

// TestDeleteNamesReadableObjectsOnly proves that a refused delete names no
// object that the caller may not read. It still counts each attachment.
func TestDeleteNamesReadableObjectsOnly(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		t.Fatal(err)
	}

	missing := unit
	unit = unit.WithUnitID("unit-network")

	foreign, err := identity.UnitObject("opentofu", "other", "private-unit")
	if err != nil {
		t.Fatal(err)
	}

	objects := []identity.Object{
		identity.NamespaceObject("acme"),
		identity.CollectionObject("acme", "payments").WithCollectionID("collection-payments"),
		missing, foreign.WithUnitID("foreign-id"), unit,
	}

	for caller, want := range map[string]string{
		"blind":   "profile is in use: this message leaves out names, because they need the action profile:read",
		"manager": "profile aws-prod is in use: it has 5 attachments: detach each one, then delete the profile",
		"operator": "profile aws-prod is in use: it has 5 attachments, for example on " + unit.String() +
			": detach each one, then delete the profile",
	} {
		t.Run(caller, func(t *testing.T) {
			t.Parallel()

			f := newLifecycleFixture(
				t,
				0,
				func(m *mem) profile.Store { return attachedStore{mem: m, objects: objects, jobs: nil} },
			)
			p := f.create(t)
			before := len(f.m.entries[f.ns])

			err := f.svc.Delete(t.Context(), actor(caller), f.target(profile.RefByID(p.ID)),
				profile.Removal{IfLatest: 0, Reason: "retire"})
			if !errors.Is(err, profile.ErrInUse) || err.Error() != want {
				t.Errorf("Delete error = %v, want %q", err, want)
			}

			checkAttachmentRefusal(t, f, before, p.ID, caller)
			checkReadableAttachments(t, caller, unit, err)
		})
	}
}

func checkReadableAttachments(t *testing.T, caller string, unit identity.Object, err error) {
	t.Helper()

	inUse, ok := errors.AsType[*profile.InUseError](err)
	switch caller {
	case "blind":
		if ok {
			t.Error("a caller without profile:read got the typed refusal")
		}
	case "manager":
		if !ok || len(inUse.Attached) != 0 {
			t.Error("the typed refusal must hide all attachments from the manager")
		}
	case "operator":
		if !ok || len(inUse.Attached) != 1 || inUse.Attached[0] != unit {
			t.Error("the typed refusal must name only the readable unit")
		}
	default:
		t.Fatalf("unexpected caller %q", caller)
	}
}

// TestDeleteNamesReadableJobsOnly proves that a refused delete names no job of a
// unit whose jobs the caller may not read, and no job that the server cannot
// read. It still counts each job.
func TestDeleteNamesReadableJobsOnly(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		t.Fatal(err)
	}

	unit = unit.WithUnitID("unit-network")

	jobs := map[job.ID]identity.Object{"job-1": unit, "job-damaged": {}}

	const start, end = "profile aws-prod is in use: jobs that did not end read it: 2",
		" (you cannot read a job that is not named here, or the job is damaged): wait for each one or cancel it, then delete the profile"

	for caller, want := range map[string]string{
		"operator": start + end, "auditor": start + ", for example job-1" + end,
	} {
		t.Run(caller, func(t *testing.T) {
			t.Parallel()

			f := newLifecycleFixture(
				t,
				0,
				func(m *mem) profile.Store { return attachedStore{mem: m, objects: nil, jobs: jobs} },
			)
			p := f.create(t)
			before := len(f.m.entries[f.ns])

			err := f.svc.Delete(t.Context(), actor(caller), f.target(profile.RefByID(p.ID)),
				profile.Removal{IfLatest: 0, Reason: "retire"})
			if !errors.Is(err, profile.ErrInUse) || err.Error() != want {
				t.Errorf("Delete error = %v, want %q", err, want)
			}

			checkAttachmentRefusal(t, f, before, p.ID, caller)
			checkVisibleJobs(t, err, caller)
		})
	}
}

// checkVisibleJobs checks that only a caller with job:read sees the named job of
// a unit, and that the damaged job is never named.
func checkVisibleJobs(t *testing.T, err error, caller string) {
	t.Helper()

	inUse, ok := errors.AsType[*profile.InUseError](err)
	if !ok {
		t.Fatal("no typed refusal of the jobs in use")
	}

	if len(inUse.Attached) != 0 {
		t.Fatal("the typed refusal of the jobs exposed an attachment")
	}

	if caller == "operator" {
		if len(inUse.Jobs) != 0 {
			t.Errorf("jobs = %v, want none for a caller without job:read", inUse.Jobs)
		}

		return
	}

	if len(inUse.Jobs) != 1 {
		t.Errorf("jobs = %v, want only job-1", inUse.Jobs)
	} else if _, found := inUse.Jobs["job-1"]; !found {
		t.Errorf("jobs = %v, want job-1", inUse.Jobs)
	}
}

func checkAttachmentRefusal(t *testing.T, f fixture, before int, id profile.ID, caller string) {
	t.Helper()

	checkRefusalEntry(t, f, before, audit.OutcomeFailure, id)

	e := lastEntryOf(t, f)
	if e.Namespace != f.ns || e.Object != identity.NamespaceObject(f.ns).String() ||
		e.Subject != caller || e.Kind != audit.KindChange ||
		e.Reason != "refused: the profile has attachments or another profile reads it" ||
		len(e.Changes) != 2 || e.Changes[0].Key != "profile" ||
		e.Changes[1].Key != "given reason" || e.Changes[1].New != "retire" {
		t.Error("expected a scoped refusal without a purge date")
	}

	if _, err := f.m.Get(t.Context(), f.ns, profile.RefByID(id)); err != nil {
		t.Errorf("profile missing after refusal: %v", err)
	}
}

func TestDeleteSetsTheRecoveryWindow(t *testing.T) {
	t.Parallel()

	const retention = 48 * time.Hour

	f := newLifecycleFixture(t, retention, nil)
	p := f.create(t)

	err := f.svc.Delete(t.Context(), actor("manager"), f.target(profile.RefByID(p.ID)),
		profile.Removal{IfLatest: 0, Reason: "moved"})
	if err != nil {
		t.Fatalf("Delete: %v", err)
	}

	page, err := f.svc.ListDeleted(t.Context(), actor("reader"), profile.DeletedFilter{
		Namespace: f.ns, After: profile.DeletedCursor{Name: "", ID: ""}, Limit: 10,
	})
	if err != nil || len(page.Profiles) != 1 || !page.Profiles[0].PurgeAfter.Equal(lifecycleNow().Add(retention)) {
		t.Fatalf("ListDeleted = %+v, %v, want the profile with the window of 48 hours", page, err)
	}

	e := lastEntryOf(t, f)

	if e.Outcome != audit.OutcomeSuccess || e.Reason != "moved" || len(e.Changes) != 2 ||
		e.Changes[1].Key != "purgeAfter" || e.Changes[1].New != lifecycleNow().Add(retention).Format(time.RFC3339) {
		t.Errorf("delete entry = %+v, want the end of the window", e)
	}

	_, err = f.svc.ListDeleted(t.Context(), actor("nobody"), profile.DeletedFilter{
		Namespace: f.ns, After: profile.DeletedCursor{Name: "", ID: ""}, Limit: 10,
	})
	if !errors.Is(err, identity.ErrDenied) {
		t.Errorf("ListDeleted without profile:read: error = %v, want ErrDenied", err)
	}
}

func TestNewServiceRefusesANegativeRetention(t *testing.T) {
	t.Parallel()

	m := newMem()

	_, err := profile.NewService(profile.Config{
		Store:      m,
		Namespaces: memNamespaces{m: m},
		Sealer:     scopedSealer{},
		Audit:      memAudit{m: m},
		Authorizer: grants{},
		Sessions:   memSessions{m: m},
		Evaluator:  stubEvaluator{},
		Notifier:   nil,
		Now:        nil,
		Logger:     nil,
		Retention:  -time.Hour,
	})
	if !errors.Is(err, profile.ErrInvalid) {
		t.Errorf("NewService error = %v, want ErrInvalid", err)
	}
}

// restoreCase is one row of TestRestore. setup runs after the delete, id
// gives the ID that the restore sends, and audited is the outcome of the entry
// that the restore writes, or "" for none.
type restoreCase struct {
	name    string
	setup   func(t *testing.T, f fixture, p profile.Profile)
	id      func(p profile.Profile) profile.ID
	caller  string
	want    error
	audited audit.Outcome
}

func TestRestore(t *testing.T) {
	t.Parallel()

	cases := []restoreCase{
		{name: "in the window", setup: nil, id: nil, caller: "manager", want: nil, audited: audit.OutcomeSuccess},
		{name: "no profile:manage", setup: nil, id: nil, caller: "writer", want: identity.ErrDenied, audited: ""},
		{
			name: "a name in place of an ID", setup: nil, caller: "manager", want: profile.ErrInvalid, audited: "",
			id: func(p profile.Profile) profile.ID { return profile.ID(p.Name) },
		},
		{
			name: "an unknown ID", setup: nil, caller: "manager", want: profile.ErrNotFound,
			audited: audit.OutcomeFailure, id: func(profile.Profile) profile.ID { return profile.NewID() },
		},
		{
			name: "a name in use", id: nil, caller: "manager", want: profile.ErrConflict, audited: audit.OutcomeFailure,
			setup: func(t *testing.T, f fixture, _ profile.Profile) {
				t.Helper()
				f.create(t)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runRestoreCase(t, tc)
		})
	}
}

func runRestoreCase(t *testing.T, tc restoreCase) {
	t.Helper()

	f := newLifecycleFixture(t, 0, nil)
	p := f.create(t)

	err := f.svc.Delete(t.Context(), actor("manager"), f.target(profile.RefByID(p.ID)),
		profile.Removal{IfLatest: 0, Reason: ""})
	if err != nil {
		t.Fatalf("Delete: %v", err)
	}

	if tc.setup != nil {
		tc.setup(t, f, p)
	}

	id := p.ID
	if tc.id != nil {
		id = tc.id(p)
	}

	before := len(f.m.entries[f.ns])

	got, err := f.svc.Restore(t.Context(), actor(tc.caller), f.ns, id, "")
	if !errors.Is(err, tc.want) {
		t.Fatalf("Restore error = %v, want %v", err, tc.want)
	}

	if tc.want == nil && (got.ID != p.ID || got.Name != p.Name) {
		t.Errorf("Restore = %+v, want %s", got, p.ID)
	}

	if tc.audited == "" {
		checkRefusalEntry(t, f, before, "", id)

		return
	}

	if after := len(f.m.entries[f.ns]); after != before+1 {
		t.Fatalf("audit entries = %d, want %d", after, before+1)
	}

	if e := lastEntryOf(t, f); e.Outcome != tc.audited || e.ObjectID != string(id) {
		t.Errorf("restore entry = %+v, want %s of %s", e, tc.audited, id)
	}
}

func TestSetSettings(t *testing.T) {
	t.Parallel()

	f := newLifecycleFixture(t, 0, nil)
	p := f.create(t)
	on := profile.Settings{DeletionProtection: true}

	for _, caller := range []string{"writer", "reader"} {
		_, err := f.svc.SetSettings(t.Context(), actor(caller), anchorOf(f, p.ID, 0), on, "")
		if !errors.Is(err, identity.ErrDenied) {
			t.Errorf("SetSettings by %s: error = %v, want ErrDenied", caller, err)
		}
	}

	_, err := f.svc.SetSettings(t.Context(), actor("manager"), anchorOf(f, p.ID, 2), on, "")
	if !errors.Is(err, profile.ErrConflict) {
		t.Errorf("SetSettings on a stale revision: error = %v, want ErrConflict", err)
	}

	got, err := f.svc.SetSettings(t.Context(), actor("manager"), anchorOf(f, p.ID, 1), on, "")
	if err != nil || !got.DeletionProtection {
		t.Fatalf("SetSettings = %+v, %v, want protection on", got, err)
	}

	e := lastEntryOf(t, f)
	if len(e.Changes) != 2 || e.Changes[1].Key != "deletionProtection" || e.Changes[1].Old == nil ||
		*e.Changes[1].Old != "false" || e.Changes[1].New != "true" {
		t.Errorf("settings entry changes = %+v, want deletionProtection false to true", e.Changes)
	}
}

// TestLifecycleChecksTheProfileObject shows that a delete and a change of
// the settings check profile:manage on the object of the profile: a grant on
// that profile allows them, and a grant on another profile does not.
func TestLifecycleChecksTheProfileObject(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		manageOn string
		want     error
	}{
		{name: "manage on the profile", manageOn: "app", want: nil},
		{name: "manage on another profile", manageOn: "other", want: identity.ErrDenied},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			fx := newOpenFixture(t)
			createOpenProfile(t, fx, "app", importDoc())
			createOpenProfile(t, fx, "other", importDoc())

			obj, err := profile.ObjectOf(fx.ns, mustID(t, fx, tc.manageOn))
			if err != nil {
				t.Fatalf("ObjectOf: %v", err)
			}

			fx.grants["keeper "+obj.String()] = []identity.Action{read, manage}
			app := mustID(t, fx, "app")

			_, err = fx.svc.SetSettings(t.Context(), openActor("keeper"),
				profile.Anchor{Namespace: fx.ns, ID: app, Latest: 0}, profile.Settings{DeletionProtection: false}, "")
			if !errors.Is(err, tc.want) {
				t.Errorf("SetSettings of app: got %v, want %v", err, tc.want)
			}

			err = fx.svc.Delete(t.Context(), openActor("keeper"),
				profile.Target{Namespace: fx.ns, Ref: profile.RefByID(app)}, profile.Removal{IfLatest: 1, Reason: ""})
			if !errors.Is(err, tc.want) {
				t.Errorf("Delete of app: got %v, want %v", err, tc.want)
			}
		})
	}
}
