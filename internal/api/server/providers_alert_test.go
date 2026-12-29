package server_test

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/setting"
)

// brokenAuditStore makes the audit entry of each provider write invalid while
// broken is set. The real store then refuses the entry in the transaction of
// the write, so the test shows that the real store rolls the change back.
type brokenAuditStore struct {
	session.ProviderConfigStore

	broken *atomic.Bool
}

func (s brokenAuditStore) CreateProviderConfig(
	ctx context.Context, p session.ProviderConfig, e audit.Entry, reach reachCheck,
) error {
	return s.ProviderConfigStore.CreateProviderConfig(ctx, p, s.entry(e), reach)
}

func (s brokenAuditStore) UpdateProviderConfig(
	ctx context.Context, p session.ProviderConfig, e audit.Entry, guard setting.Guard, reach reachCheck,
) error {
	return s.ProviderConfigStore.UpdateProviderConfig(ctx, p, s.entry(e), guard, reach)
}

func (s brokenAuditStore) DisableProviderConfig(
	ctx context.Context, p session.ProviderConfig, e audit.Entry, guard setting.Guard,
) (bool, error) {
	return s.ProviderConfigStore.DisableProviderConfig(ctx, p, s.entry(e), guard)
}

func (s brokenAuditStore) DeleteProviderConfig(
	ctx context.Context, id string, e audit.Entry, guard setting.Guard,
) error {
	return s.ProviderConfigStore.DeleteProviderConfig(ctx, id, s.entry(e), guard)
}

func (s brokenAuditStore) entry(e audit.Entry) audit.Entry {
	if s.broken.Load() {
		e.Action = ""
	}

	return e
}

// TestProviderChangeAuditFailure proves that a create, a change, a disable and
// a delete of a provider answer 500 when the audit entry cannot be written,
// and that nothing of the change stays.
func TestProviderChangeAuditFailure(t *testing.T) {
	t.Parallel()

	const path = "/api/server/sign-in-providers"

	broken := &atomic.Bool{}
	e := newProviderEnvStore(t, nil, func(st *sqlite.Store) session.ProviderConfigStore {
		return brokenAuditStore{ProviderConfigStore: st, broken: broken}
	})

	broken.Store(true)

	if rec := e.adminDo(t, http.MethodPost, path, e.hubBody()); rec.Code != http.StatusInternalServerError {
		t.Fatalf("create with a failed audit write = %d %s, want 500", rec.Code, rec.Body.String())
	}

	if rec := e.adminDo(t, http.MethodGet, path+"/hub", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("read after the failed create = %d %s, want 404", rec.Code, rec.Body.String())
	}

	// A failed create with another user-info URL must not bind the ID to that
	// URL, or the corrected create below could never succeed.
	other := strings.Replace(e.hubBody(), e.hub.UserinfoEndpoint(), "https://other.example/user", 1)

	if rec := e.adminDo(t, http.MethodPost, path, other); rec.Code != http.StatusInternalServerError {
		t.Fatalf("create of another URL with a failed audit write = %d %s, want 500", rec.Code, rec.Body.String())
	}

	broken.Store(false)

	if rec := e.adminDo(t, http.MethodPost, path, e.hubBody()); rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s, want 201", rec.Code, rec.Body.String())
	}

	before := e.adminDo(t, http.MethodGet, path+"/hub", "").Body.String()

	broken.Store(true)

	for _, tc := range []struct{ name, method, body string }{
		{"claim mapping", http.MethodPatch, `{"version":1,"claims":{"name":"login"}}`},
		{"disable", http.MethodPatch, `{"version":1,"enabled":false}`},
		{"delete", http.MethodDelete, ""},
	} {
		rec := e.adminDo(t, tc.method, path+"/hub", tc.body)
		if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "audit") {
			t.Errorf("%s with a failed audit write = %d %s, want 500 with no detail",
				tc.name, rec.Code, rec.Body.String())
		}

		if after := e.adminDo(t, http.MethodGet, path+"/hub", "").Body.String(); after != before {
			t.Errorf("%s with a failed audit write changed the provider:\n%s\n%s", tc.name, before, after)
		}
	}
}
