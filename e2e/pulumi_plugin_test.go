//go:build e2e

package e2e_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/internal/registry/pgpfixture"
	"opendustpan.org/opendustpan/pkg/registry"
)

const (
	pluginName = "payments"
	// pluginDocsPage is the page whose commands TestPulumiPluginDocsCommands runs.
	pluginDocsPage = "docs/registry/pulumi-plugins.md"
	// pluginRefusalText is the text of the 403 for a stored archive that fails its checksum.
	pluginRefusalText = "stored archive fails its checksum"
)

// pluginSet is a plugin release as a build tool writes it: the archive of one
// platform, the checksums file and the detached signature.
type pluginSet struct {
	version, platform string
	archiveName       string
	archive           []byte
	sums, signature   []byte
}

// pluginTarGz returns a gzip stream of a tar archive with one binary.
func pluginTarGz(t *testing.T, content string) []byte {
	t.Helper()

	var buf bytes.Buffer

	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	body := []byte(content)

	header := &tar.Header{Name: "pulumi-resource-" + pluginName, Mode: 0o755, Size: int64(len(body))}
	if err := tw.WriteHeader(header); err != nil {
		t.Fatalf("write the tar header: %v", err)
	}

	if _, err := tw.Write(body); err != nil {
		t.Fatalf("write the tar entry: %v", err)
	}

	if err := tw.Close(); err != nil {
		t.Fatalf("close the tar stream: %v", err)
	}

	if err := zw.Close(); err != nil {
		t.Fatalf("close the gzip stream: %v", err)
	}

	return buf.Bytes()
}

// buildPlugin makes the release of version for platform ("linux_amd64"),
// signed by sg. The pulumi CLI does not run the binary during an install.
func buildPlugin(t *testing.T, sg pgpfixture.Signer, version, platform string) pluginSet {
	t.Helper()

	p := pluginSet{
		version: version, platform: platform, archiveName: registry.PluginArchiveName(pluginName, version, platform),
		archive: pluginTarGz(t, "#!/bin/sh\nexit 0\n"), sums: nil, signature: nil,
	}

	sum := sha256.Sum256(p.archive)
	p.sums = []byte(hex.EncodeToString(sum[:]) + "  " + p.archiveName + "\n")
	p.signature = sg.Detach(t, p.sums)

	return p
}

func (p pluginSet) archiveSHA() string {
	sum := sha256.Sum256(p.archive)

	return hex.EncodeToString(sum[:])
}

// files returns the bytes of each file of the set by file name.
func (p pluginSet) files() map[string][]byte {
	return map[string][]byte{
		registry.PluginSumsName(pluginName, p.version):      p.sums,
		registry.PluginSignatureName(pluginName, p.version): p.signature,
		p.archiveName: p.archive,
	}
}

// publishPlugin stages the files of p and publishes them. up holds the bytes
// that the upload sends, by file name.
func (r registryAPI) publishPlugin(
	ctx context.Context, t *testing.T, p pluginSet, up map[string][]byte,
) e2e.APIResponse {
	t.Helper()

	roles := map[string]string{
		registry.PluginSumsName(pluginName, p.version):      "sums",
		registry.PluginSignatureName(pluginName, p.version): "signature",
		p.archiveName: "archive",
	}

	files := make([]map[string]string, 0, len(roles))
	for name, role := range roles {
		files = append(files, map[string]string{"role": role, "name": name, "upload": r.stage(ctx, t, up[name])})
	}

	body, err := json.Marshal(map[string]any{"files": files})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	return r.call(ctx, t, http.MethodPut, "/plugins/"+pluginName+"/versions/"+p.version, string(body))
}

// TestPulumiPlugin proves the private plugin registry on each store, with the
// environment of the real Pulumi CLI: a platform team registers its signing key
// and publishes one signed plugin version, and a download with a personal access
// token gets the archive. The Pulumi CLI install step is not here: see
// SPEC-FINDING.md. A bad signature stores no release. A stored archive whose
// blob fails its checksum gives 403 and no archive byte.
func TestPulumiPlugin(t *testing.T) {
	t.Parallel()

	tool := e2e.Pulumi()

	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skipf("the plugin suite needs Linux or macOS, not %s", runtime.GOOS)
	}

	fetcher := sharedFetcher(t)

	databases, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, label := range tool.Versions() {
		t.Run(label, func(t *testing.T) {
			t.Parallel()

			installCtx, cancel := context.WithTimeout(t.Context(), installLimit)
			defer cancel()

			cli, installErr := fetcher.Install(installCtx, tool, label)
			if installErr != nil {
				t.Fatalf("install %s %s: %v", tool.Name, label, installErr)
			}

			for _, db := range databases {
				t.Run(string(db), func(t *testing.T) {
					t.Parallel()
					runPulumiPluginOnStore(t, cli, db)
				})
			}
		})
	}
}

