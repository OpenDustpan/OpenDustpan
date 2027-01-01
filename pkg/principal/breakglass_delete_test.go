package principal_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// deleteSpy records each delete write and accepts it, so only the service
// can refuse. writeErr is the answer of each notice write.
type deleteSpy struct {
	principal.Store

	writeErr error
	// spaces, when not empty, is the namespace that each read of a
	// principal answers, in order: a record that changes between two reads.
	spaces []namespace.Name
	notice notify.Notification
	fence  namespace.Fence
	entry  audit.Entry
	method string
	writes int
}

func (s *deleteSpy) GetPrincipal(ctx context.Context, id string) (principal.Principal, error) {
	p, err := s.Store.GetPrincipal(ctx, id)
	if len(s.spaces) != 0 {
		p.Namespace, s.spaces = s.spaces[0], s.spaces[1:]
	}

	return p, err
}

func (s *deleteSpy) DisableBreakGlassWithNotice(context.Context, string, audit.Entry, notify.Notification) error {
	s.writes++
	s.method = "disable"

	return s.writeErr
}

func (s *deleteSpy) DeleteBreakGlassWithNotice(
	_ context.Context, _ string, e audit.Entry, n notify.Notification,
) error {
	s.writes++
	s.method, s.entry, s.notice = "installation", e, n

	return s.writeErr
}

func (s *deleteSpy) DeleteNamespaceBreakGlassWithNotice(
	_ context.Context, _ string, fence namespace.Fence, e audit.Entry, n notify.Notification,
) error {
	s.writes++
	s.method, s.fence, s.entry, s.notice = "namespace", fence, e, n

	return s.writeErr
}

func (s *deleteSpy) DeletePrincipal(context.Context, string, audit.Entry) error {
	s.writes++
	s.method = "plain"

	return nil
}

func (s *deleteSpy) DeleteNamespacePrincipal(context.Context, string, namespace.Fence, audit.Entry) error {
	s.writes++
	s.method = "plain namespace"

	return nil
}

// deleteFixture holds a store with two break-glass accounts of the
// installation, one of each namespace acme and beta, a plain person and a
// stored operator.
type deleteFixture struct {
	st  *sqlite.Store
	spy *deleteSpy
	svc *principal.Service
}

func newDeleteFixture(t *testing.T) *deleteFixture {
	t.Helper()

	st, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "dustpan.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	storeBreakGlass(t, st, "prn-target", "target")
	storeBreakGlass(t, st, "prn-spare", "spare")

	people := []principal.Principal{
		deletePerson("prn-plain", "plain", "", false),
		deletePerson("prn-operator", "operator", "", false),
	}
	for i := range people {
		createErr := st.CreatePrincipal(t.Context(), people[i], storetest.ServerChange(time.Unix(0, 0), "@server"))
		if createErr != nil {
			t.Fatal(createErr)
		}
	}

	for _, ns := range []namespace.Name{"acme", "beta"} {
		nsErr := st.CreateNamespace(t.Context(), namespace.Namespace{
			ID: namespace.NewID(), CreatedAt: time.Unix(0, 0), Name: ns, PrimaryInstallation: "",
			Overrides: namespace.Overrides{Forced: false, Unlocked: false}, FailoverVersion: 1,
		})
		if nsErr != nil {
			t.Fatal(nsErr)
		}

		id := "prn-ns-" + string(ns)
		fence, e := storetest.GrantWrite(t, st, identity.NamespaceObject(ns), time.Unix(0, 0), principal.Ref(id))

		createErr := st.CreateNamespacePrincipal(t.Context(), deletePerson(id, id, ns, true), fence, e)
		if createErr != nil {
			t.Fatal(createErr)
		}
	}

	spy := new(deleteSpy)
	spy.Store = st

	svc, err := principal.NewService(principal.Config{
		Store: spy, Guard: permissiveGuard{}, GroupReach: nil, Namespaces: st,
		Tokens: nil, TempAdmins: nil, Now: breakGlassTestTime, NewID: nil,
	})
	if err != nil {
		t.Fatalf("service: %v", err)
	}

	return &deleteFixture{st: st, spy: spy, svc: svc}
}

func deletePerson(id, subject string, ns namespace.Name, breakGlass bool) principal.Principal {
	return principal.Principal{
		CreatedAt: time.Unix(0, 0), UpdatedAt: time.Unix(0, 0), DisabledAt: time.Time{},
		ID: id, Subject: subject, DisplayName: subject, Kind: principal.KindPerson,
		Source: principal.SourceLocal, Namespace: ns, GroupCount: 0, BreakGlass: breakGlass,
	}
}

// bootstrapCaller returns the full bootstrap identity and its entry.
func bootstrapCaller(t *testing.T) (identity.Principal, audit.Entry) {
	t.Helper()

	return bootstrapAdmin(t), testEntry()
}

