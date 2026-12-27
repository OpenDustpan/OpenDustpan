package dustpan_test

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/sqlitetest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/setting/settingtest"
)

func startLockServer(t *testing.T, p ports, opts ...dustpan.Option) http.Handler {
	t.Helper()
	base := append(
		fullServerOptions(t, p.st, p.blobs, p.authn),
		dustpan.WithSettings(p.st.SettingStore(), nil, nil),
		dustpan.WithIPAllowlistStore(p.st),
		dustpan.WithIdempotencyStore(p.st.Idempotency(testWrapper(t))),
	)
	s, err := dustpan.NewServer(append(base, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return startedHandler(t, s)
}

func wantLockStates(t *testing.T, p ports, name namespace.Name, want ...string) {
	t.Helper()
	page, err := p.st.List(t.Context(), name, audit.Page{Size: audit.DefaultPageSize, Before: 0})
	if err != nil {
		t.Fatal(err)
	}
	var states []string
	for i := range page.Entries {
		e := &page.Entries[i]
		if e.Action != "ip-allowlist.lock-applied" {
			continue
		}
		if len(e.Changes) != 1 || e.Changes[0].Key != "state" {
			t.Fatalf("lock detail = %v", e.Changes)
		}
		states = append(states, e.Changes[0].New)
	}
	if !slices.Equal(states, want) {
		t.Fatalf("%s lock states = %v, want %v", name, states, want)
	}
}

func TestLockEntryOncePerNamespace(t *testing.T) {
	t.Parallel()
	p := newPorts(t)
	seedNamespace(t, p.st, "alpha")
	seedNamespace(t, p.st, "beta")
	dustpan.SeedInstallationList(t, p.st, "0.0.0.0/0,::/0")
	on, off := dustpan.WithIPAllowlists(true), dustpan.WithIPAllowlists(false)
	plain := startLockServer(t, p)
	createLockNamespace(t, plain, "gamma")
	wantLockStates(t, p, "gamma")
	wantLockStates(t, p, "alpha")
	startLockServer(t, p, on)
	wantLockStates(t, p, "alpha")
	startLockServer(t, p, off)
	startLockServer(t, p, off)
	wantLockStates(t, p, "alpha", "off")
	wantLockStates(t, p, "beta", "off")
	if entries := serverEntriesOf(t, p); len(entries) != 2 {
		t.Fatalf("installation lock entries = %d, want 2", len(entries))
	}
	startLockServer(t, p, on)
	wantLockStates(t, p, "alpha", "on", "off")
	startLockServer(t, p, off)
	wantLockStates(t, p, "alpha", "off", "on", "off")
}

func TestServerBuiltWithRecorders(t *testing.T) {
	t.Parallel()
	p := newPorts(t)
	h := startLockServer(t, p, dustpan.WithIPAllowlists(false))
	createLockNamespace(t, h, "gamma")
	wantLockStates(t, p, "gamma", "off")
}

func createLockNamespace(t *testing.T, h http.Handler, name string) {
	t.Helper()
	r := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"/api/server/namespaces",
		strings.NewReader(`{"name":`+strconv.Quote(name)+`}`),
	)
	r.Header.Set("Authorization", "Bearer "+adminToken)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", w.Code, w.Body.String())
	}
}

// TestNamespaceLockSettings reads the lock through the production handler.
// The namespace learns only the switch, never the installation list nor the
// installation database value of the switch.
func TestNamespaceLockSettings(t *testing.T) {
	t.Parallel()
	p := newPorts(t)
	seedNamespace(t, p.st, "alpha")
	dustpan.SeedInstallationList(t, p.st, dustpan.OpenInstallationList)
	// The stored switch is the opposite of each static value below, so a row
	// built from the stored value shows it.
	dustpan.SeedInstallationSetting(t, p.st, "ipAllowlist.enabled", "true")
	plain := decodeLockSettings(t, getNamespaceSettings(t, startLockServer(t, p)))
	for _, item := range plain.doc.Settings {
		if item.Key == "ipAllowlist.enabled" {
			t.Fatal("unlocked switch in namespace settings")
		}
	}
	for _, on := range []bool{false, true} {
		h := startLockServer(t, p, dustpan.WithIPAllowlists(on))
		get := getNamespaceSettings(t, h)
		wantLockRow(t, http.MethodGet, decodeLockSettings(t, get), on)
		patch := patchNamespaceSettings(t, h, "{}", "lock-"+rand.Text(), get.Header().Get("ETag"))
		if patch.Code != http.StatusOK {
			t.Fatalf("PATCH = %d %s", patch.Code, patch.Body.String())
		}
		wantLockRow(t, http.MethodPatch, decodeLockSettings(t, patch), on)
	}
}

