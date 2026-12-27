package dustpan

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	blobfs "opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

const itemKeyCleanupTestToken = "admin-token-for-item-key-cleanup-test-0123456789"

// TestItemKeyCleanupOfTheServer runs the schedule of a server with the grants
// that a new namespace gets. It deletes the old blob that no record names and
// keeps a young one. With no grant, it deletes nothing.
func TestItemKeyCleanupOfTheServer(t *testing.T) {
	t.Parallel()

	for name, open := range map[string]func(t *testing.T) *BuiltinStore{
		"sqlite": openSQLiteForJobTokens, "postgres": openPostgresForJobTokens,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			checkItemKeyCleanup(t, open(t))
		})
	}
}

func checkItemKeyCleanup(t *testing.T, st *BuiltinStore) {
	t.Helper()

	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close the store: %v", err)
		}
	})

	dir := t.TempDir()
	srv := itemKeyCleanupServer(t, st, dir)

	ns := createNamespaceOverHTTP(t, srv, st, "acme")
	orphan, young := putItemKeyBlob(t, dir, ns.ID, 25*time.Hour), putItemKeyBlob(t, dir, ns.ID, 23*time.Hour)

	const want = `{"namespaces":1,"deleted":1,"denied":0,"notHome":0,"failed":0,"held":false,"capped":false}`
	if got := runItemKeyCleanup(t, srv); got != want {
		t.Fatalf("result = %s, want %s", got, want)
	}

	if _, err := os.Stat(orphan); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the orphan is still there: %v", err)
	}

	if _, err := os.Stat(young); err != nil {
		t.Errorf("the young blob is gone: %v", err)
	}

	checkItemKeyCleanupEntry(
		t,
		st,
		audit.OutcomeSuccess,
		"item key blobs with no record, older than 24h0m0s: 1 to delete",
	)
	revokeItemKeyCleanup(t, srv)

	kept := putItemKeyBlob(t, dir, ns.ID, 25*time.Hour)

	const denied = `{"namespaces":1,"deleted":0,"denied":1,"notHome":0,"failed":0,"held":false,"capped":false}`
	if got := runItemKeyCleanup(t, srv); got != denied {
		t.Fatalf("result with no grant = %s, want %s", got, denied)
	}

	if _, err := os.Stat(kept); err != nil {
		t.Errorf("a cleanup with no grant deleted the blob: %v", err)
	}

	checkItemKeyCleanupEntry(t, st, audit.OutcomeDenied,
		"denied: housekeeping:item-key-cleanup may not namespace:clean-up-item-keys")
}

// itemKeyCleanupServer starts a server on st with its blobs in dir.
func itemKeyCleanupServer(t *testing.T, st *BuiltinStore, dir string) *Server {
	t.Helper()

	blobs, err := blobfs.Open(dir)
	if err != nil {
		t.Fatalf("open the blob store: %v", err)
	}

	wrapper, err := secret.NewBuiltinWrapper([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("key wrapper: %v", err)
	}

	authn, err := identity.NewStaticToken("admin", itemKeyCleanupTestToken)
	if err != nil {
		t.Fatalf("authenticator: %v", err)
	}

	srv, err := NewServer(WithInstallation("test"), WithBuiltinStore(st), WithSecretWrapper(wrapper),
		WithBlobStore(blobs), WithAuthenticator(authn), WithLogger(slog.New(slog.DiscardHandler)),
		WithSettings(st.SettingStore(), access.SettingDeclarations(), nil))
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	if err := srv.Start(t.Context()); err != nil {
		t.Fatalf("start the server: %v", err)
	}

	return srv
}

// callItemKeyCleanupServer sends one request of the administrator to srv and
// returns the body of the answer.
func callItemKeyCleanupServer(t *testing.T, srv *Server, method, target, body string) []byte {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), method, target, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+itemKeyCleanupTestToken)
	req.Header.Set("Content-Type", "application/json")

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code >= http.StatusMultipleChoices {
		t.Fatalf("%s %s = %d %s", method, target, rec.Code, rec.Body)
	}

	return rec.Body.Bytes()
}

func createNamespaceOverHTTP(t *testing.T, srv *Server, st *BuiltinStore, name namespace.Name) namespace.Namespace {
	t.Helper()

	callItemKeyCleanupServer(t, srv, http.MethodPost, "/api/server/namespaces", `{"name":"`+string(name)+`"}`)

	ns, err := st.GetNamespace(t.Context(), name)
	if err != nil {
		t.Fatalf("get the namespace: %v", err)
	}

	return ns
}

