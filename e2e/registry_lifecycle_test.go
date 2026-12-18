//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"runtime"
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

// refuseProviderYank requires that a yank of the provider release answers
// 422 with the code registry.yank-unsupported.
func refuseProviderYank(t *testing.T, api registryAPI, release string) {
	t.Helper()
	got := api.call(t.Context(), t, http.MethodPost, "/releases/"+release+"/yank", `{"reason":"bad release"}`)
	if got.Status != http.StatusUnprocessableEntity || !strings.Contains(got.Body, "registry.yank-unsupported") {
		t.Fatalf("yank of a provider = %d %s, want 422 registry.yank-unsupported", got.Status, got.Body)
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

// Exercise the signed URL issued before the revoke. An old index or a cached
// version document must never let a client bypass a later revocation. A
// provider has no yank: the route refuses it and the version keeps its state.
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
	refuseProviderYank(t, api, release)
	checkReleaseRead(t, api, "/"+release, "deprecated")
	ctx := t.Context()
	if index := mirrorGet(ctx, t, api.env, base+"/index.json"); index.Status != http.StatusOK {
		t.Fatalf("index after the refused yank = %d", index.Status)
	}
	got := mirrorGet(ctx, t, api.env, archive.RequestURI())
	if got.Status != http.StatusOK ||
		got.Body != string(p.archive) {
		t.Fatalf("deprecated provider = %d", got.Status)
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
	// A plugin keeps the yank, so the yank route has a successful request.
	plugin := buildPlugin(t, signer, "1.0.0", "linux_amd64")
	if resp := api.publishPlugin(ctx, t, plugin, plugin.files()); resp.Status != http.StatusOK {
		t.Fatalf("publish plugin = %d %s", resp.Status, resp.Body)
	}
	checkPluginLifecycle(t, api, plugin)
	e2e.CheckRegistryLifecycleCoverage(t, env.Recorder.Entries())
}

// TestRegistryLifecycleTofu proves the life cycle of a provider with the real
// OpenTofu CLI: tofu init of a deprecated version installs it and prints the
// warning of the version list; a yank of the provider is refused, so the pin
// still installs; after a revoke, tofu init of the pin fails.
func TestRegistryLifecycleTofu(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" {
		t.Skipf("the OpenTofu suite needs Linux, not %s", runtime.GOOS)
	}

	tool := e2e.OpenTofu()
	fetcher := sharedFetcher(t)

	for _, label := range tool.Versions() {
		t.Run(label, func(t *testing.T) {
			t.Parallel()

			installCtx, cancel := context.WithTimeout(t.Context(), installLimit)
			defer cancel()

			cli, err := fetcher.Install(installCtx, tool, label)
			if err != nil {
				t.Fatalf("install %s %s: %v", tool.Name, label, err)
			}

			runTofuLifecycle(t, cli)
		})
	}
}

// runTofuLifecycle runs the steps of TestRegistryLifecycleTofu with cli.
func runTofuLifecycle(t *testing.T, cli e2e.Install) {
	t.Helper()

	ctx := t.Context()
	env := e2e.NewEnv(ctx, t, cli, e2e.StoreSQLite)
	api := pluginAPI(env)
	signer := pgpfixture.NewSigner(t)
	api.addKey(ctx, t, signer)

	good := buildProvider(t, signer, "1.0.0")
	if resp := api.publish(ctx, t, good, good.asBuilt()); resp.Status != http.StatusOK {
		t.Fatalf("publish = %d %s", resp.Status, resp.Body)
	}

	release := "provider/" + good.name + "/" + good.version
	project := func(name string) string {
		return env.WriteRegistryProject(
			t,
			name,
			fmt.Sprintf(registryConfig, env.RegistryAddress(providerName), good.version),
		)
	}

	moveVersion(t, api, release, "deprecate")
	env.StepIn(ctx, t, project("project-deprecated"), step("registry init of a deprecated version",
		outputContains("Version 1.0.0 is deprecated."), "init", "-input=false", "-no-color"))

	refuseProviderYank(t, api, release)
	env.StepIn(ctx, t, project("project-after-yank"), step("registry init after a refused yank",
		outputContains("Installed"), "init", "-input=false", "-no-color"))

	moveVersion(t, api, release, "revoke")
	env.StepIn(ctx, t, project("project-revoked"), failStep("registry init of a revoked version",
		outputContains("Failed to query available provider packages"), "init", "-input=false", "-no-color"))
}

// TestRegistryProviderFileFlag drives the provider protocol without a binary,
// over TLS, as TestRegistryProviderLifecycle does. A download of a damaged
// archive fails its integrity check. The server then leaves the version out
// of the provider and mirror indexes, refuses its download document and its
// mirror version document, refuses the intact files of the version, and shows
// the reason and the digest in the management document. The other version
// stays served.
func TestRegistryProviderFileFlag(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	protocol := e2e.NoCLI()
	protocol.Tool = e2e.ToolTofu
	env := e2e.NewEnvOverTLS(ctx, t, protocol, e2e.StoreSQLite)
	api := pluginAPI(env)
	signer := pgpfixture.NewSigner(t)
	api.addKey(ctx, t, signer)
	damaged, healthy := buildProvider(t, signer, "1.0.0"), buildProvider(t, signer, "2.0.0")
	for _, p := range []registryProvider{damaged, healthy} {
		if resp := api.publish(ctx, t, p, p.asBuilt()); resp.Status != http.StatusOK {
			t.Fatalf("publish %s = %d %s", p.version, resp.Status, resp.Body)
		}
	}
	mirror := "/v1/mirror/" + env.Host() + "/" + e2e.Namespace + "/" + providerName
	providers := "/v1/providers/" + e2e.Namespace + "/" + providerName
	download := providers + "/" + damaged.version + "/download/linux/amd64"
	files := downloadURLs(ctx, t, env, download)
	env.CorruptRegistryBlob(ctx, t, damaged.archiveSHA(), []byte("damaged"))
	if got := mirrorGet(ctx, t, env, files.archive.RequestURI()); got.Status == http.StatusOK {
		t.Fatalf("damaged archive = %d", got.Status)
	}
	// The checksums file is intact, and the server refuses it too.
	if got := mirrorGet(ctx, t, env, files.sums.RequestURI()); got.Status != http.StatusNotFound {
		t.Fatalf("intact checksums file of a flagged version = %d %s, want 404", got.Status, got.Body)
	}
	requireFlaggedProtocol(ctx, t, env, flaggedProtocol{
		refused: []string{download, mirror + "/" + damaged.version + ".json"},
		lists:   []string{providers + "/versions", mirror + "/index.json"},
		flagged: damaged.version,
		healthy: healthy.version,
	})
	got := api.call(ctx, t, http.MethodGet, "/providers/"+providerName+"/versions/"+damaged.version, "")
	if got.Status != http.StatusOK || !strings.Contains(got.Body, `"notServedReason":"file_corrupt"`) ||
		!strings.Contains(got.Body, `"corruptFiles":["`+damaged.archiveSHA()+`"]`) {
		t.Fatalf("management document = %d %s", got.Status, got.Body)
	}
}

// downloadURLs reads the download document at path and returns the URLs of
// the archive and of the checksums file.
func downloadURLs(ctx context.Context, t *testing.T, env *e2e.Env, path string) fileURLs {
	t.Helper()
	doc := mirrorGet(ctx, t, env, path)
	if doc.Status != http.StatusOK {
		t.Fatalf("download document = %d %s", doc.Status, doc.Body)
	}
	// The protocol fixes the snake_case field names, so the step reads them
	// as map keys.
	var fields map[string]any
	if err := json.Unmarshal([]byte(doc.Body), &fields); err != nil {
		t.Fatal(err)
	}
	return fileURLs{archive: fieldURL(t, fields, "download_url"), sums: fieldURL(t, fields, "shasums_url")}
}

// fieldURL parses the string field name of fields as a URL.
func fieldURL(t *testing.T, fields map[string]any, name string) *url.URL {
	t.Helper()
	text, ok := fields[name].(string)
	if !ok || text == "" {
		t.Fatalf("download document has no %s: %v", name, fields)
	}
	u, err := url.Parse(text)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// fileURLs are the file URLs of a download document.
type fileURLs struct {
	archive, sums *url.URL
}

// flaggedProtocol names the protocol paths of a flagged version.
type flaggedProtocol struct {
	// refused are the documents of the flagged version.
	refused []string
	// lists are the version lists.
	lists []string
	// flagged and healthy are the flagged version and a served version.
	flagged, healthy string
}

// requireFlaggedProtocol checks that each document of p.refused answers 404
// with no file URL, and that each version list of p.lists names p.healthy and
// not p.flagged.
func requireFlaggedProtocol(ctx context.Context, t *testing.T, env *e2e.Env, p flaggedProtocol) {
	t.Helper()
	for _, path := range p.refused {
		got := mirrorGet(ctx, t, env, path)
		if got.Status != http.StatusNotFound || strings.Contains(got.Body, "/files/") {
			t.Fatalf("%s of a flagged version = %d %s, want 404", path, got.Status, got.Body)
		}
	}
	for _, path := range p.lists {
		got := mirrorGet(ctx, t, env, path)
		if got.Status != http.StatusOK || strings.Contains(got.Body, `"`+p.flagged+`"`) ||
			!strings.Contains(got.Body, `"`+p.healthy+`"`) {
			t.Fatalf("%s = %d %s, want only %s", path, got.Status, got.Body, p.healthy)
		}
	}
}
