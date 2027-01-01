//go:build e2e

package e2e_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/internal/registry/pgpfixture"
	"opendustpan.org/opendustpan/pkg/registry"
)

// pluginURLLife is longer than a signed plugin URL works: 300 seconds and 60
// seconds for the clocks of two servers.
const pluginURLLife = 361 * time.Second

// signedPluginPath returns the path of the signed download of p, from the
// answer of the registry lookup.
func signedPluginPath(t *testing.T, status int, body string, p pluginSet) string {
	t.Helper()

	var doc struct {
		PluginDownloadURL string `json:"pluginDownloadURL"`
	}

	if err := json.Unmarshal([]byte(body), &doc); err != nil || status != http.StatusOK {
		t.Fatalf("the lookup of version %s = %d: %v: %s", p.version, status, err, body)
	}

	u, err := url.Parse(doc.PluginDownloadURL)
	if err != nil || !strings.Contains(u.Path, "/plugin-downloads/") {
		t.Fatalf("the lookup of version %s gives no signed URL: %v", p.version, err)
	}

	return u.Path + "/" + p.archiveName
}

// pluginLookupPath is the lookup that the Pulumi CLI sends for version.
func pluginLookupPath(version string) string {
	return "/api/registry/packages/private/" + e2e.Namespace + "/" + pluginName + "/versions/" + version
}

// TestPulumiPluginSignedURLEnds proves each end of a signed plugin URL with
// a request that carries no credential, as the Pulumi CLI sends it: the
// expiry, a revoke of the version and a retirement of the session key version.
// A new session key version alone ends no URL.
func TestPulumiPluginSignedURLEnds(t *testing.T) {
	t.Parallel()

	env := e2e.NewEnvWithSignIn(t.Context(), t, e2e.NoCLI(), e2e.StoreSQLite)
	if !env.SharesClock() {
		t.Skip("the expiry step moves the clock of the in-process server")
	}

	api := pluginAPI(env)
	signer := pgpfixture.NewSigner(t)
	api.addKey(t.Context(), t, signer)

	p := buildPlugin(t, signer, "1.0.0", "linux_amd64")
	if resp := api.publishPlugin(t.Context(), t, p, p.files()); resp.Status != http.StatusOK {
		t.Fatalf("publish = %d %s", resp.Status, resp.Body)
	}

	issue := func() string {
		resp, err := env.APIStatusHeaders(t.Context(), http.MethodGet, pluginLookupPath(p.version), "")
		if err != nil {
			t.Fatalf("lookup: %v", err)
		}

		return signedPluginPath(t, resp.Status, resp.Body, p)
	}

	want := func(when, path string, status int, holds string) {
		t.Helper()

		got, body, err := env.ServerAPIStatusBare(t.Context(), http.MethodGet, path)
		if err != nil || got != status || !strings.Contains(body, holds) {
			t.Fatalf("the download %s = %d, %v, want %d with %q", when, got, err, status, holds)
		}
	}

	rotate := func(body string) {
		t.Helper()

		status, answer, err := env.ServerAPIStatus(t.Context(), http.MethodPost, sessionKeysPath+"/rotate", body)
		if err != nil || status != http.StatusOK {
			t.Fatalf("rotate = %d %s, %v", status, answer, err)
		}
	}

	const invalid = "registry.signature-invalid"

	expired := issue()
	want("of a new URL", expired, http.StatusOK, string(p.archive))
	env.Clock(t).Advance(pluginURLLife)
	want("of an expired URL", expired, http.StatusForbidden, invalid)

	kept := issue()

	rotate(`{"reason":"a new version"}`)
	want("after a new session key version", kept, http.StatusOK, string(p.archive))
	rotate(`{"reason":"a lost copy","retireAll":true}`)
	want("after the retirement of its version", kept, http.StatusForbidden, invalid)
	env.Clock(t).Advance(time.Millisecond)

	revoked := issue()

	want("before the revoke", revoked, http.StatusOK, string(p.archive))
	moveVersion(t, api, "plugin/"+pluginName+"/"+p.version, "revoke")
	want("after the revoke", revoked, http.StatusConflict, "registry.version-revoked")
}

