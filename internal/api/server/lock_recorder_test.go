package server_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/setting"
	"opendustpan.org/opendustpan/pkg/setting/settingtest"
)

type lockTestRecorder struct{ fail bool }

func (lockTestRecorder) IPAllowlistLock() apiserver.IPAllowlistLock {
	return apiserver.IPAllowlistLock{On: false, Locked: true}
}

func (l lockTestRecorder) LockEntry(name namespace.Name) (audit.Conditional, bool) {
	rec := ipallow.LockEntry(false, name)
	if l.fail {
		rec.Differs = nil
	}
	return rec, true
}

func TestNamespaceCreateWritesLockEntryInTransaction(t *testing.T) {
	t.Parallel()
	for _, withAccess := range []bool{false, true} {
		checkLockCreate(
			t,
			lockSetup{access: withAccess, store: true},
			lockTestRecorder{fail: false},
			http.StatusCreated,
		)
		checkLockCreate(
			t,
			lockSetup{access: withAccess, store: true},
			lockTestRecorder{fail: true},
			http.StatusInternalServerError,
		)
	}
}

func TestNamespaceCreateRefusedWithoutLockRecorder(t *testing.T) {
	t.Parallel()
	checkLockCreate(t, lockSetup{access: false, store: true}, nil, http.StatusInternalServerError)
}

func TestNamespaceCreateRefusedWithoutNamespaceRecorder(t *testing.T) {
	t.Parallel()
	checkLockCreate(
		t,
		lockSetup{access: false, store: false},
		lockTestRecorder{fail: false},
		http.StatusInternalServerError,
	)
}

type lockSetup struct{ access, store bool }

func checkLockCreate(t *testing.T, setup lockSetup, rec apiserver.LockRecorder, want int) {
	t.Helper()
	st := openServerTemplateStore(t, filepath.Join(t.TempDir(), "dustpan.db"))
	ns, err := namespace.NewService(namespace.Config{Store: st, Now: nil, Installation: "test"})
	if err != nil {
		t.Fatal(err)
	}
	reg, err := setting.NewRegistry(ipallow.SettingDeclarations())
	if err != nil {
		t.Fatal(err)
	}
	static := settingtest.StaticMap{ipallow.SettingEnabled: settingtest.File("false")}
	svc := setting.NewService(st.SettingStore(), reg, static, st, nil)
	cfg := settingsConfig(t, st, ns, selectiveAuthorizer{deny: nil}, svc)
	cfg.Authenticator = subjectAuthenticator{}
	cfg.LockRecorder = rec
	if setup.store {
		cfg.NamespaceRecorder = st
	}
	if setup.access {
		seedNamespaces(t, ns, []namespace.Name{testNamespace})
		cfg.Access = seedRouteAccess(t, st)
	}
	h, err := newCheckedHandler(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"/api/server/namespaces",
		strings.NewReader(`{"name":"gamma"}`),
	)
	r.Header.Set("Authorization", "Bearer admin")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("access=%t: create = %d %s, want %d", setup.access, w.Code, w.Body.String(), want)
	}
	checkLockResult(t, st, setup, want)
}

func checkLockResult(t *testing.T, st *sqlite.Store, setup lockSetup, want int) {
	t.Helper()
	_, err := st.GetNamespace(t.Context(), "gamma")
	page := audit.Page{Size: audit.DefaultPageSize, Before: 0}
	if want == http.StatusCreated {
		if err != nil {
			t.Fatal(err)
		}
		entries, listErr := st.List(t.Context(), "gamma", page)
		if listErr != nil {
			t.Fatal(listErr)
		}
		for i := range entries.Entries {
			if entries.Entries[i].Action == "ip-allowlist.lock-applied" {
				return
			}
		}
		t.Fatalf("access=%t: missing lock entry", setup.access)
	}
	if !errors.Is(err, namespace.ErrNotFound) {
		t.Fatalf("namespace after rollback: %v", err)
	}
	checkLockDenial(t, st, page)
}

func checkLockDenial(t *testing.T, st *sqlite.Store, page audit.Page) {
	t.Helper()
	entries, listErr := st.List(t.Context(), audit.ServerScope, page)
	if listErr != nil {
		t.Fatal(listErr)
	}
	for i := range entries.Entries {
		e := &entries.Entries[i]
		if e.Outcome == audit.OutcomeDenied && e.Action == string(identity.ActionServerCreateNamespace) {
			return
		}
	}
	t.Fatal("missing denial")
}