// putItemKeyBlob writes an item key blob of ns with the given age in the blob
// directory dir, and returns the path of its file.
func putItemKeyBlob(t *testing.T, dir string, ns namespace.ID, age time.Duration) string {
	t.Helper()

	store, err := blobfs.Open(dir)
	if err != nil {
		t.Fatalf("open the blob store: %v", err)
	}

	key := "namespaces/" + string(ns) + "/item-keys/" + string(secret.NewItemKeyID()) + "/v1-aaaaaaaaaaaaaaaaaaaa"
	if putErr := store.Put(t.Context(), blob.Key(key), strings.NewReader("wrapped")); putErr != nil {
		t.Fatalf("put the blob: %v", putErr)
	}

	path := filepath.Join(dir, filepath.FromSlash(key))

	// The age counts from the time that the file system gave the blob.
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("read the time of the blob: %v", err)
	}

	at := info.ModTime().Add(-age)

	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatalf("set the time of the blob: %v", err)
	}

	return path
}

// runItemKeyCleanup runs the step of the schedule of the cleanup and returns its
// output. The schedule runs each 6 hours, so the test does not wait for it.
func runItemKeyCleanup(t *testing.T, srv *Server) string {
	t.Helper()

	scheduled := false

	for _, spec := range srv.jobSchedules() {
		if spec.Name == "secret.item-key-cleanup" && spec.Kind == kindItemKeyCleanup && spec.Interval == 6*time.Hour {
			scheduled = true
		}
	}

	if !scheduled {
		t.Fatalf("schedules = %+v, want secret.item-key-cleanup each 6 hours", srv.jobSchedules())
	}

	for _, kind := range srv.jobKinds() {
		if kind.Kind != kindItemKeyCleanup {
			continue
		}

		var step durable.StepContext

		out, err := kind.Steps[0].Run(t.Context(), step)
		if err != nil {
			t.Fatalf("run the cleanup: %v", err)
		}

		return string(out)
	}

	t.Fatal("the server has no kind for the cleanup")

	return ""
}

// checkItemKeyCleanupEntry checks the newest entry of the cleanup in acme.
func checkItemKeyCleanupEntry(t *testing.T, st *BuiltinStore, outcome audit.Outcome, reason string) {
	t.Helper()

	entries, ok := st.StorePorts.(audit.Store)
	if !ok {
		t.Fatal("the store keeps no audit entries")
	}

	page, err := entries.List(t.Context(), "acme", audit.Page{Size: 50, Before: 0})
	if err != nil {
		t.Fatalf("list the entries: %v", err)
	}

	for i := range page.Entries {
		e := &page.Entries[i]
		if e.Action != string(identity.ActionNamespaceCleanUpItemKeys) {
			continue
		}

		if e.Outcome != outcome || e.Reason != reason || e.Subject != "housekeeping:item-key-cleanup" {
			t.Errorf("entry = %+v, want %s with %q", e, outcome, reason)
		}

		return
	}

	t.Error("the cleanup wrote no entry")
}

// revokeItemKeyCleanup revokes the grant of the cleanup on acme.
func revokeItemKeyCleanup(t *testing.T, srv *Server) {
	t.Helper()

	const grants = "/api/server/namespaces/acme/grants"

	type grant struct {
		ID string `json:"id"`
	}

	var list struct {
		Grants []grant `json:"grants"`
	}

	body := callItemKeyCleanupServer(t, srv, http.MethodGet, grants+"?role=housekeeping-item-key-cleanup", "")
	if err := json.Unmarshal(body, &list); err != nil || len(list.Grants) != 1 {
		t.Fatalf("grants of the cleanup = %s, %v, want one", body, err)
	}

	callItemKeyCleanupServer(t, srv, http.MethodDelete, grants+"/"+list.Grants[0].ID, "")
}

// TestItemKeyCleanupNeedsItsPorts runs no cleanup on a server with no
// authorizer, so nothing deletes a blob without a decision.
func TestItemKeyCleanupNeedsItsPorts(t *testing.T) {
	t.Parallel()

	st := openSQLiteForJobTokens(t)

	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close the store: %v", err)
		}
	})

	cfg := defaultSettings()
	WithBuiltinStore(st)(cfg)

	if err := applyBuiltinStore(cfg); err != nil {
		t.Fatalf("apply the built-in store: %v", err)
	}

	blobs, err := blobfs.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open the blob store: %v", err)
	}

	namespaces, err := namespace.NewService(namespace.Config{Store: cfg.namespaceStore, Now: nil, Installation: "test"})
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	var svc services

	svc.namespaces = namespaces
	cfg.blobStore, cfg.authorizer = blobs, nil

	if _, ok, err := newItemKeyCleaner(svc, cfg); ok || err != nil {
		t.Errorf("cleaner with no authorizer = %t, %v, want none", ok, err)
	}

	cfg.authorizer = denyAllAuthorizer{}

	if _, ok, err := newItemKeyCleaner(svc, cfg); !ok || err != nil {
		t.Errorf("cleaner = %t, %v, want one", ok, err)
	}
}
