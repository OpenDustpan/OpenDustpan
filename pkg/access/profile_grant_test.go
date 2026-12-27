package access_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// fakeProfiles is a profile folder port over a map from the wire form of a
// live profile object to its folder. A profile that is not in the map is not
// live. A set err fails each read.
type fakeProfiles struct {
	folders map[string]string
	err     error
	mu      sync.Mutex
}

func (p *fakeProfiles) ProfileFolder(_ context.Context, obj identity.Object) (string, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.err != nil {
		return "", false, p.err
	}

	folder, ok := p.folders[obj.String()]

	return folder, ok, nil
}

// set makes the profile obj live in folder.
func (p *fakeProfiles) set(obj identity.Object, folder string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.folders[obj.String()] = folder
}

// drop deletes the profile obj: it is no longer live.
func (p *fakeProfiles) drop(obj identity.Object) {
	p.mu.Lock()
	defer p.mu.Unlock()

	delete(p.folders, obj.String())
}

// errProfileRead is the error of a profile port that fails each read.
var errProfileRead = errors.New("profile read failed")

func profileObject(tb testing.TB, ns namespace.Name, id string) identity.Object {
	tb.Helper()

	obj, err := identity.ProfileObject(ns, id)
	if err != nil {
		tb.Fatalf("profile object: %v", err)
	}

	return obj
}

func folderObject(tb testing.TB, ns namespace.Name, folder string) identity.Object {
	tb.Helper()

	obj, err := identity.ProfileFolderObject(ns, folder)
	if err != nil {
		tb.Fatalf("profile folder object: %v", err)
	}

	return obj
}

// profileFixture is a fixture whose authorizer and service read profiles
// through a fake port: payments/aws (prf-aws) and payments/gcp (prf-gcp)
// in the folder payments, and dev (prf-dev) with no folder, all in acme.
type profileFixture struct {
	*fixture

	profiles *fakeProfiles
	authz    *access.Authorizer
	svc      *access.Service
	aws      identity.Object
	gcp      identity.Object
	dev      identity.Object
	beta     identity.Object
	payments identity.Object
}

func newProfileFixture(tb testing.TB) *profileFixture {
	tb.Helper()

	f := newFixture(tb)
	pf := &profileFixture{
		fixture:  f,
		profiles: &fakeProfiles{folders: map[string]string{}, err: nil, mu: sync.Mutex{}},
		authz:    nil, svc: nil,
		aws:      profileObject(tb, "acme", "prf-aws"),
		gcp:      profileObject(tb, "acme", "prf-gcp"),
		dev:      profileObject(tb, "acme", "prf-dev"),
		beta:     profileObject(tb, "beta", "prf-aws"),
		payments: folderObject(tb, "acme", "payments"),
	}

	pf.profiles.set(pf.aws, "payments")
	pf.profiles.set(pf.gcp, "payments")
	pf.profiles.set(pf.dev, "")
	pf.profiles.set(pf.beta, "payments")

	pf.authz = f.authz.WithProfiles(pf.profiles)

	svc, err := access.NewService(access.ServiceConfig{
		Store: f.store, Directory: f.store, Namespaces: f.store, Authorizer: pf.authz,
		Reach: access.ReachConfig{
			Grants: f.store, Roles: f.store, Callers: f.store, Principals: f.store,
			Collections: nil, Units: f.store, Settings: access.FixedSettings(true), Now: nil,
		}.WithProfiles(pf.profiles),
		Now: nil, NewID: nil,
		BootstrapAdmins: []string{"admin"}, Settings: nil, LimitGroups: nil,
	})
	if err != nil {
		tb.Fatalf("new service: %v", err)
	}

	pf.svc = svc

	return pf
}