// operatorCaller returns a stored person that is not an administrator, and
// its entry.
func operatorCaller() (identity.Principal, audit.Entry) {
	var caller identity.Principal
	caller.Subject = "operator"
	caller.Kind = identity.KindPerson

	e := testEntry()
	e.Subject = caller.Subject

	return caller, e
}

// TestDeleteBreakGlassServiceGuards sends hostile input straight to the
// service. The spy store accepts every write, so only the service can
// refuse.
func TestDeleteBreakGlassServiceGuards(t *testing.T) {
	t.Parallel()

	bootstrap, e := bootstrapCaller(t)

	for _, tc := range []struct {
		run  func(f *deleteFixture) error
		want error
		name string
	}{
		{name: "no prefix", want: principal.ErrInvalid, run: func(f *deleteFixture) error {
			return f.svc.DeleteBreakGlass(t.Context(), e, bootstrap, "target")
		}},
		{name: "slash", want: principal.ErrInvalid, run: func(f *deleteFixture) error {
			return f.svc.DeleteBreakGlass(t.Context(), e, bootstrap, "prn-a/b")
		}},
		{name: "65 bytes", want: principal.ErrInvalid, run: func(f *deleteFixture) error {
			return f.svc.DeleteBreakGlass(t.Context(), e, bootstrap, "prn-"+strings.Repeat("a", 61))
		}},
		{name: "unknown caller kind", want: principal.ErrInvalid, run: func(f *deleteFixture) error {
			caller := bootstrap
			caller.Kind = "robot"

			return f.svc.DeleteBreakGlass(t.Context(), e, caller, "prn-target")
		}},
		{name: "subject with a line feed", want: principal.ErrInvalid, run: func(f *deleteFixture) error {
			caller := bootstrap
			caller.Subject = "admin\n"

			return f.svc.DeleteBreakGlass(t.Context(), e, caller, "prn-target")
		}},
		{name: "not break-glass", want: principal.ErrNotBreakGlass, run: func(f *deleteFixture) error {
			return f.svc.DeleteBreakGlass(t.Context(), e, bootstrap, "prn-plain")
		}},
		{name: "audit subject of another caller", want: principal.ErrBreakGlassActorRefused, run: func(f *deleteFixture) error {
			forged := e
			forged.Subject = "someone-else"

			return f.svc.DeleteBreakGlass(t.Context(), forged, bootstrap, "prn-target")
		}},
		{name: "empty kind that is not the bootstrap token", want: principal.ErrBreakGlassActorRefused, run: func(f *deleteFixture) error {
			caller := bootstrap
			caller.TokenID = "tok-a"
			entry := e
			entry.TokenID = caller.TokenID

			return f.svc.DeleteBreakGlass(t.Context(), entry, caller, "prn-target")
		}},
		{name: "administrator of another authenticator", want: principal.ErrBreakGlassActorRefused, run: func(f *deleteFixture) error {
			return f.svc.DeleteBreakGlass(t.Context(), e, embedderAdmin(), "prn-target")
		}},
		{name: "person with no stored record", want: principal.ErrBreakGlassActorRefused, run: func(f *deleteFixture) error {
			caller := bootstrap
			caller.Kind = identity.KindPerson

			return f.svc.DeleteBreakGlass(t.Context(), e, caller, "prn-target")
		}},
		{name: "namespace of another route", want: principal.ErrNotFound, run: func(f *deleteFixture) error {
			return f.svc.DeleteNamespaceBreakGlass(t.Context(), e, bootstrap, "acme", "prn-ns-beta")
		}},
		{name: "installation account through a namespace route", want: principal.ErrNotFound, run: func(f *deleteFixture) error {
			return f.svc.DeleteNamespaceBreakGlass(t.Context(), e, bootstrap, "acme", "prn-target")
		}},
		{name: "reach refuses a namespace account", want: identity.ErrDenied, run: func(f *deleteFixture) error {
			f.svc = f.svc.WithInstallationReach(falseReach{})
			caller, entry := operatorCaller()

			return f.svc.DeleteBreakGlass(t.Context(), entry, caller, "prn-ns-acme")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newDeleteFixture(t)
			if err := tc.run(f); !errors.Is(err, tc.want) || f.spy.writes != 0 {
				t.Fatalf("error = %v with %d writes, want %v and no write", err, f.spy.writes, tc.want)
			}
		})
	}
}

