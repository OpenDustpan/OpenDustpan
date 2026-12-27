package principal_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/principal/principaltest"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

type falseReach struct{}

func (falseReach) GrantsReachNamespaces(context.Context) (bool, error) {
	return false, nil
}

type trueReach struct{}

func (trueReach) GrantsReachNamespaces(context.Context) (bool, error) {
	return true, nil
}

var errReachRead = errors.New("reach read failed")

type errReach struct{}

func (errReach) GrantsReachNamespaces(context.Context) (bool, error) {
	return false, errReachRead
}

// openPrincipalService builds a principal service over a fresh store with the
// given reach port.
func openPrincipalService(
	t *testing.T, reach principal.InstallationReach,
) (principal.Service, *sqlite.Store) {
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

	svc, err := principal.NewService(principal.Config{
		Store: st, Guard: permissiveGuard{}, GroupReach: nil, Namespaces: st,
		Tokens: nil, TempAdmins: nil, Now: nil, NewID: nil,
	})
	if err != nil {
		t.Fatalf("service: %v", err)
	}

	if reach != nil {
		svc = svc.WithInstallationReach(reach)
	}

	return *svc, st
}

func putNamespacePrincipal(t *testing.T, st *sqlite.Store, id string) {
	t.Helper()

	at := time.Date(2026, time.October, 16, 9, 0, 0, 0, time.UTC)

	ns := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: at, Name: "acme", PrimaryInstallation: "",
		Overrides: namespace.Overrides{Forced: false, Unlocked: false}, FailoverVersion: 1,
	}
	nsErr := st.CreateNamespace(t.Context(), ns)
	if nsErr != nil && !errors.Is(nsErr, namespace.ErrAlreadyExists) {
		t.Fatalf("create namespace: %v", nsErr)
	}

	p := principaltest.AsNamespaceService(principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: id, Subject: "name-" + id,
		DisplayName: "d", Kind: principal.KindService, Source: principal.SourceLocal,
		Namespace: "acme", GroupCount: 0, BreakGlass: false,
	})
	fence, e := storetest.GrantWrite(t, st, identity.NamespaceObject("acme"), at, principal.Ref(id))
	if err := st.CreateNamespacePrincipal(t.Context(), p, fence, e); err != nil {
		t.Fatalf("create principal: %v", err)
	}
}

// permissiveGuard allows every change, so a test reaches the reach check of
// the service and not only the guard.
type permissiveGuard struct{}

func (permissiveGuard) CheckGroupGrants(
	context.Context, identity.Principal, string, string, principal.GroupChange,
) error {
	return nil
}

func (permissiveGuard) CheckPrincipalGrants(context.Context, identity.Principal, string) error {
	return nil
}

// nonAdminCaller returns a caller that the reach check limits.
func nonAdminCaller() identity.Principal {
	return identity.Principal{
		Subject: "", DisplayName: "", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: "", Credential: "",
		JobID: "",
	}
}

// reachAdminCaller returns the bootstrap administrator caller, which the reach
// check does not limit.
func reachAdminCaller() identity.Principal {
	caller := nonAdminCaller()
	caller.Admin = true

	return caller
}

// reachOp is one hostile case of the reach setting at the principal service.
type reachOp struct {
	name       string
	reach      principal.InstallationReach
	id         string
	wantDenied bool
	// disabled prepares the principal in the disabled state, which the
	// enable cases need.
	disabled bool
	run      func(t *testing.T, svc principal.Service, id string) error
}

func updateOp() func(t *testing.T, svc principal.Service, pid string) error {
	return func(t *testing.T, svc principal.Service, pid string) error {
		t.Helper()

		name := "changed"

		_, err := svc.UpdatePrincipal(
			t.Context(), testEntry(), nonAdminCaller(), pid, principal.Change{DisplayName: &name},
		)

		return err
	}
}

func deleteOp() func(t *testing.T, svc principal.Service, pid string) error {
	return func(t *testing.T, svc principal.Service, pid string) error {
		t.Helper()

		return svc.DeletePrincipal(t.Context(), testEntry(), nonAdminCaller(), pid)
	}
}