// TestProfileGrantChain proves the chain of a profile: a grant on one
// profile gives that profile only, a grant on a profile folder gives each
// profile in it, and a grant on the namespace still gives each profile of
// the namespace.
func TestProfileGrantChain(t *testing.T) {
	t.Parallel()

	f := newProfileFixture(t)
	one := f.person(t, "oneprofile")
	folder := f.person(t, "folderuser")
	ns := f.person(t, "nsuser")

	f.grant(t, prn("oneprofile"), access.RoleViewer, f.aws)
	f.grant(t, prn("folderuser"), access.RoleViewer, f.payments)
	f.grant(t, prn("nsuser"), access.RoleViewer, identity.NamespaceObject("acme"))

	read := identity.ActionProfileRead

	assertChecks(t, f.authz, one, []check{
		{f.aws, read, true},
		{f.gcp, read, false},
		{f.dev, read, false},
		{f.beta, read, false},
		{f.payments, read, false},
		{identity.NamespaceObject("acme"), read, false},
		{f.aws, identity.ActionProfileOpen, false},
	})
	assertChecks(t, f.authz, folder, []check{
		{f.aws, read, true},
		{f.gcp, read, true},
		{f.payments, read, true},
		{f.dev, read, false},
		{f.beta, read, false},
		{identity.NamespaceObject("acme"), read, false},
	})
	assertChecks(t, f.authz, ns, []check{
		{f.aws, read, true},
		{f.gcp, read, true},
		{f.dev, read, true},
		{f.payments, read, true},
		{f.beta, read, false},
	})
}

// TestProfileGrantKeepsRename proves that a grant on a profile follows its
// ID: a rename that moves the profile to another folder keeps the grant on
// the profile, and the grant on the old folder no longer reaches it.
func TestProfileGrantKeepsRename(t *testing.T) {
	t.Parallel()

	f := newProfileFixture(t)
	one := f.person(t, "oneprofile")
	folder := f.person(t, "folderuser")

	f.grant(t, prn("oneprofile"), access.RoleViewer, f.aws)
	f.grant(t, prn("folderuser"), access.RoleViewer, f.payments)

	// The rename of payments/aws to ops/aws keeps the ID prf-aws.
	f.profiles.set(f.aws, "ops")

	read := identity.ActionProfileRead

	assertChecks(t, f.authz, one, []check{{f.aws, read, true}})
	assertChecks(t, f.authz, folder, []check{{f.aws, read, false}, {f.gcp, read, true}})
}

// TestProfileGrantDeletedProfile proves that a grant on a profile gives
// nothing once the profile is deleted, and that a grant on the namespace
// still applies.
func TestProfileGrantDeletedProfile(t *testing.T) {
	t.Parallel()

	f := newProfileFixture(t)
	one := f.person(t, "oneprofile")
	folder := f.person(t, "folderuser")
	ns := f.person(t, "nsuser")

	f.grant(t, prn("oneprofile"), access.RoleViewer, f.aws)
	f.grant(t, prn("folderuser"), access.RoleViewer, f.payments)
	f.grant(t, prn("nsuser"), access.RoleViewer, identity.NamespaceObject("acme"))

	f.profiles.drop(f.aws)

	read := identity.ActionProfileRead

	assertChecks(t, f.authz, one, []check{{f.aws, read, false}})
	assertChecks(t, f.authz, folder, []check{{f.aws, read, false}, {f.gcp, read, true}})
	assertChecks(t, f.authz, ns, []check{{f.aws, read, true}})
}

// TestProfileGrantHostileAuthorizer sends hostile cases straight to the
// authorizer: no profile port, a failed read, and a folder that is not a
// folder name. Each one fails closed.
func TestProfileGrantHostileAuthorizer(t *testing.T) {
	t.Parallel()

	f := newProfileFixture(t)
	one := f.person(t, "oneprofile")
	folder := f.person(t, "folderuser")

	f.grant(t, prn("oneprofile"), access.RoleViewer, f.aws)
	f.grant(t, prn("folderuser"), access.RoleViewer, f.payments)

	read := identity.ActionProfileRead

	t.Run("no profile port", func(t *testing.T) {
		t.Parallel()

		bare := f.authz.WithProfiles(nil)
		assertChecks(t, bare, one, []check{{f.aws, read, false}})
		assertChecks(t, bare, folder, []check{{f.aws, read, false}, {f.payments, read, true}})
	})

	t.Run("failed read", func(t *testing.T) {
		t.Parallel()

		failing := f.authz.WithProfiles(&fakeProfiles{folders: nil, err: errProfileRead, mu: sync.Mutex{}})

		err := failing.Authorize(t.Context(), one, read, f.aws)
		if !errors.Is(err, errProfileRead) {
			t.Fatalf("authorize with a failed read = %v, want the read error", err)
		}
	})

	t.Run("bad folder", func(t *testing.T) {
		t.Parallel()

		bad := &fakeProfiles{folders: map[string]string{f.aws.String(): "Pay/ments"}, err: nil, mu: sync.Mutex{}}

		err := f.authz.WithProfiles(bad).Authorize(t.Context(), one, read, f.aws)
		if !errors.Is(err, access.ErrInvalid) {
			t.Fatalf("authorize with a bad folder = %v, want ErrInvalid", err)
		}
	})
}