func pluginAPI(env *e2e.Env) registryAPI {
	return registryAPI{env: env, base: "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/registry"}
}

func runPulumiPluginOnStore(t *testing.T, cli e2e.Install, store e2e.Store) {
	t.Helper()

	if store == e2e.StorePostgres && e2e.PostgresURL() == "" {
		t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
	}

	ctx := t.Context()
	env := e2e.NewEnv(ctx, t, cli, store)
	api := pluginAPI(env)
	signer := pgpfixture.NewSigner(t)
	platform := runtime.GOOS + "_" + runtime.GOARCH

	api.addKey(ctx, t, signer)

	refusePluginBadSignature(ctx, t, api, platform)

	good := buildPlugin(t, signer, "1.0.0", platform)

	if resp := api.publishPlugin(ctx, t, good, good.files()); resp.Status != http.StatusOK ||
		!strings.Contains(resp.Body, signer.Key.Fingerprint) {
		t.Fatalf("publish = %d %s", resp.Status, resp.Body)
	}

	// A request with no credential gets 401 and no archive byte.
	target := api.base + "/plugins/" + good.archiveName

	status, body, err := env.ServerAPIStatusBare(ctx, http.MethodGet, target)
	if err != nil || status != http.StatusUnauthorized || strings.Contains(body, "pulumi-resource") {
		t.Fatalf("download with no token = %d %q, %v", status, body, err)
	}

	downloadPlugin(ctx, t, api, good)
	corruptPluginDownload(ctx, t, env, api, buildPlugin(t, signer, "1.1.0", platform))
}

// refusePluginBadSignature publishes a set that a key of the namespace did not
// sign, and proves that the server stores no release.
func refusePluginBadSignature(ctx context.Context, t *testing.T, api registryAPI, platform string) {
	t.Helper()

	stranger := pgpfixture.NewSigner(t)
	bad := buildPlugin(t, stranger, "0.9.0", platform)

	resp := api.publishPlugin(ctx, t, bad, bad.files())
	if resp.Status < http.StatusBadRequest || resp.Status >= http.StatusInternalServerError ||
		!strings.Contains(resp.Body, "registry.signature") {
		t.Fatalf("publish with an untrusted key = %d %s", resp.Status, resp.Body)
	}

	if got := api.call(ctx, t, http.MethodGet, "/plugins/"+bad.archiveName, ""); got.Status != http.StatusNotFound {
		t.Fatalf("download of a refused release = %d %s, want 404", got.Status, got.Body)
	}
}

// downloadPlugin downloads the archive of p with a personal access token and
// proves that the bytes are the bytes that the publish stored.
func downloadPlugin(ctx context.Context, t *testing.T, api registryAPI, p pluginSet) {
	t.Helper()

	resp := api.call(ctx, t, http.MethodGet, "/plugins/"+p.archiveName, "")
	if resp.Status != http.StatusOK || resp.Body != string(p.archive) {
		t.Fatalf("download of %s = %d, %d bytes, want 200 and %d bytes",
			p.archiveName, resp.Status, len(resp.Body), len(p.archive))
	}
}

// corruptPluginDownload publishes version 1.1.0, damages its stored blob and
// proves that the download gives 403 with no archive byte.
func corruptPluginDownload(ctx context.Context, t *testing.T, env *e2e.Env, api registryAPI, p pluginSet) {
	t.Helper()

	if resp := api.publishPlugin(ctx, t, p, p.files()); resp.Status != http.StatusOK {
		t.Fatalf("publish 1.1.0 = %d %s", resp.Status, resp.Body)
	}

	env.CorruptRegistryBlob(ctx, t, p.archiveSHA(), []byte("damaged"))

	resp := api.call(ctx, t, http.MethodGet, "/plugins/"+p.archiveName, "")
	if resp.Status != http.StatusForbidden || !strings.Contains(resp.Body, pluginRefusalText) ||
		!strings.Contains(resp.Body, pluginName) || !strings.Contains(resp.Body, p.version) ||
		strings.Contains(resp.Body, "damaged") {
		t.Fatalf("download of a damaged blob = %d %s", resp.Status, resp.Body)
	}
}