func enableOp() func(t *testing.T, svc principal.Service, pid string) error {
	return func(t *testing.T, svc principal.Service, pid string) error {
		t.Helper()

		return svc.EnablePrincipal(t.Context(), testEntry(), nonAdminCaller(), pid)
	}
}

func disableOp() func(t *testing.T, svc principal.Service, pid string) error {
	return func(t *testing.T, svc principal.Service, pid string) error {
		t.Helper()

		return svc.DisablePrincipal(t.Context(), testEntry(), nonAdminCaller(), pid)
	}
}

func namespaceUpdateOp() func(t *testing.T, svc principal.Service, pid string) error {
	return func(t *testing.T, svc principal.Service, pid string) error {
		t.Helper()

		_, err := svc.UpdateNamespacePrincipal(
			t.Context(), testEntry(), "acme", pid, principal.Change{DisplayName: nil},
		)

		return err
	}
}

func namespaceDeleteOp() func(t *testing.T, svc principal.Service, pid string) error {
	return func(t *testing.T, svc principal.Service, pid string) error {
		t.Helper()

		return svc.DeleteNamespacePrincipal(t.Context(), testEntry(), nonAdminCaller(), "acme", pid)
	}
}

func reachCases() []reachOp {
	return []reachOp{
		{name: "no port uses true", reach: nil, id: "prn-p1", wantDenied: false, disabled: false, run: updateOp()},
		{
			name: "false denies update", reach: falseReach{}, id: "prn-p2", wantDenied: true, disabled: false,
			run: updateOp(),
		},
		{
			name: "false denies delete", reach: falseReach{}, id: "prn-p3", wantDenied: true, disabled: false,
			run: deleteOp(),
		},
		{
			name: "false denies enable", reach: falseReach{}, id: "prn-p4", wantDenied: true, disabled: true,
			run: enableOp(),
		},
		{
			name: "false denies disable", reach: falseReach{}, id: "prn-p5", wantDenied: true, disabled: false,
			run: disableOp(),
		},
		{
			name:       "true allows update",
			reach:      trueReach{},
			id:         "prn-p6",
			wantDenied: false,
			disabled:   false,
			run:        updateOp(),
		},
		{
			name: "true allows delete", reach: trueReach{}, id: "prn-p10", wantDenied: false, disabled: false,
			run: deleteOp(),
		},
		{
			name: "true allows enable", reach: trueReach{}, id: "prn-p11", wantDenied: false, disabled: true,
			run: enableOp(),
		},
		{
			name: "true allows disable", reach: trueReach{}, id: "prn-p12", wantDenied: false, disabled: false,
			run: disableOp(),
		},
		{
			name: "unreadable denies update", reach: errReach{}, id: "prn-p7", wantDenied: true, disabled: false,
			run: updateOp(),
		},
		{
			name: "unreadable denies delete", reach: errReach{}, id: "prn-p17", wantDenied: true, disabled: false,
			run: deleteOp(),
		},
		{
			name: "unreadable denies enable", reach: errReach{}, id: "prn-p18", wantDenied: true, disabled: true,
			run: enableOp(),
		},
		{
			name: "unreadable denies disable", reach: errReach{}, id: "prn-p19", wantDenied: true, disabled: false,
			run: disableOp(),
		},
		{
			name: "namespace principal update still works", reach: falseReach{}, id: "prn-p8",
			wantDenied: false, disabled: false, run: namespaceUpdateOp(),
		},
		{
			name: "namespace principal delete still works", reach: falseReach{}, id: "prn-p13",
			wantDenied: false, disabled: false, run: namespaceDeleteOp(),
		},
	}
}

// TestInstallationReachPrincipalServiceAdmin checks that the setting false
// does not limit the bootstrap administrator token.
func TestInstallationReachPrincipalServiceAdmin(t *testing.T) {
	t.Parallel()

	svc, st := openPrincipalService(t, falseReach{})
	putNamespacePrincipal(t, st, "prn-p9")

	caller := reachAdminCaller()

	_, err := svc.UpdatePrincipal(t.Context(), testEntry(), caller, "prn-p9", principal.Change{DisplayName: nil})
	if err != nil {
		t.Fatalf("update as admin = %v, want nil", err)
	}

	err = svc.DisablePrincipal(t.Context(), testEntry(), caller, "prn-p9")
	if err != nil {
		t.Fatalf("disable as admin = %v, want nil", err)
	}
}

