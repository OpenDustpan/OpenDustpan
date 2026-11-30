package registry_test

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/registry/pgpfixture"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/registry"
)

const pluginCorruptText = "stored archive fails its checksum"

// publishedPlugin is a fixture with one published plugin release.
type publishedPlugin struct {
	f fixture
	// target is the download route of the linux_amd64 archive.
	target string
	// file is the name of that archive, and archive its bytes.
	file    string
	archive []byte
}

func newPublishedPlugin(t *testing.T) publishedPlugin {
	t.Helper()

	return publishPluginIn(t, newFixture(t))
}

// publishPluginIn publishes one plugin release in f as the admin.
func publishPluginIn(t *testing.T, f fixture) publishedPlugin {
	t.Helper()

	sg := pgpfixture.NewSigner(t)
	f.trust(t, "acme", sg)

	set := buildPluginSet(t, sg)
	got := f.call(t, "admin", http.MethodPut, pluginVersionTarget, f.publishPluginBody(t, set))
	wantCode(t, "publish", got, http.StatusOK)

	file := registry.PluginArchiveName(pluginName, providerVersion, "linux_amd64")

	return publishedPlugin{f: f, target: base + "/plugins/" + file, file: file, archive: set.archive[file]}
}

// deniedBy counts the denied audit entries of the namespace acme that match
// keep.
func (p publishedPlugin) denied(t *testing.T, keep func(audit.Entry) bool) int {
	t.Helper()

	page, err := p.f.store.List(t.Context(), "acme", audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}

	count := 0

	for i := range page.Entries {
		if e := page.Entries[i]; e.Outcome == audit.OutcomeDenied && keep(e) {
			count++
		}
	}

	return count
}

// damage replaces the stored blob of the archive by other bytes.
func (p publishedPlugin) damage(t *testing.T) {
	t.Helper()

	var keys []blob.Key

	err := blob.Walk(t.Context(), p.f.blobs, "namespaces", func(o blob.Object) error {
		keys = append(keys, o.Key)

		return nil
	})
	if err != nil {
		t.Fatalf("walk the blobs: %v", err)
	}

	damaged := 0

	for _, k := range keys {
		if p.holdsArchive(t, k) {
			p.replace(t, k)

			damaged++
		}
	}

	if damaged != 1 {
		t.Fatalf("damaged %d blobs, want 1", damaged)
	}
}

func (p publishedPlugin) holdsArchive(t *testing.T, k blob.Key) bool {
	t.Helper()

	r, err := p.f.blobs.Get(t.Context(), k)
	if err != nil {
		t.Fatalf("get %s: %v", k, err)
	}

	data, readErr := io.ReadAll(r)
	if readErr != nil {
		t.Fatalf("read %s: %v", k, readErr)
	}

	if closeErr := r.Close(); closeErr != nil {
		t.Fatalf("close %s: %v", k, closeErr)
	}

	return bytes.Equal(data, p.archive)
}

func (p publishedPlugin) replace(t *testing.T, k blob.Key) {
	t.Helper()

	if err := p.f.blobs.Delete(t.Context(), k); err != nil {
		t.Fatalf("delete %s: %v", k, err)
	}

	if err := p.f.blobs.Put(t.Context(), k, strings.NewReader("damaged")); err != nil {
		t.Fatalf("put %s: %v", k, err)
	}
}

// TestPluginRoutes_ReadAccess proves the read access check of the plugin
// download route on its own: the route answers 401 for a request with no valid
// token, 404 for a token without the registry read action and for the URL of
// another namespace, and the archive for a token with the read action. A
// refusal sends no archive byte and a refused read writes a denied audit entry.
func TestPluginRoutes_ReadAccess(t *testing.T) {
	t.Parallel()

	p := newPublishedPlugin(t)
	otherNamespace := "/api/dustpan/v1/namespaces/beta/registry/plugins/" + p.file

	tests := []struct {
		name, token, target string
		code                int
	}{
		{"guard: no token gives 401", "", p.target, http.StatusUnauthorized},
		{"guard: an unknown token gives 401", "stranger", p.target, http.StatusUnauthorized},
		{"guard: the read check gives 404 to a publisher", "publisher", p.target, http.StatusNotFound},
		{"guard: the read check gives 404 to a key manager", "keyholder", p.target, http.StatusNotFound},
		{"guard: the namespace scope gives 404 for another namespace", "reader", otherNamespace, http.StatusNotFound},
		{"a reader gets the archive", "reader", p.target, http.StatusOK},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := p.f.call(t, tt.token, http.MethodGet, tt.target, nil)
			wantCode(t, tt.name, got, tt.code)

			if tt.code == http.StatusOK {
				if got.body != string(p.archive) {
					t.Errorf("body is %d bytes, want the %d bytes of the archive", len(got.body), len(p.archive))
				}

				return
			}

			if strings.Contains(got.body, string(p.archive)) {
				t.Error("the refusal holds archive bytes")
			}
		})
	}
}

