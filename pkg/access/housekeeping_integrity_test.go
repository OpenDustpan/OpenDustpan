package access_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

func TestCreateNamespaceChangedHousekeepingPrincipal(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"direct", "recording"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "dustpan.db")
			ctx := t.Context()
			ns := housekeepingNamespace("gamma")
			ns.CreatedAt = time.Date(2100, time.January, 1, 0, 0, 0, 0, time.UTC)
			f := newFixtureAt(t, collections{}, nil, path, func() time.Time { return ns.CreatedAt })
			creator := admin()
			if mode == "direct" {
				creator = f.person(t, "account")
			}
			const id = "prn-housekeeping-saved-view-cleanup"
			changeSeed(t, path, id, mode)
			page := audit.Page{Size: audit.MaxPageSize, Before: 0}
			before, err := f.store.List(ctx, audit.ServerScope, page)
			if err != nil {
				t.Fatal(err)
			}
			e := testEntry()
			e.Action = string(identity.ActionServerCreateNamespace)
			e.Subject = creator.Subject
			opts := access.CreateOptions{DefaultPlacement: true}
			var g *access.Grant
			if mode == "direct" {
				g, err = f.svc.CreateNamespace(ctx, e, creator, ns, opts)
			} else {
				lock := storetest.ServerChange(ns.CreatedAt, "namespace:gamma")
				lock.Namespace = ns.Name
				rec := audit.Conditional{Entry: lock, Differs: func(audit.Entry, bool) bool { return true }}
				g, err = f.svc.CreateNamespaceRecording(
					ctx,
					e,
					creator,
					ns,
					access.RecordingOptions{Options: opts, Record: rec},
				)
			}
			if g != nil || !errors.Is(err, access.ErrInvalid) ||
				err.Error() != `create namespace "gamma": invalid role or grant: housekeeping principal `+id {
				t.Fatal("want no grant and the invalid principal error")
			}
			checkNamespaceRefusal(t, f, ns, creator.Subject, len(before.Entries))
		})
	}
}

func TestNamespaceHousekeepingRead(t *testing.T) {
	t.Parallel()
	purpose, _ := principal.HousekeepingPurposeNamed("job-reconcile")
	other, _ := principal.HousekeepingPurposeNamed("agent-reaper")
	var g access.Grant
	g.Subject = access.Subject{Kind: access.SubjectPrincipal, ID: purpose.ID()}
	g.Role = purpose.NamespaceRole()
	var row principal.Principal
	row.ID = other.ID()
	row.Subject = other.Subject()
	row.Kind = principal.KindService
	row.Source = principal.SourceBuiltin
	if !principal.IsBuiltinHousekeeping(row) {
		t.Fatal("want another valid built-in principal")
	}
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"another valid purpose", nil, "invalid role or grant: housekeeping principal prn-housekeeping-job-reconcile"},
		{"read failure", errNoPrincipal, "cannot read the housekeeping principal prn-housekeeping-job-reconcile"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := access.CheckNamespaceHousekeeping(
				t.Context(),
				[]access.Grant{g},
				func(_ context.Context, id string) (principal.Principal, error) {
					if id != purpose.ID() {
						t.Fatal("wrong read ID")
					}
					result := row
					if tc.err != nil {
						result.ID = purpose.ID()
						result.Subject = purpose.Subject()
					}
					return result, tc.err
				},
			)
			if err == nil || err.Error() != tc.want || errors.Is(err, access.ErrInvalid) != (tc.err == nil) {
				t.Fatal("wrong read refusal")
			}
		})
	}
}

func changeSeed(t *testing.T, path, id, mode string) {
	t.Helper()
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := db.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	query := "UPDATE principals SET kind = 'person' WHERE id = ?"
	if mode == "recording" {
		query = "DELETE FROM principals WHERE id = ?"
	}
	if _, execErr := db.ExecContext(t.Context(), query, id); execErr != nil {
		t.Fatal(execErr)
	}
}