// TestNamespaceLockSettingsReplay sends one PATCH twice with one key. The
// stored answer is the answer of the first call, with the lock row.
func TestNamespaceLockSettingsReplay(t *testing.T) {
	t.Parallel()
	p := newPorts(t)
	seedNamespace(t, p.st, "alpha")
	dustpan.SeedInstallationList(t, p.st, dustpan.OpenInstallationList)
	h := startLockServer(t, p, dustpan.WithIPAllowlists(true))
	key := "lock-" + rand.Text()
	first := patchNamespaceSettings(t, h, "{}", key, `"0"`)
	second := patchNamespaceSettings(t, h, "{}", key, `"0"`)
	if first.Code != http.StatusOK || second.Code != http.StatusOK {
		t.Fatalf("PATCH = %d, %d %s", first.Code, second.Code, second.Body.String())
	}
	if got := second.Header().Get("Idempotent-Replayed"); got != "true" {
		t.Fatalf("Idempotent-Replayed = %q, want true", got)
	}
	if second.Body.String() != first.Body.String() {
		t.Fatalf("replayed body = %s, want %s", second.Body.String(), first.Body.String())
	}
	wantLockRow(t, "replay", decodeLockSettings(t, second), true)
}

// TestNamespaceLockSettingsRefusesAWrite sends a namespace PATCH that names
// the lock row. Each body answers 400 settings.key-unknown, writes one failure
// entry and leaves the revision.
func TestNamespaceLockSettingsRefusesAWrite(t *testing.T) {
	t.Parallel()
	p := newPorts(t)
	seedNamespace(t, p.st, "alpha")
	dustpan.SeedInstallationList(t, p.st, dustpan.OpenInstallationList)
	h := startLockServer(t, p, dustpan.WithIPAllowlists(true))
	for i, body := range []string{
		`{"ipAllowlist.enabled":false}`,
		`{"ipAllowlist.enabled":true}`,
		`{"ipAllowlist.enabled":null}`,
	} {
		w := patchNamespaceSettings(t, h, body, "lock-"+rand.Text(), `"0"`)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"settings.key-unknown"`) {
			t.Fatalf("PATCH %s = %d %s, want 400 settings.key-unknown", body, w.Code, w.Body.String())
		}
		if got := settingsFailures(t, p); got != i+1 {
			t.Fatalf("after PATCH %s: failure entries = %d, want %d", body, got, i+1)
		}
		doc := decodeLockSettings(t, getNamespaceSettings(t, h))
		if doc.doc.Revision != 0 {
			t.Fatalf("after PATCH %s: revision = %d, want 0", body, doc.doc.Revision)
		}
		wantLockRow(t, "GET", doc, true)
	}
}

// settingsFailures counts the failure entries of namespace:manage-settings in
// the namespace alpha.
func settingsFailures(t *testing.T, p ports) int {
	t.Helper()
	page, err := p.st.List(t.Context(), "alpha", audit.Page{Size: audit.DefaultPageSize, Before: 0})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for i := range page.Entries {
		e := &page.Entries[i]
		if e.Action == "namespace:manage-settings" && e.Outcome == audit.OutcomeFailure {
			n++
		}
	}
	return n
}

// lockRow is the part of the lock row that a namespace may see.
type lockRow struct {
	Key           string `json:"key"`
	Value         any    `json:"value"`
	Source        string `json:"source"`
	Locked        bool   `json:"locked"`
	LockedBy      string `json:"lockedBy"`
	Shadowed      bool   `json:"shadowed"`
	DatabaseValue any    `json:"databaseValue"`
	DatabaseLayer bool   `json:"databaseLayer"`
}

func wantLockRow(t *testing.T, label string, doc lockSettings, want any) {
	t.Helper()
	item := itemOf(t, doc.doc, "ipAllowlist.enabled")
	if !item.Locked || item.Source != "static" || item.Value != want || item.DatabaseLayer {
		t.Fatalf("%s lock = %+v, want static %v", label, item, want)
	}
	i := slices.IndexFunc(doc.rows, func(r lockRow) bool { return r.Key == "ipAllowlist.enabled" })
	row := doc.rows[i]
	if row.Shadowed || row.DatabaseValue != nil || row.LockedBy != "static" {
		t.Fatalf("%s lock row = %+v, want no database value, not shadowed, locked by static", label, row)
	}
}

const lockSettingsPath = "/api/dustpan/v1/namespaces/alpha/settings"

func getNamespaceSettings(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, lockSettingsPath, http.NoBody)
	r.Header.Set("Authorization", "Bearer "+adminToken)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("GET settings = %d %s", w.Code, w.Body.String())
	}
	return w
}

func patchNamespaceSettings(t *testing.T, h http.Handler, body, key, etag string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPatch, lockSettingsPath, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+adminToken)
	r.Header.Set("Content-Type", "application/merge-patch+json")
	r.Header.Set("Idempotency-Key", key)
	r.Header.Set("If-Match", etag)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// lockSettings is a namespace answer, decoded twice: as the shared document
// and as the rows with the fields of the lock row.
type lockSettings struct {
	doc  settingsDocument
	rows []lockRow
}

func decodeLockSettings(t *testing.T, w *httptest.ResponseRecorder) lockSettings {
	t.Helper()
	if strings.Contains(w.Body.String(), "ipAllowlist.installation") || strings.Contains(w.Body.String(), "0.0.0.0/0") {
		t.Fatal("namespace settings exposed the installation list")
	}
	var out lockSettings
	if err := json.Unmarshal(w.Body.Bytes(), &out.doc); err != nil {
		t.Fatal(err)
	}
	var rows struct {
		Settings []lockRow `json:"settings"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	out.rows = rows.Settings
	return out
}

func TestInheritedLockRevision(t *testing.T) {
	t.Parallel()
	t.Run("sqlite", func(t *testing.T) {
		t.Parallel()
		checkInheritedLockRevision(t, "sqlite:"+sqlitetest.Path(t))
	})
	t.Run("postgres", func(t *testing.T) {
		t.Parallel()
		base := os.Getenv(postgresURLEnv)
		if base == "" {
			t.Skipf("set %s to run PostgreSQL", postgresURLEnv)
		}
		checkInheritedLockRevision(t, isolatedPostgresURL(t, base))
	})
}

func checkInheritedLockRevision(t *testing.T, database string) {
	t.Helper()
	st := openAdoptedStore(t, database)
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	enableInstallationList(t, st.SettingStore(), dustpan.OpenInstallationList)
	start := func(opts ...dustpan.Option) http.Handler {
		t.Helper()
		base := append(builtinServerOptions(t), dustpan.WithBuiltinStore(st),
			dustpan.WithSettings(st.SettingStore(), settingtest.Declarations(), nil))
		srv, err := dustpan.NewServer(append(base, opts...)...)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := srv.Close(); err != nil {
				t.Errorf("close server: %v", err)
			}
		})
		return startedHandler(t, srv)
	}
	h := start()
	createLockNamespace(t, h, "alpha")
	old := lockRevisionTag(t, h, 0)
	off, on := dustpan.WithIPAllowlists(false), dustpan.WithIPAllowlists(true)
	for i, opts := range [][]dustpan.Option{{off}, {on}, {off}, nil, {off}} {
		h = start(opts...)
		rev := int64(i + 1)
		tag := lockRevisionTag(t, h, rev)
		refused := patchNamespaceSettings(t, h, `{"test.nsLimit":8}`, "lock-"+rand.Text(), old)
		if refused.Code != http.StatusPreconditionFailed {
			t.Fatalf("stale PATCH = %d %s", refused.Code, refused.Body.String())
		}
		lockRevisionTag(t, h, rev)
		lockRevisionTag(t, start(opts...), rev)
		old = tag
	}
}

func lockRevisionTag(t *testing.T, h http.Handler, rev int64) string {
	t.Helper()
	w := getNamespaceSettings(t, h)
	tag := w.Header().Get("ETag")
	doc := decodeLockSettings(t, w).doc
	if tag != strconv.Quote(strconv.FormatInt(rev, 10)) || doc.Revision != rev {
		t.Fatalf("ETag = %s, revision = %d, want %d", tag, doc.Revision, rev)
	}
	if got := itemOf(t, doc, settingtest.KeyNSLimit).Value; got != float64(5) {
		t.Fatalf("namespace limit = %v, want 5", got)
	}
	return tag
}