// TestInstallationReachPrincipalService is the hostile case of the reach
// setting at the principal service layer.
func TestInstallationReachPrincipalService(t *testing.T) {
	t.Parallel()

	for _, tc := range reachCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			runReachCase(t, tc)
		})
	}
}

// runReachCase prepares one principal and runs the operation of the case.
func runReachCase(t *testing.T, tc reachOp) {
	t.Helper()

	svc, st := openPrincipalService(t, tc.reach)
	putNamespacePrincipal(t, st, tc.id)

	if tc.disabled {
		if derr := svc.DisablePrincipal(t.Context(), testEntry(), reachAdminCaller(), tc.id); derr != nil {
			t.Fatalf("prepare a disabled principal: %v", derr)
		}
	}

	before, err := st.GetPrincipal(t.Context(), tc.id)
	if err != nil {
		t.Fatalf("read the principal before the operation: %v", err)
	}

	err = tc.run(t, svc, tc.id)

	if tc.wantDenied {
		if !errors.Is(err, identity.ErrDenied) {
			t.Fatalf("%s = %v, want denied", tc.name, err)
		}

		// A denial stores nothing: the principal is still there, unchanged.
		after, getErr := st.GetPrincipal(t.Context(), tc.id)
		if getErr != nil {
			t.Fatalf("read the principal after the denial: %v", getErr)
		}

		if after != before {
			t.Fatalf("%s changed the stored principal: %+v, want %+v", tc.name, after, before)
		}

		return
	}

	if err != nil {
		t.Fatalf("%s = %v, want nil", tc.name, err)
	}
}

// putInstallationPrincipal stores a service principal of the installation.
func putInstallationPrincipal(t *testing.T, st *sqlite.Store, id string) {
	t.Helper()

	at := time.Date(2026, time.October, 16, 9, 0, 0, 0, time.UTC)

	p := principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: id, Subject: id,
		DisplayName: "d", Kind: principal.KindService, Source: principal.SourceLocal,
		Namespace: "", GroupCount: 0, BreakGlass: false,
	}
	if err := st.CreatePrincipal(t.Context(), p, storetest.ServerChange(at, principal.Ref(id))); err != nil {
		t.Fatalf("create principal: %v", err)
	}
}

// withSeededIDs returns the IDs of the principals that the store seeds and the
// IDs extra, in order. The seeded principals belong to the installation, so
// each list of the installation holds them.
func withSeededIDs(extra ...string) []string {
	out := slices.Clone(extra)
	for _, purpose := range principal.HousekeepingPurposes() {
		out = append(out, purpose.ID())
	}

	slices.Sort(out)

	return out
}

// principalListCase is one case of the list of principals.
type principalListCase struct {
	name    string
	reach   principal.InstallationReach
	want    []string
	wantErr error
}

// TestInstallationReachPrincipalList checks the list of principals: with the
// setting false it lists the principals of the installation only, with true it
// lists every principal, and a failed read returns the error.
func TestInstallationReachPrincipalList(t *testing.T) {
	t.Parallel()

	tests := []principalListCase{
		{
			name: "false lists the installation only", reach: falseReach{}, want: withSeededIDs("prn-inst"),
			wantErr: nil,
		},
		{
			name: "true lists every principal", reach: trueReach{}, want: withSeededIDs("prn-inst", "prn-ns"),
			wantErr: nil,
		},
		{name: "an unreadable setting returns the error", reach: errReach{}, want: nil, wantErr: errReachRead},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			runPrincipalListCase(t, tc)
		})
	}
}

