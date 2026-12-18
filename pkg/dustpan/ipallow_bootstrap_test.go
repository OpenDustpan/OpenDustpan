package dustpan_test

import (
	"context"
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