// TestDeleteBreakGlassNotice checks the notice and the method that the
// service sends to the store for each scope of the account.
func TestDeleteBreakGlassNotice(t *testing.T) {
	t.Parallel()

	bootstrap, e := bootstrapCaller(t)

	for _, tc := range []struct {
		run    func(f *deleteFixture) error
		name   string
		id     string
		method string
		fence  namespace.Name
	}{
		{name: "installation account", id: "prn-target", method: "installation", fence: "", run: func(f *deleteFixture) error {
			return f.svc.DeleteBreakGlass(t.Context(), e, bootstrap, "prn-target")
		}},
		{
			name: "namespace account through the installation", id: "prn-ns-acme", method: "namespace", fence: "acme",
			run: func(f *deleteFixture) error {
				return f.svc.DeleteBreakGlass(t.Context(), e, bootstrap, "prn-ns-acme")
			},
		},
		{
			name: "namespace account through its route", id: "prn-ns-acme", method: "namespace", fence: "acme",
			run: func(f *deleteFixture) error {
				return f.svc.DeleteNamespaceBreakGlass(t.Context(), e, bootstrap, "acme", "prn-ns-acme")
			},
		},
		{
			name: "namespace administrator without installation reach", id: "prn-ns-acme", method: "namespace", fence: "acme",
			run: func(f *deleteFixture) error {
				f.svc = f.svc.WithInstallationReach(falseReach{})
				caller, entry := operatorCaller()

				return f.svc.DeleteNamespaceBreakGlass(t.Context(), entry, caller, "acme", "prn-ns-acme")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newDeleteFixture(t)
			if err := tc.run(f); err != nil || f.spy.writes != 1 || f.spy.method != tc.method {
				t.Fatalf(
					"error = %v, writes %d, method %q; want one %q write",
					err,
					f.spy.writes,
					f.spy.method,
					tc.method,
				)
			}

			checkDeleteNotice(t, f.spy, tc.id, tc.fence)
		})
	}
}

func checkDeleteNotice(t *testing.T, spy *deleteSpy, id string, fence namespace.Name) {
	t.Helper()

	checkDeleteNoticeShape(t, spy.notice, id)

	if spy.fence.Namespace != fence || spy.entry.Object != principal.Ref(id) {
		t.Fatalf(
			"fence %q and entry object %q, want %q and %q",
			spy.fence.Namespace,
			spy.entry.Object,
			fence,
			principal.Ref(id),
		)
	}

	if fence != "" && spy.entry.Namespace != fence {
		t.Fatalf("entry namespace = %q, want %q", spy.entry.Namespace, fence)
	}
}

// checkDeleteNoticeShape checks the attributes and the fixed fields of the
// notice of the delete of id.
func checkDeleteNoticeShape(t *testing.T, n notify.Notification, id string) {
	t.Helper()

	keys := make([]string, 0, len(n.Attributes))

	for k := range n.Attributes {
		keys = append(keys, k)
	}

	slices.Sort(keys)

	want := []string{"actor.id", "actor.kind", "deleted.at", "principal.id"}
	if !slices.Equal(keys, want) || n.Attributes["principal.id"] != id {
		t.Fatalf("notice attributes = %v, want the keys %v", n.Attributes, want)
	}

	if n.Type != notify.BreakGlassDeleted || !n.Scope.IsServer() || n.Severity != notify.SeverityWarning ||
		!strings.HasPrefix(n.DedupeKey, "break-glass.deleted/"+id+"/") ||
		!slices.Equal(n.Recipients, []notify.Recipient{{Admins: true, Principal: "", Group: ""}}) ||
		!strings.HasPrefix(n.Summary, "Break-glass account "+id+" was deleted by ") {
		t.Fatalf("notice = %+v", n)
	}
}

// TestDeleteBreakGlassPassesStoreErrors proves that the service returns the
// error of the store unchanged and calls no other delete: maintenance mode,
// a stale fence and a failed notice.
func TestDeleteBreakGlassPassesStoreErrors(t *testing.T) {
	t.Parallel()

	bootstrap, e := bootstrapCaller(t)

	for _, want := range []error{
		maintenance.ErrInMaintenance,
		namespace.ErrFenced,
		errors.Join(principal.ErrBreakGlassNoticeFailed, namespace.ErrNotFound),
	} {
		f := newDeleteFixture(t)
		f.spy.writeErr = want

		err := f.svc.DeleteBreakGlass(t.Context(), e, bootstrap, "prn-ns-acme")
		if !errors.Is(err, want) || f.spy.writes != 1 || f.spy.method != "namespace" {
			t.Fatalf(
				"error = %v with %d writes (%s), want %v and one notice write",
				err,
				f.spy.writes,
				f.spy.method,
				want,
			)
		}
	}
}