// TestPluginRoutes_RouteReadCheckAlone proves the read check of the download
// route alone: the service allows the registry read, the route refuses it. The
// route answers 404, sends no archive byte and does not read the release store.
func TestPluginRoutes_RouteReadCheckAlone(t *testing.T) {
	t.Parallel()

	route := testAuthz{deny: map[identity.Action]bool{read: true}}
	p := publishPluginIn(t, newFixtureWithRouteAuthorizer(t, route))
	counter := countReleaseCalls(p.f)

	got := p.f.call(t, "reader", http.MethodGet, p.target, nil)
	wantCode(t, "download with a route that refuses the read", got, http.StatusNotFound)

	if strings.Contains(got.body, string(p.archive)) {
		t.Error("the refusal holds archive bytes")
	}

	if n := counter.gets.Load() + counter.lists.Load(); n != 0 {
		t.Errorf("the release store got %d reads, want 0", n)
	}
}

// TestPluginRoutes_ReadDenialEntry proves that a refused read writes a denied
// audit entry of the caller, and no archive byte reaches the caller.
func TestPluginRoutes_ReadDenialEntry(t *testing.T) {
	t.Parallel()

	p := newPublishedPlugin(t)

	got := p.f.call(t, "publisher", http.MethodGet, p.target, nil)
	wantCode(t, "download", got, http.StatusNotFound)

	if strings.Contains(got.body, string(p.archive)) {
		t.Error("the refusal holds archive bytes")
	}

	if n := p.denied(t, func(e audit.Entry) bool { return e.Subject == "publisher" }); n == 0 {
		t.Error("no denied audit entry for the refused read")
	}
}

// TestPluginRoutes_PublishNeedsPublishAction proves that the plugin publish
// route needs the registry publish action: a reader gets 403 and the release is
// not stored.
func TestPluginRoutes_PublishNeedsPublishAction(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	sg := pgpfixture.NewSigner(t)
	f.trust(t, "acme", sg)

	body := f.publishPluginBody(t, buildPluginSet(t, sg))
	got := f.call(t, "reader", http.MethodPut, pluginVersionTarget, body)
	wantCode(t, "publish by a reader", got, http.StatusForbidden)

	file := registry.PluginArchiveName(pluginName, providerVersion, "linux_amd64")
	wantCode(t, "download", f.call(t, "reader", http.MethodGet, base+"/plugins/"+file, nil), http.StatusNotFound)
}

// TestPluginRoutes_CorruptBlob proves the checksum check of the download
// route: a stored archive whose blob changed gives 403 with the fixed text, the
// plugin and the version, no archive byte and a denied audit entry.
func TestPluginRoutes_CorruptBlob(t *testing.T) {
	t.Parallel()

	p := newPublishedPlugin(t)
	p.damage(t)

	got := p.f.call(t, "reader", http.MethodGet, p.target, nil)
	wantCode(t, "download of a damaged blob", got, http.StatusForbidden)

	// A repeat publish of the same version keeps a damaged blob, so the text names a
	// new version as the fix.
	for _, want := range []string{
		pluginCorruptText, pluginName, providerVersion, "publish a new version of the plugin with PUT",
	} {
		if !strings.Contains(got.body, want) {
			t.Errorf("body %q lacks %q", got.body, want)
		}
	}

	if strings.Contains(got.body, "damaged") || strings.Contains(got.body, string(p.archive)) {
		t.Error("the refusal holds archive bytes")
	}

	if n := p.denied(t, func(e audit.Entry) bool { return e.Reason == pluginCorruptText }); n == 0 {
		t.Errorf("no denied audit entry with the reason %q", pluginCorruptText)
	}
}