func checkNamespaceRefusal(t *testing.T, f *fixture, ns namespace.Namespace, subject string, before int) {
	t.Helper()
	ctx := t.Context()
	page := audit.Page{Size: audit.MaxPageSize, Before: 0}
	if _, getErr := f.store.GetNamespace(ctx, ns.Name); !errors.Is(getErr, namespace.ErrNotFound) {
		t.Fatal("namespace after refusal")
	}
	grants, total, listErr := f.store.ListGrantsOn(
		ctx,
		identity.NamespaceObject(ns.Name),
		access.GrantQuery{AfterSubject: "", AfterRole: "", Subject: "", Role: "", Limit: access.MaxLimit},
	)
	if listErr != nil || total != 0 || len(grants) != 0 {
		t.Fatal("grants after refusal")
	}
	local, listErr := f.store.List(ctx, ns.Name, page)
	if listErr != nil || len(local.Entries) != 0 {
		t.Fatal("namespace audit after refusal")
	}
	after, listErr := f.store.List(ctx, audit.ServerScope, page)
	if listErr != nil || len(after.Entries) != before+1 {
		t.Fatal("want one server audit entry")
	}
	checkHousekeepingDenial(t, after.Entries[0], ns, subject)
}

func checkHousekeepingDenial(t *testing.T, got audit.Entry, ns namespace.Namespace, subject string) {
	t.Helper()
	const id = "prn-housekeeping-saved-view-cleanup"
	if !got.At.Equal(ns.CreatedAt) || got.Outcome != audit.OutcomeDenied || got.Kind != audit.KindChange ||
		got.Action != string(identity.ActionServerCreateNamespace) ||
		got.Subject != subject ||
		got.Object != id ||
		got.Reason != "invalid housekeeping principal" {
		t.Fatal("wrong denial")
	}
}

func TestCreateNamespaceHousekeepingRefusalAppendFails(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "dustpan.db")
	ctx := t.Context()
	ns := housekeepingNamespace("gamma")
	ns.CreatedAt = time.Date(2100, time.January, 1, 0, 0, 0, 0, time.UTC)
	now := func() time.Time { return ns.CreatedAt }
	f := newFixtureAt(t, collections{}, nil, path, now)
	creator := f.person(t, "account")
	const id = "prn-housekeeping-saved-view-cleanup"
	changeSeed(t, path, id, "direct")
	svc, err := access.NewService(access.ServiceConfig{
		Store: failingAppendStore{Store: f.store}, Directory: f.store, Namespaces: f.store, Authorizer: f.authz,
		Reach: access.ReachConfig{
			Grants: f.store, Roles: f.store, Callers: f.store, Principals: f.store,
			Collections: collections{}, Units: f.store, Settings: access.FixedSettings(true),
			Now: nil,
		},
		Now: now, NewID: nil,
		BootstrapAdmins: []string{"admin"}, Settings: nil, LimitGroups: nil,
	})
	if err != nil {
		t.Fatal(err)
	}
	page := audit.Page{Size: audit.MaxPageSize, Before: 0}
	before, err := f.store.List(ctx, audit.ServerScope, page)
	if err != nil {
		t.Fatal(err)
	}
	e := testEntry()
	e.Action = string(identity.ActionServerCreateNamespace)
	e.Subject = creator.Subject
	g, err := svc.CreateNamespace(ctx, e, creator, ns, access.CreateOptions{DefaultPlacement: true})
	const want = `create namespace "gamma": cannot record the namespace refusal: ` +
		`invalid role or grant: housekeeping principal ` + id
	if g != nil || !errors.Is(err, access.ErrInvalid) || err.Error() != want {
		t.Fatalf("want no grant and the refusal that was not recorded, got %v", err)
	}
	if _, getErr := f.store.GetNamespace(ctx, ns.Name); !errors.Is(getErr, namespace.ErrNotFound) {
		t.Fatal("namespace after refusal")
	}
	after, err := f.store.List(ctx, audit.ServerScope, page)
	if err != nil || len(after.Entries) != len(before.Entries) {
		t.Fatal("server audit after a failed append")
	}
}