// runPrincipalListCase prepares the principals and checks the page of one
// case.
func runPrincipalListCase(t *testing.T, tc principalListCase) {
	t.Helper()

	svc, st := openPrincipalService(t, tc.reach)

	putInstallationPrincipal(t, st, "prn-inst")
	putNamespacePrincipal(t, st, "prn-ns")

	page, err := svc.ListPrincipals(t.Context(), principal.PageRequest{Prefix: "", Cursor: "", Limit: 0}, "", "")
	if tc.wantErr != nil {
		if !errors.Is(err, tc.wantErr) {
			t.Fatalf("ListPrincipals error = %v, want it to wrap %v", err, tc.wantErr)
		}

		return
	}

	if err != nil {
		t.Fatalf("ListPrincipals = %v, want nil", err)
	}

	ids := make([]string, 0, len(page.Items))
	for i := range page.Items {
		ids = append(ids, page.Items[i].ID)
	}

	slices.Sort(ids)

	if !slices.Equal(ids, tc.want) {
		t.Fatalf("ListPrincipals = %v, want %v", ids, tc.want)
	}

	if page.Total != int64(len(tc.want)) {
		t.Fatalf("ListPrincipals total = %d, want %d", page.Total, len(tc.want))
	}
}

// TestListPrincipalsAsAdministrator checks the list for the caller: the
// setting that limits a grant on the installation does not limit the
// bootstrap administrator, and it limits every other caller and the list that
// does not know the caller. A failed read of the setting returns the error for
// a caller that the setting limits, and does not stop the administrator.
func TestListPrincipalsAsAdministrator(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		reach   principal.InstallationReach
		list    listFunc
		want    []string
		wantErr error
	}{
		{
			name: "the administrator sees the namespaces with the setting false", reach: falseReach{},
			list: listAs(reachAdminCaller), want: withSeededIDs("prn-inst", "prn-ns"), wantErr: nil,
		},
		{
			name: "a caller that is not the administrator is limited", reach: falseReach{},
			list: listAs(nonAdminCaller), want: withSeededIDs("prn-inst"), wantErr: nil,
		},
		{
			name: "the list that does not know the caller is limited", reach: falseReach{},
			list: listPlain, want: withSeededIDs("prn-inst"), wantErr: nil,
		},
		{
			name: "a caller that is not the administrator sees the read error", reach: errReach{},
			list: listAs(nonAdminCaller), want: nil, wantErr: errReachRead,
		},
		{
			name: "the administrator does not depend on the read", reach: errReach{},
			list: listAs(reachAdminCaller), want: withSeededIDs("prn-inst", "prn-ns"), wantErr: nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			runListAsCase(t, tc.reach, tc.list, tc.want, tc.wantErr)
		})
	}
}

// listFunc reads the first page of the list of principals of a service.
type listFunc func(t *testing.T, svc *principal.Service) (principal.Page[principal.Principal], error)

// listPlain is the list that does not know the caller.
func listPlain(t *testing.T, svc *principal.Service) (principal.Page[principal.Principal], error) {
	t.Helper()

	return svc.ListPrincipals(t.Context(), principal.PageRequest{Prefix: "", Cursor: "", Limit: 0}, "", "")
}

// listAs returns the list for the caller that makeCaller builds.
func listAs(makeCaller func() identity.Principal) listFunc {
	return func(t *testing.T, svc *principal.Service) (principal.Page[principal.Principal], error) {
		t.Helper()

		return svc.ListPrincipalsAs(
			t.Context(), makeCaller(), principal.PageRequest{Prefix: "", Cursor: "", Limit: 0}, "", "",
		)
	}
}

// runListAsCase lists the principals of a store that holds one principal of the
// installation and one of a namespace with list, and checks the IDs of the page
// or the error.
func runListAsCase(t *testing.T, reach principal.InstallationReach, list listFunc, want []string, wantErr error) {
	t.Helper()

	svc, st := openPrincipalService(t, reach)

	putInstallationPrincipal(t, st, "prn-inst")
	putNamespacePrincipal(t, st, "prn-ns")

	page, err := list(t, &svc)
	if wantErr != nil {
		if !errors.Is(err, wantErr) {
			t.Fatalf("list error = %v, want it to wrap %v", err, wantErr)
		}

		return
	}

	if err != nil {
		t.Fatalf("list = %v, want nil", err)
	}

	ids := make([]string, 0, len(page.Items))
	for i := range page.Items {
		ids = append(ids, page.Items[i].ID)
	}

	slices.Sort(ids)

	if !slices.Equal(ids, want) || page.Total != int64(len(want)) {
		t.Fatalf("list = %v with total %d, want %v", ids, page.Total, want)
	}
}