// TestProfileGrantService proves the checks of the service on a grant on a
// profile: the profile must be live, and the role must hold data actions
// only. A grant on a profile folder needs no profile.
func TestProfileGrantService(t *testing.T) {
	t.Parallel()

	f := newProfileFixture(t)
	f.person(t, "grantee")

	cases := []struct {
		name string
		obj  identity.Object
		role string
		want error
	}{
		{name: "live profile", obj: f.aws, role: access.RoleViewer, want: nil},
		{name: "folder", obj: f.payments, role: access.RoleViewer, want: nil},
		{
			name: "unknown profile",
			obj:  profileObject(t, "acme", "prf-gone"),
			role: access.RoleViewer,
			want: access.ErrNotFound,
		},
		{
			name: "profile of another namespace",
			obj:  profileObject(t, "beta", "prf-gcp"),
			role: access.RoleViewer,
			want: access.ErrNotFound,
		},
		{name: "installation role on profile", obj: f.aws, role: access.RoleSiteAdministrator, want: access.ErrInvalid},
		{
			name: "installation role on folder",
			obj:  f.payments,
			role: access.RoleSiteAdministrator,
			want: access.ErrInvalid,
		},
	}

	for _, tc := range cases {
		_, err := f.svc.Grant(t.Context(), testEntry(), admin(), access.GrantInput{
			ExpiresAt: nil, Object: tc.obj, Role: tc.role, Subject: prn("grantee"),
		})

		switch {
		case tc.want == nil && err != nil:
			t.Errorf("%s: grant = %v, want nil", tc.name, err)
		case tc.want != nil && !errors.Is(err, tc.want):
			t.Errorf("%s: grant = %v, want %v", tc.name, err, tc.want)
		default:
		}
	}
}

// TestProfileGrantNamespaceAdmin proves that the holder of
// namespace:manage-access on the namespace grants on its profiles and
// folders, and that a holder of a role on one profile cannot grant on it.
func TestProfileGrantNamespaceAdmin(t *testing.T) {
	t.Parallel()

	f := newProfileFixture(t)
	nsAdmin := f.person(t, "nsadmin")
	reader := f.person(t, "reader")
	f.person(t, "grantee")

	f.grant(t, prn("nsadmin"), access.RoleAdmin, identity.NamespaceObject("acme"))
	f.grant(t, prn("reader"), access.RoleViewer, f.aws)

	for _, obj := range []identity.Object{f.aws, f.payments} {
		_, err := f.svc.Grant(t.Context(), testEntry(), nsAdmin, access.GrantInput{
			ExpiresAt: nil, Object: obj, Role: access.RoleViewer, Subject: prn("grantee"),
		})
		if err != nil {
			t.Errorf("namespace admin grant on %q = %v, want nil", obj.String(), err)
		}
	}

	_, err := f.svc.Grant(t.Context(), testEntry(), reader, access.GrantInput{
		ExpiresAt: nil, Object: f.aws, Role: access.RoleViewer, Subject: prn("grantee"),
	})
	if !errors.Is(err, identity.ErrDenied) && !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("grant by a reader of the profile = %v, want a refusal", err)
	}
}

