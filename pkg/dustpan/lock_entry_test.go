package dustpan_test

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/namespace"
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
	createLockNamespace(t, plain)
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
	createLockNamespace(t, h)
	wantLockStates(t, p, "gamma", "off")
}

func createLockNamespace(t *testing.T, h http.Handler) {
	t.Helper()
	r := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"/api/server/namespaces",
		strings.NewReader(`{"name":"gamma"}`),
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
// The namespace learns only the switch, never the installation list.
func TestNamespaceLockSettings(t *testing.T) {
	t.Parallel()
	p := newPorts(t)
	seedNamespace(t, p.st, "alpha")
	dustpan.SeedInstallationList(t, p.st, "0.0.0.0/0,::/0")
	plain := namespaceLockSettings(t, startLockServer(t, p), http.MethodGet)
	for _, item := range plain.Settings {
		if item.Key == "ipAllowlist.enabled" {
			t.Fatal("unlocked switch in namespace settings")
		}
	}
	for _, on := range []bool{false, true} {
		h := startLockServer(t, p, dustpan.WithIPAllowlists(on))
		for _, method := range []string{http.MethodGet, http.MethodPatch} {
			doc := namespaceLockSettings(t, h, method)
			item := itemOf(t, doc, "ipAllowlist.enabled")
			if !item.Locked || item.Source != "static" || item.Value != on || item.DatabaseLayer {
				t.Fatalf("%s lock = %+v, want static %t", method, item, on)
			}
		}
	}
}

func namespaceLockSettings(t *testing.T, h http.Handler, method string) settingsDocument {
	t.Helper()
	const path = "/api/dustpan/v1/namespaces/alpha/settings"
	body := ""
	if method == http.MethodPatch {
		body = "{}"
	}
	r := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+adminToken)
	if method == http.MethodPatch {
		r.Header.Set("Content-Type", "application/merge-patch+json")
		r.Header.Set("Idempotency-Key", "lock-"+rand.Text())
		r.Header.Set("If-Match", `"0"`)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("%s settings = %d %s", method, w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "ipAllowlist.installation") || strings.Contains(w.Body.String(), "0.0.0.0/0") {
		t.Fatal("namespace settings exposed the installation list")
	}
	var doc settingsDocument
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}