// pluginDocsBlock matches one sh code block of the docs page.
var pluginDocsBlock = regexp.MustCompile("(?s)```sh\n(.*?)```")

// TestPulumiPluginDocsCommands runs each command of the docs page against the
// test server: the four curl commands with the token and the upload tokens
// changed. The test server runs with the environment of the real CLI. A
// command that the test does not know fails the test.
func TestPulumiPluginDocsCommands(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skipf("the docs page names linux-amd64, not %s/%s", runtime.GOOS, runtime.GOARCH)
	}

	raw, err := os.ReadFile("../" + pluginDocsPage)
	if err != nil {
		t.Fatalf("read %s: %v", pluginDocsPage, err)
	}

	commands := make([]string, 0, 4)

	for _, m := range pluginDocsBlock.FindAllStringSubmatch(string(raw), -1) {
		commands = append(commands, strings.Join(strings.Fields(strings.ReplaceAll(m[1], "\\\n", " ")), " "))
	}

	if len(commands) != 4 {
		t.Fatalf("%s holds %d sh commands, want 4", pluginDocsPage, len(commands))
	}

	fetcher := sharedFetcher(t)
	tool := e2e.Pulumi()

	installCtx, cancel := context.WithTimeout(t.Context(), installLimit)
	t.Cleanup(cancel)

	cli, err := fetcher.Install(installCtx, tool, tool.Single())
	if err != nil {
		t.Fatalf("install %s: %v", tool.Name, err)
	}

	databases, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, db := range databases {
		t.Run(string(db), func(t *testing.T) {
			t.Parallel()

			if db == e2e.StorePostgres && e2e.PostgresURL() == "" {
				t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
			}

			runPluginDocs(t, e2e.NewEnv(t.Context(), t, cli, db), commands)
		})
	}
}

// runPluginDocs sends the commands of the docs page in their order.
func runPluginDocs(t *testing.T, env *e2e.Env, commands []string) {
	t.Helper()

	ctx := t.Context()
	api := pluginAPI(env)
	signer := pgpfixture.NewSigner(t)
	set := buildPlugin(t, signer, "1.0.0", "linux_amd64")
	files := set.files()

	for _, cmd := range commands {
		switch {
		case strings.Contains(cmd, "/registry/plugins/"+set.archiveName):
			downloadPlugin(ctx, t, api, set)
		case strings.Contains(cmd, "/registry/keys"):
			api.addKey(ctx, t, signer)
		case strings.Contains(cmd, "/registry/uploads"):
			if !strings.Contains(cmd, "--data-binary @"+set.archiveName) {
				t.Fatalf("the upload command %q does not name %s", cmd, set.archiveName)
			}
		case strings.Contains(cmd, "/registry/plugins/"+pluginName+"/versions/1.0.0"):
			publishDocsCommand(ctx, t, api, cmd, files)
		default:
			t.Fatalf("the docs command %q is not known to the test", cmd)
		}
	}
}

// publishDocsCommand checks that the file names of the publish command of the
// docs page are the names of files, stages each file, and sends the request.
func publishDocsCommand(ctx context.Context, t *testing.T, api registryAPI, cmd string, files map[string][]byte) {
	t.Helper()

	_, rest, ok := strings.Cut(cmd, "-d '")
	if !ok {
		t.Fatalf("the publish command %q has no body", cmd)
	}

	text, _, ok := strings.Cut(rest, "' https://")
	if !ok {
		t.Fatalf("the publish command %q has no address", cmd)
	}

	var doc struct {
		Files []map[string]string `json:"files"`
	}

	if err := json.Unmarshal([]byte(text), &doc); err != nil || len(doc.Files) != len(files) {
		t.Fatalf("the body of the publish command %q: %v", text, err)
	}

	for _, f := range doc.Files {
		data, known := files[f["name"]]
		if !known {
			t.Fatalf("the publish command names %q, which is not a file of the release", f["name"])
		}

		f["upload"] = api.stage(ctx, t, data)
	}

	body, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	resp := api.call(ctx, t, http.MethodPut, "/plugins/"+pluginName+"/versions/1.0.0", string(body))
	if resp.Status != http.StatusOK {
		t.Fatalf("publish of the docs command = %d %s", resp.Status, resp.Body)
	}
}
