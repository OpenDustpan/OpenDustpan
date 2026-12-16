//go:build e2e

package e2e_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/internal/registry/pgpfixture"
)

func moveVersion(t *testing.T, api registryAPI, release, action string) {
	t.Helper()
	got := api.call(t.Context(), t, http.MethodPost, "/releases/"+release+"/"+action, `{"reason":"bad release"}`)
	if got.Status != http.StatusNoContent {
		t.Fatalf("%s = %d %s", action, got.Status, got.Body)
	}
}

func checkReleaseRead(t *testing.T, api registryAPI, path, state string) {
	t.Helper()
	got := api.call(t.Context(), t, http.MethodGet, "/releases"+path, "")
	if got.Status != http.StatusOK || !strings.Contains(got.Body, `"state":"`+state+`"`) {
		t.Fatalf("read %q, want %s, got %d %s", path, state, got.Status, got.Body)
	}
}

func checkPluginLifecycle(t *testing.T, api registryAPI, p pluginSet) {
	t.Helper()
	release := "plugin/" + pluginName + "/" + p.version
	moveVersion(t, api, release, "yank")
	downloadPlugin(t.Context(), t, api, p)
	moveVersion(t, api, release, "revoke")
	got := api.call(t.Context(), t, http.MethodGet, "/plugins/"+p.archiveName, "")
	if got.Status != http.StatusConflict || !strings.Contains(got.Body, "registry.version-revoked") {
		t.Fatalf("revoked plugin = %d", got.Status)
	}
}

// Exercise the signed URL issued before the yank. An old index or a cached
// version document must never let a client bypass a later revocation.
func checkProviderLifecycle(t *testing.T, api registryAPI, base string, p registryProvider, document string) {
	t.Helper()
	var doc struct {
		Archives map[string]struct {
			URL string `json:"url"`
		} `json:"archives"`
	}
	if err := json.Unmarshal([]byte(document), &doc); err != nil {
		t.Fatal(err)
	}
	archive, err := url.Parse(doc.Archives["linux_amd64"].URL)
	if err != nil || archive.Path == "" {
		t.Fatal("missing archive URL")
	}
	release := "provider/" + p.name + "/" + p.version
	moveVersion(t, api, release, "deprecate")
	checkReleaseRead(t, api, "", "deprecated")
	moveVersion(t, api, release, "yank")
	checkReleaseRead(t, api, "/"+release, "retracted")
	ctx := t.Context()
	if index := mirrorGet(ctx, t, api.env, base+"/index.json"); index.Status != http.StatusNotFound {
		t.Fatalf("index after yank = %d", index.Status)
	}
	got := mirrorGet(ctx, t, api.env, archive.RequestURI())
	if got.Status != http.StatusOK ||
		got.Body != string(p.archive) {
		t.Fatalf("yanked provider = %d", got.Status)
	}
	moveVersion(t, api, release, "revoke")
	checkReleaseRead(t, api, "?include=true", "revoked")
	got = mirrorGet(ctx, t, api.env, archive.RequestURI())
	if got.Status != http.StatusConflict ||
		!strings.Contains(got.Body, "registry.version-revoked") {
		t.Fatalf("revoked provider = %d", got.Status)
	}
}

// TestRegistryProviderLifecycle uses a real TLS server and an authenticated
// mirror request. The archive is the linux_amd64 fixture on every host.
func TestRegistryProviderLifecycle(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	// The mirror checks the public host which the harness configures for
	// OpenTofu. This test drives that protocol directly without a binary.
	protocol := e2e.NoCLI()
	protocol.Tool = e2e.ToolTofu
	env := e2e.NewEnvOverTLS(ctx, t, protocol, e2e.StoreSQLite)
	api := pluginAPI(env)
	signer := pgpfixture.NewSigner(t)
	api.addKey(ctx, t, signer)
	good := buildProvider(t, signer, "1.0.0")
	if resp := api.publish(ctx, t, good, good.asBuilt()); resp.Status != http.StatusOK {
		t.Fatalf("publish = %d %s", resp.Status, resp.Body)
	}
	base := "/v1/mirror/" + env.Host() + "/" + e2e.Namespace + "/" + providerName
	doc := mirrorGet(ctx, t, env, base+"/"+good.version+".json")
	if doc.Status != http.StatusOK {
		t.Fatalf("mirror version = %d %s", doc.Status, doc.Body)
	}
	checkProviderLifecycle(t, api, base, good, doc.Body)
	e2e.CheckRegistryLifecycleCoverage(t, env.Recorder.Entries())
}
