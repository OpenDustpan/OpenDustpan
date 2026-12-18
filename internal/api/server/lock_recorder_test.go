package server_test

import (
	"database/sql"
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
	st, h := lockHandler(t, setup, rec, filepath.Join(t.TempDir(), "dustpan.db"))
	w := postLockedNamespace(t, h)
	if w.Code != want {
		t.Fatalf("access=%t: create = %d, want %d", setup.access, w.Code, want)
	}
	checkLockResult(t, st, setup, want)
}

func lockHandler(t *testing.T, setup lockSetup, rec apiserver.LockRecorder, path string) (*sqlite.Store, http.Handler) {
	t.Helper()
	st := openServerTemplateStore(t, path)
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
	return st, h
}

func postLockedNamespace(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
	t.Helper()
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
	return w
}

func TestNamespaceCreateLockedHousekeepingRefusal(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "dustpan.db")
	st, h := lockHandler(t, lockSetup{access: true, store: true}, lockTestRecorder{fail: false}, path)
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := db.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	const id = "prn-housekeeping-issuer-rotation"
	_, execErr := db.ExecContext(
		t.Context(),
		"UPDATE principals SET subject = 'hostile' WHERE id = ?",
		id,
	)
	if execErr != nil {
		t.Fatal(execErr)
	}
	page := audit.Page{Size: audit.MaxPageSize, Before: 0}
	before, err := st.List(t.Context(), audit.ServerScope, page)
	if err != nil {
		t.Fatal(err)
	}
	w := postLockedNamespace(t, h)
	const body = `{"message":"create namespace \"gamma\": invalid role or grant: housekeeping principal prn-housekeeping-issuer-rotation","code":400}`
	if w.Code != http.StatusBadRequest || strings.TrimSpace(w.Body.String()) != body {
		t.Fatalf("unexpected refusal, status %d", w.Code)
	}
	checkLockResult(t, st, lockSetup{access: true, store: true}, http.StatusBadRequest)
	checkHousekeepingAudit(t, st, id, len(before.Entries))
}

func checkHousekeepingAudit(t *testing.T, st *sqlite.Store, id string, before int) {
	t.Helper()
	page := audit.Page{Size: audit.MaxPageSize, Before: 0}
	after, err := st.List(t.Context(), audit.ServerScope, page)
	if err != nil || len(after.Entries) != before+1 {
		t.Fatal("want one server audit entry")
	}
	got := after.Entries[0]
	if got.Object != id || got.Reason != "invalid housekeeping principal" || got.Outcome != audit.OutcomeDenied ||
		got.Action != string(identity.ActionServerCreateNamespace) {
		t.Fatal("wrong denial")
	}
	local, err := st.List(t.Context(), "gamma", page)
	if err != nil || len(local.Entries) != 0 {
		t.Fatal("unexpected namespace audit")
	}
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