// TestDeleteBreakGlassNeedsTheStorePort proves that a store without the port
// fails closed and is not called.
func TestDeleteBreakGlassNeedsTheStorePort(t *testing.T) {
	t.Parallel()

	f := newDeleteFixture(t)
	hidden, err := principal.NewService(principal.Config{
		Store: struct{ principal.Store }{Store: f.spy}, Guard: permissiveGuard{}, GroupReach: nil,
		Namespaces: f.st, Tokens: nil, TempAdmins: nil, Now: breakGlassTestTime, NewID: nil,
	})
	if err != nil {
		t.Fatal(err)
	}

	bootstrap, e := bootstrapCaller(t)

	for _, run := range []func() error{
		func() error { return hidden.DeleteBreakGlass(t.Context(), e, bootstrap, "prn-target") },
		func() error {
			return hidden.DeleteNamespaceBreakGlass(t.Context(), e, bootstrap, "acme", "prn-ns-acme")
		},
	} {
		if err := run(); !errors.Is(err, principal.ErrBreakGlassNoticeUnavailable) || f.spy.writes != 0 {
			t.Fatalf("error = %v with %d writes, want ErrBreakGlassNoticeUnavailable and no write", err, f.spy.writes)
		}
	}
}

// TestPlainDeleteRefusesBreakGlass proves that each plain delete path of the
// service refuses a break-glass record before any store write. Each row
// reaches one check: the namespace row runs with no namespace reader, so
// endNamespacePrincipal would fail with ErrMissingDependency, not with
// ErrBreakGlassNeedsNotice.
func TestPlainDeleteRefusesBreakGlass(t *testing.T) {
	t.Parallel()

	bootstrap, e := bootstrapCaller(t)

	t.Run("DeletePrincipal of a break-glass record", func(t *testing.T) {
		t.Parallel()

		f := newDeleteFixture(t)
		err := f.svc.DeletePrincipal(t.Context(), e, bootstrap, "prn-target")
		wantNeedsNotice(t, err, f)
	})

	t.Run("DeleteNamespacePrincipal of a break-glass record", func(t *testing.T) {
		t.Parallel()

		f := newDeleteFixture(t)
		svc := withoutNamespaces(t, f)
		err := svc.DeleteNamespacePrincipal(t.Context(), e, bootstrap, "acme", "prn-ns-acme")
		wantNeedsNotice(t, err, f)
	})

	t.Run("endNamespacePrincipal of a break-glass record", func(t *testing.T) {
		t.Parallel()

		f := newDeleteFixture(t)
		p, err := f.st.GetPrincipal(t.Context(), "prn-ns-acme")
		if err != nil {
			t.Fatal(err)
		}

		wantNeedsNotice(t, f.svc.EndNamespacePrincipalForTest(t.Context(), e, p), f)
	})
}

// withoutNamespaces returns a service over the spy of f with a namespace
// reader that reads only through checkInNamespace: the service reads the
// principal of a namespace from the store, and a fence read fails.
func withoutNamespaces(t *testing.T, f *deleteFixture) *principal.Service {
	t.Helper()

	svc, err := principal.NewService(principal.Config{
		Store: f.spy, Guard: permissiveGuard{}, GroupReach: nil, Namespaces: failingNamespaces{},
		Tokens: nil, TempAdmins: nil, Now: breakGlassTestTime, NewID: nil,
	})
	if err != nil {
		t.Fatal(err)
	}

	return svc
}

// errNoFence is the error of failingNamespaces.
var errNoFence = errors.New("no fence in this test")

// failingNamespaces reads no namespace.
type failingNamespaces struct{}

func (failingNamespaces) GetNamespace(context.Context, namespace.Name) (namespace.Namespace, error) {
	return namespace.Namespace{}, errNoFence
}

func wantNeedsNotice(t *testing.T, err error, f *deleteFixture) {
	t.Helper()

	if !errors.Is(err, principal.ErrBreakGlassNeedsNotice) || f.spy.writes != 0 {
		t.Fatalf(
			"error = %v with %d writes (%s), want ErrBreakGlassNeedsNotice and no write",
			err,
			f.spy.writes,
			f.spy.method,
		)
	}
}

// TestDeleteNamespaceBreakGlassReadsTwice proves that each of the two
// namespace checks of DeleteNamespaceBreakGlass refuses alone. The spy answers
// another namespace on one read only, as a record that moves between two
// reads.
func TestDeleteNamespaceBreakGlassReadsTwice(t *testing.T) {
	t.Parallel()

	bootstrap, e := bootstrapCaller(t)

	for name, spaces := range map[string][]namespace.Name{
		"the first read answers another namespace":  {"beta", "acme"},
		"the second read answers another namespace": {"acme", "beta"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newDeleteFixture(t)
			f.spy.spaces = spaces

			err := f.svc.DeleteNamespaceBreakGlass(t.Context(), e, bootstrap, "acme", "prn-ns-acme")
			if !errors.Is(err, principal.ErrNotFound) || f.spy.writes != 0 {
				t.Fatalf("error = %v with %d writes, want ErrNotFound and no write", err, f.spy.writes)
			}
		})
	}
}