// TestProfileGrantNeedsManageAccess proves that the grant check on a
// profile or a folder is namespace:manage-access and not a data action: a
// maintainer of the namespace holds each action of viewer, so only the
// manage-access check refuses its grant of viewer.
func TestProfileGrantNeedsManageAccess(t *testing.T) {
	t.Parallel()

	f := newProfileFixture(t)
	maintainer := f.person(t, "maintainer")
	f.person(t, "grantee")

	f.grant(t, prn("maintainer"), access.RoleMaintainer, identity.NamespaceObject("acme"))

	for _, obj := range []identity.Object{f.aws, f.payments} {
		_, err := f.svc.Grant(t.Context(), testEntry(), maintainer, access.GrantInput{
			ExpiresAt: nil, Object: obj, Role: access.RoleViewer, Subject: prn("grantee"),
		})
		if !errors.Is(err, identity.ErrDenied) {
			t.Errorf("grant by a maintainer on %q = %v, want ErrDenied", obj.String(), err)
		}
	}
}

// TestProfileGrantListObjects proves that a grant on a profile or a folder
// gives no list scope: a scope holds no set of profiles.
func TestProfileGrantListObjects(t *testing.T) {
	t.Parallel()

	f := newProfileFixture(t)
	one := f.person(t, "oneprofile")

	f.grant(t, prn("oneprofile"), access.RoleViewer, f.aws)
	f.grant(t, prn("oneprofile"), access.RoleViewer, f.payments)

	scope, err := f.authz.ListObjects(t.Context(), one, identity.ActionProfileRead)
	if err != nil {
		t.Fatalf("list objects: %v", err)
	}

	if !scope.IsEmpty() {
		t.Fatalf("scope = %+v, want empty", scope)
	}
}

// coversTarget reports whether holder covers the target reach of id.
func coversTarget(t *testing.T, cfg access.ReachConfig, holder access.Reach, id string) bool {
	t.Helper()

	target, err := access.TargetReachOf(t.Context(), cfg, id)
	if err != nil {
		t.Fatalf("target reach: %v", err)
	}

	covers, err := holder.Covers(t.Context(), target)
	if err != nil {
		t.Fatalf("cover of %s: %v", id, err)
	}

	return covers
}

// TestProfileGrantReach proves that the reach of a principal holds its grant
// on a profile, follows the folder of the profile, and fails when no
// profile port can tell whether the grant gives something.
func TestProfileGrantReach(t *testing.T) {
	t.Parallel()

	f := newProfileFixture(t)
	f.person(t, "oneprofile")
	f.person(t, "folderuser")

	f.grant(t, prn("oneprofile"), access.RoleViewer, f.aws)
	f.grant(t, prn("folderuser"), access.RoleViewer, f.payments)

	cfg := access.ReachConfig{
		Grants: f.store, Roles: f.store, Callers: f.store, Principals: f.store,
		Collections: nil, Units: f.store, Settings: access.FixedSettings(true), Now: nil,
	}

	one, err := access.ReachOf(t.Context(), cfg.WithProfiles(f.profiles), "prn-oneprofile")
	if err != nil {
		t.Fatalf("reach: %v", err)
	}

	folder, err := access.ReachOf(t.Context(), cfg.WithProfiles(f.profiles), "prn-folderuser")
	if err != nil {
		t.Fatalf("reach: %v", err)
	}

	profiled := cfg.WithProfiles(f.profiles)

	if !coversTarget(t, profiled, folder, "prn-oneprofile") {
		t.Fatal("the folder does not cover one profile")
	}

	if coversTarget(t, profiled, one, "prn-folderuser") {
		t.Fatal("one profile covers the folder")
	}

	if _, err = access.ReachOf(t.Context(), cfg, "prn-oneprofile"); !errors.Is(err, access.ErrMissingDependency) {
		t.Fatalf("reach with no profile port = %v, want ErrMissingDependency", err)
	}

	f.profiles.drop(f.aws)

	gone, err := access.ReachOf(t.Context(), cfg.WithProfiles(f.profiles), "prn-oneprofile")
	if err != nil {
		t.Fatalf("reach of a deleted profile: %v", err)
	}

	has, err := gone.Has(t.Context(), identity.ActionProfileRead, f.aws)
	if err != nil || has {
		t.Fatalf("reach on a deleted profile = %t, %v, want false", has, err)
	}
}