// TestPulumiPluginSignedURLEndsAtRestore proves with the real binary that a URL
// from before a restore does not work after it. The version itself is in the
// backup, so a new URL works.
func TestPulumiPluginSignedURLEndsAtRestore(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" {
		t.Skipf("the restore step needs Linux, not %s", runtime.GOOS)
	}

	t.Cleanup(http.DefaultClient.CloseIdleConnections)

	bin := e2e.BuildBinaryWithVersion(t.Context(), t, t.TempDir(), "")
	server := startProduction(t, bin, t.TempDir(), filepath.Join(t.TempDir(), "backups"))

	defer server.stop(t)

	p := publishProductionPlugin(t, server)

	status, body := pluginRequest(t, server, pluginLookupPath(p.version), "token "+serveToken)
	before := signedPluginPath(t, status, body, p)

	if status, _ = pluginRequest(t, server, before, ""); status != http.StatusOK {
		t.Fatalf("the download before the restore = %d, want 200", status)
	}

	ring := keyIDs(readRing(t, server.url))

	out, err := runBinary(t, bin, "backup", "--server", server.url)
	if err != nil {
		t.Fatalf("opendustpan backup: %v\n%s", err, out)
	}

	waitProductionRestoreSucceeded(t, server, startRestore(t, server, backupIDOf(t, out)))
	waitNewRing(t, server.url, ring)

	status, body = pluginRequest(t, server, before, "")
	if status != http.StatusForbidden || !strings.Contains(body, "registry.signature-invalid") {
		t.Fatalf("the download of the old URL after the restore = %d, want 403 registry.signature-invalid", status)
	}

	status, body = pluginRequest(t, server, pluginLookupPath(p.version), "token "+serveToken)
	if status, _ = pluginRequest(t, server, signedPluginPath(t, status, body, p), ""); status != http.StatusOK {
		t.Fatalf("the download of a new URL after the restore = %d, want 200", status)
	}
}

// publishProductionPlugin makes the namespace, its signing key and version
// 1.0.0 of the plugin on server.
func publishProductionPlugin(t *testing.T, server *productionServer) pluginSet {
	t.Helper()

	base := "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/registry"

	send := func(method, path, contentType, body string, want int) string {
		t.Helper()

		status, answer := callRegistry(t, server, registryCall{
			method: method, path: path, contentType: contentType, body: body,
		})
		if status != want {
			t.Fatalf("%s %s = %d %s, want %d", method, path, status, answer, want)
		}

		return answer
	}

	document := func(v any) string {
		t.Helper()

		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}

		return string(raw)
	}

	signer := pgpfixture.NewSigner(t)
	p := buildPlugin(t, signer, "1.0.0", "linux_amd64")

	send(http.MethodPost, "/api/server/namespaces", "application/json",
		document(map[string]string{"name": e2e.Namespace}), http.StatusCreated)
	send(http.MethodPost, base+"/keys", "application/json",
		document(map[string]string{"armoredPublicKey": string(signer.Key.Armored)}), http.StatusCreated)

	files := make([]map[string]string, 0, len(p.files()))

	for name, data := range p.files() {
		var staged struct {
			Upload string `json:"upload"`
		}

		answer := send(http.MethodPost, base+"/uploads", "application/octet-stream", string(data), http.StatusCreated)
		if err := json.Unmarshal([]byte(answer), &staged); err != nil {
			t.Fatalf("the upload answer: %v", err)
		}

		var role string

		switch name {
		case registry.PluginSumsName(pluginName, p.version):
			role = "sums"
		case registry.PluginSignatureName(pluginName, p.version):
			role = "signature"
		default:
			role = "archive"
		}

		files = append(files, map[string]string{"role": role, "name": name, "upload": staged.Upload})
	}

	send(http.MethodPut, base+"/plugins/"+pluginName+"/versions/"+p.version, "application/json",
		document(map[string]any{"files": files}), http.StatusOK)

	return p
}

// pluginRequest sends a GET to server with the Authorization value
// authorization, or with no credential when it is empty.
func pluginRequest(t *testing.T, server *productionServer, path, authorization string) (int, string) {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.url+path, http.NoBody)
	if err != nil {
		t.Fatalf("request: %v", err)
	}

	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}

	raw, readErr := io.ReadAll(resp.Body)

	if closeErr := resp.Body.Close(); closeErr != nil || readErr != nil {
		t.Fatalf("read the answer: %v, %v", readErr, closeErr)
	}

	return resp.StatusCode, string(raw)
}
