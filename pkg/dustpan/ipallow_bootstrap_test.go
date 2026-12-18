package dustpan_test

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/setting"
)

type countedNamespaceSettings struct {
	sqlite.SettingStore

	reads *atomic.Int64
}

func (s countedNamespaceSettings) Load(ctx context.Context, scope setting.Scope) (setting.Stored, error) {
	if !scope.IsInstallation() {
		s.reads.Add(1)
	}

	return s.SettingStore.Load(ctx, scope)
}

func TestIPAllowlistBootstrapToken(t *testing.T) {
	t.Parallel()

	var reads atomic.Int64
	srv, st := newIPAllowlistServerWith(t, func(st *sqlite.Store) dustpan.Option {
		store := countedNamespaceSettings{SettingStore: st.SettingStore(), reads: &reads}
		return dustpan.WithSettings(store, access.SettingDeclarations(), nil)
	})
	checkNamespaceCredential(t, startedHandler(t, srv), st, namespaceCredential{
		reads:         reads.Load,
		path:          "/api/dustpan/v1/namespaces/acme/settings",
		authorization: "Bearer " + adminToken,
		action:        "namespace:read-settings",
		reason:        "denied by policy on GET /api/dustpan/v1/namespaces/{namespace}/settings",
		subject:       "admin",
	})
}

// TestIPAllowlistBootstrapTokenNamespaceList checks that the list of
// namespaces leaves out acme for the bootstrap admin token from an address
// outside the list of acme, and that the total leaves it out too.
func TestIPAllowlistBootstrapTokenNamespaceList(t *testing.T) {
	t.Parallel()

	srv, _ := newIPAllowlistServerWith(t)

	cases := []struct {
		name     string
		remote   string
		wantAcme bool
	}{
		{name: "outside the list", remote: "192.0.2.10:4000", wantAcme: false},
		{name: "inside the list", remote: "198.51.100.7:4000", wantAcme: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			names := listNamespacesFrom(t, srv, adminToken, tc.remote)
			if got := slices.Contains(names, "acme"); got != tc.wantAcme {
				t.Fatalf("namespaces = %v, acme listed %t, want %t", names, got, tc.wantAcme)
			}

			if total := namespaceTotalFrom(t, srv, adminToken, tc.remote); total != int64(len(names)) {
				t.Fatalf("namespace total = %d, want %d", total, len(names))
			}
		})
	}
}
