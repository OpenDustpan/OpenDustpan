//go:build e2e

package e2e_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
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
	// others holds the archives of the other platforms of a multi-platform
	// release, by file name.
	others map[string][]byte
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
// signed by sg. The test never runs the binary.
func buildPlugin(t *testing.T, sg pgpfixture.Signer, version, platform string, others ...string) pluginSet {
	t.Helper()

	p := pluginSet{
		version: version, platform: platform, archiveName: registry.PluginArchiveName(pluginName, version, platform),
		archive: pluginTarGz(t, "#!/bin/sh\nexit 0\n"), sums: nil, signature: nil, others: map[string][]byte{},
	}

	sum := sha256.Sum256(p.archive)
	p.sums = []byte(hex.EncodeToString(sum[:]) + "  " + p.archiveName + "\n")

	for _, other := range others {
		name := registry.PluginArchiveName(pluginName, version, other)
		data := pluginTarGz(t, "#!/bin/sh\nexit 0 # "+other+"\n")
		otherSum := sha256.Sum256(data)

		p.others[name] = data
		p.sums = append(p.sums, []byte(hex.EncodeToString(otherSum[:])+"  "+name+"\n")...)
	}

	p.signature = sg.Detach(t, p.sums)

	return p
}

func (p pluginSet) archiveSHA() string {
	sum := sha256.Sum256(p.archive)

	return hex.EncodeToString(sum[:])
}

// files returns the bytes of each file of the set by file name.
func (p pluginSet) files() map[string][]byte {
	out := map[string][]byte{
		registry.PluginSumsName(pluginName, p.version):      p.sums,
		registry.PluginSignatureName(pluginName, p.version): p.signature,
		p.archiveName: p.archive,
	}

	maps.Copy(out, p.others)

	return out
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

// TestPulumiPlugin proves the private plugin registry on each store, with HTTP
// requests and a personal access token and no Pulumi CLI binary: a platform
// team registers its signing key and publishes one signed plugin version, and a
// download gets the archive. The Pulumi CLI plugin install command does not work
// with a private route yet. A bad signature stores no release. A stored archive
// whose blob fails its checksum gives 403 and no archive byte.
func TestPulumiPlugin(t *testing.T) {
	t.Parallel()

	databases, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, db := range databases {
		t.Run(string(db), func(t *testing.T) {
			t.Parallel()
			runPulumiPluginOnStore(t, db)
		})
	}
}

func pluginAPI(env *e2e.Env) registryAPI {
	return registryAPI{env: env, base: "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/registry"}
}

// newPluginEnv starts a server that serves TLS and runs no CLI, and fails the
// test when the server URL is not https.
func newPluginEnv(t *testing.T, store e2e.Store) *e2e.Env {
	t.Helper()

	env := e2e.NewEnvOverTLS(t.Context(), t, e2e.NoCLI(), store)
	if !strings.HasPrefix(env.URL, "https://") {
		t.Fatalf("the test server URL %q is not https", env.URL)
	}

	return env
}

func runPulumiPluginOnStore(t *testing.T, store e2e.Store) {
	t.Helper()

	if store == e2e.StorePostgres && e2e.PostgresURL() == "" {
		t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
	}

	ctx := t.Context()
	env := newPluginEnv(t, store)

	api := pluginAPI(env)
	signer := pgpfixture.NewSigner(t)
	platform := "linux_amd64"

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
	checkPluginLifecycle(t, api, good)
	corruptPluginDownload(ctx, t, env, api, buildPlugin(t, signer, "1.1.0", platform))
}

// refusePluginBadSignature publishes a set that a key of the namespace did not
// sign, and proves that the server stores no release.
func refusePluginBadSignature(ctx context.Context, t *testing.T, api registryAPI, platform string) {
	t.Helper()

	stranger := pgpfixture.NewSigner(t)
	bad := buildPlugin(t, stranger, "1.0.0", platform)

	resp := api.publishPlugin(ctx, t, bad, bad.files())
	if resp.Status != http.StatusUnprocessableEntity ||
		!strings.Contains(resp.Body, "registry.signature-untrusted-key") {
		t.Fatalf("publish with an untrusted key = %d %s", resp.Status, resp.Body)
	}

	// The docs page prints this answer. The page and the server must agree.
	if want := docsJSONBlock(t, 1); strings.TrimSpace(resp.Body) != want {
		t.Fatalf("the refusal on %s is\n%s\nthe server answered\n%s", pluginDocsPage, want, resp.Body)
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

const (
	// docsHost is the example server of the docs page. The test sends each
	// request to the test server in its place.
	docsHost = "https://dustpan.example.com"
	// docsShellVariable is the one shell variable of the docs page. It holds
	// the access token, and the test puts its own token in its place.
	docsShellVariable = "TOKEN"
	// docsKeyFile is the file of the public key that the key command reads.
	docsKeyFile = "release-key.asc"
	// docsUploadPlaceholder is the upload token on the docs page that the
	// test replaces with the token of an earlier upload answer.
	docsUploadPlaceholder = `"<token>"`
	// docsAnswerLimit is the most bytes the test reads from one answer.
	docsAnswerLimit = 64 << 20
)

var (
	// pluginDocsBlock matches one sh code block of the docs page.
	pluginDocsBlock = regexp.MustCompile("(?s)```sh\n(.*?)```")
	// docsVariableName matches the name of a shell variable.
	docsVariableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*`)
)

// docsJSONBlock returns the text of the json code block number n (from 0) of
// the docs page.
func docsJSONBlock(t *testing.T, n int) string {
	t.Helper()

	raw, err := os.ReadFile("../" + pluginDocsPage)
	if err != nil {
		t.Fatalf("read %s: %v", pluginDocsPage, err)
	}

	blocks := regexp.MustCompile("(?s)```json\n(.*?)```").FindAllStringSubmatch(string(raw), -1)
	if len(blocks) != 2 {
		t.Fatalf("%s holds %d json blocks, want 2", pluginDocsPage, len(blocks))
	}

	return strings.TrimSpace(blocks[n][1])
}

// TestPulumiPluginDocsCommands runs each command of the docs page against the
// test server. The test parses each curl command and sends its request as
// written. It changes only the variables: the token, the example host, the
// files and the upload tokens of earlier answers. The test uses no Pulumi CLI
// binary. A command, a shell construct or a curl option that the test does not
// know fails the test. The test runs no plugin binary: the server stores and
// sends the archives of the page as bytes, so the test runs the same on each
// host operating system and architecture.
func TestPulumiPluginDocsCommands(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile("../" + pluginDocsPage)
	if err != nil {
		t.Fatalf("read %s: %v", pluginDocsPage, err)
	}

	blocks := make([]string, 0, 4)

	for _, m := range pluginDocsBlock.FindAllStringSubmatch(string(raw), -1) {
		blocks = append(blocks, m[1])
	}

	if len(blocks) != 4 {
		t.Fatalf("%s holds %d sh blocks, want 4", pluginDocsPage, len(blocks))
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

			runPluginDocs(t, newPluginEnv(t, db), blocks)
		})
	}
}

// docsRun holds what the commands of the docs page share: the test server,
// the values of the variables and the upload tokens of the earlier answers.
type docsRun struct {
	env    *e2e.Env
	client *http.Client
	signer pgpfixture.Signer
	set    pluginSet
	// dir holds the files that a command reads: the key and the release.
	dir string
	// uploads holds the upload token of each file name.
	uploads map[string]string
}

// runPluginDocs runs the commands of the docs page in their order, and fails
// the test unless each route got the expected number of commands: one key
// command, one upload command for each file of the release, one publish
// command and one download command.
func runPluginDocs(t *testing.T, env *e2e.Env, blocks []string) {
	t.Helper()

	signer := pgpfixture.NewSigner(t)
	run := &docsRun{
		env:     env,
		client:  env.BrowserClient(t),
		signer:  signer,
		set:     buildPlugin(t, signer, "1.0.0", "linux_amd64", "darwin_arm64"),
		dir:     t.TempDir(),
		uploads: map[string]string{},
	}

	writeDocsFile(t, run.dir, docsKeyFile, run.signer.Key.Armored)

	for name, data := range run.set.files() {
		writeDocsFile(t, run.dir, name, data)
	}

	base := docsHost + pluginAPI(env).base
	ran := map[string]int{}

	for _, block := range blocks {
		text := inlineAuthorization(t, block)
		for _, words := range shellCommands(t, text, docsVars{token: docsTokenPlaceholder, dir: run.dir}) {
			req := parseCurl(t, words)
			req.withToken(env.TokenA())
			path := strings.TrimPrefix(req.url, base)

			switch path {
			case "/keys":
				run.addKey(t, req)
			case "/uploads":
				run.upload(t, req)
			case "/plugins/" + pluginName + "/versions/1.0.0":
				run.publish(t, req)
			case "/plugins/" + run.set.archiveName:
				run.download(t, req)
			default:
				t.Fatalf("the docs command %q sends to %s, which the test does not know", words, req.url)
			}

			ran[path]++
		}
	}

	// The page uploads each file of the set with its own command: the
	// archive, the checksums file and the signature file.
	want := map[string]int{
		"/keys":    1,
		"/uploads": len(run.set.files()),
		"/plugins/" + pluginName + "/versions/1.0.0": 1,
		"/plugins/" + run.set.archiveName:            1,
	}

	if len(ran) != len(want) {
		t.Fatalf("the docs commands reached %v, want the key, upload, publish and download routes", ran)
	}

	for path, n := range want {
		if ran[path] != n {
			t.Fatalf("the docs page has %d commands for %s, want %d", ran[path], path, n)
		}
	}
}

// addKey sends the key command and asserts 201.
func (r *docsRun) addKey(t *testing.T, req curlRequest) {
	t.Helper()

	status, body := r.send(t, req, r.dir)
	if status != http.StatusCreated || !strings.Contains(string(body), r.signer.Key.Fingerprint) {
		t.Fatalf("the key command = %d %s, want 201 and the fingerprint", status, body)
	}
}

// upload sends one upload command of the page as it is written, and keeps
// the upload token of the answer. The command must send a file of the
// release that no earlier command sent.
func (r *docsRun) upload(t *testing.T, req curlRequest) {
	t.Helper()

	name := req.dataFile
	if _, ok := r.set.files()[name]; !ok {
		t.Fatalf("the upload command sends %q, which is not a file of the release", name)
	}

	if _, ok := r.uploads[name]; ok {
		t.Fatalf("the docs page uploads %s more than one time", name)
	}

	status, body := r.send(t, req, r.dir)
	if status != http.StatusCreated {
		t.Fatalf("the upload command for %s = %d %s, want 201", name, status, body)
	}

	var doc struct {
		Upload string `json:"upload"`
		SHA256 string `json:"sha256"`
		Size   *int64 `json:"size"`
	}

	if err := json.Unmarshal(body, &doc); err != nil || doc.Upload == "" || doc.SHA256 == "" || doc.Size == nil {
		t.Fatalf("the upload answer for %s %q: %v", name, body, err)
	}

	// The page prints the three fields of this answer.
	var shown map[string]any
	if err := json.Unmarshal([]byte(docsJSONBlock(t, 0)), &shown); err != nil {
		t.Fatalf("the upload answer on %s: %v", pluginDocsPage, err)
	}

	for _, field := range []string{"upload", "sha256", "size"} {
		if _, ok := shown[field]; !ok || len(shown) != 3 {
			t.Fatalf("the upload answer on %s has %v, want the fields upload, sha256 and size", pluginDocsPage, shown)
		}
	}

	r.uploads[name] = doc.Upload
}

// docsPublishFile is one file of the body of the publish command.
type docsPublishFile struct {
	Name   string `json:"name"`
	Upload string `json:"upload"`
}

// publish puts the upload token of each named file in the place of each
// "<token>" of the body, in the order of the files, sends the publish command
// and asserts 200.
func (r *docsRun) publish(t *testing.T, req curlRequest) {
	t.Helper()

	var doc struct {
		Files []docsPublishFile `json:"files"`
	}

	if err := json.Unmarshal(req.data, &doc); err != nil {
		t.Fatalf("the body of the publish command %q: %v", req.data, err)
	}

	text := string(req.data)
	if len(doc.Files) != len(r.set.files()) || strings.Count(text, docsUploadPlaceholder) != len(doc.Files) {
		t.Fatalf("the publish command names %d files and %d upload tokens, want %d of each",
			len(doc.Files), strings.Count(text, docsUploadPlaceholder), len(r.set.files()))
	}

	for _, f := range doc.Files {
		token, ok := r.uploads[f.Name]
		if !ok || f.Upload != "<token>" {
			t.Fatalf("the publish command names %q with upload %q; no earlier command uploaded it", f.Name, f.Upload)
		}

		quoted, err := json.Marshal(token)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}

		text = strings.Replace(text, docsUploadPlaceholder, string(quoted), 1)
	}

	req.data = []byte(text)

	status, body := r.send(t, req, r.dir)
	if status != http.StatusOK || !strings.Contains(string(body), r.signer.Key.Fingerprint) {
		t.Fatalf("the publish command = %d %s, want 200 and the fingerprint", status, body)
	}
}

// download sends the download command in a new, empty directory, asserts 200
// and compares the file that the command wrote with the published archive.
func (r *docsRun) download(t *testing.T, req curlRequest) {
	t.Helper()

	if req.output != r.set.archiveName {
		t.Fatalf("the download command writes %q, want %s", req.output, r.set.archiveName)
	}

	out := t.TempDir()

	status, body := r.send(t, req, out)
	if status != http.StatusOK {
		t.Fatalf("the download command = %d %s, want 200", status, body)
	}

	got := readDocsFile(t, out, req.output)
	if !bytes.Equal(got, r.set.archive) {
		t.Fatalf("the download command wrote %d bytes, want the %d bytes of the archive", len(got), len(r.set.archive))
	}
}

// send sends req to the test server with the TLS client of the env. It reads
// the body file in r.dir and writes the answer to the output file in out. It
// returns the status and the answer.
func (r *docsRun) send(t *testing.T, req curlRequest, out string) (int, []byte) {
	t.Helper()

	data := req.data

	if req.dataFile != "" {
		data = readDocsFile(t, r.dir, req.dataFile)
		if req.stripNewlines {
			data = bytes.ReplaceAll(bytes.ReplaceAll(data, []byte("\r"), nil), []byte("\n"), nil)
		}
	}

	var body io.Reader
	if data != nil {
		body = bytes.NewReader(data)
	}

	target := r.env.URL + strings.TrimPrefix(req.url, docsHost)

	hr, err := http.NewRequestWithContext(t.Context(), req.method, target, body)
	if err != nil {
		t.Fatalf("the request of %s %s: %v", req.method, req.url, err)
	}

	hr.Header = req.header.Clone()
	// curl sends these two headers when the command does not set them.
	if hr.Header.Get("User-Agent") == "" {
		hr.Header.Set("User-Agent", "curl")
	}

	if hr.Header.Get("Accept") == "" {
		hr.Header.Set("Accept", "*/*")
	}

	resp, err := r.client.Do(hr)
	if err != nil {
		t.Fatalf("%s %s: %v", req.method, req.url, err)
	}

	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			t.Errorf("close the answer of %s %s: %v", req.method, req.url, closeErr)
		}
	}()

	answer, err := io.ReadAll(io.LimitReader(resp.Body, docsAnswerLimit))
	if err != nil {
		t.Fatalf("read the answer of %s %s: %v", req.method, req.url, err)
	}

	if req.output != "" {
		writeDocsFile(t, out, req.output, answer)
	}

	return resp.StatusCode, answer
}

// docsTokenPlaceholder stands for the access token in the words of a docs
// command. The failure messages print the words, so the words never hold the
// token: withToken puts the token into the request when the test sends it.
const docsTokenPlaceholder = "<access-token>"

// docsVars are the values of the variables of the docs page: the text for the
// token variable (the placeholder), and the directory of the files that a
// command reads.
type docsVars struct {
	token string
	dir   string
}

// curlRequest is the request of one curl command of the docs page.
type curlRequest struct {
	method string
	url    string
	header http.Header
	// data is the body that the command gives in the text, or nil.
	data []byte
	// dataFile is the file whose bytes are the body, or "".
	dataFile string
	// stripNewlines removes CR and LF from the bytes of dataFile, as curl
	// does for --data @file.
	stripNewlines bool
	// upload is true for --upload-file, which sends a PUT by default.
	upload bool
	// output is the file that the command writes the answer to, or "".
	output string
}

// withToken replaces the token placeholder of the header values with token, at
// send time. A failure message never prints the result.
func (req *curlRequest) withToken(token string) {
	for _, values := range req.header {
		for i, v := range values {
			values[i] = strings.ReplaceAll(v, docsTokenPlaceholder, token)
		}
	}
}

// parseCurl parses the words of one curl command. An option that the parser
// does not know, a second body or a second URL fails the test.
func parseCurl(t *testing.T, words []string) curlRequest {
	t.Helper()

	if len(words) == 0 || words[0] != "curl" {
		t.Fatalf("the docs command %q is not a curl command", words)
	}

	req := curlRequest{
		method: "", url: "", header: http.Header{}, data: nil, dataFile: "",
		stripNewlines: false, upload: false, output: "",
	}

	for i := 1; i < len(words); {
		i = req.parseWord(t, words, i)
	}

	if req.url == "" {
		t.Fatalf("the curl command %q names no URL", words)
	}

	req.setDefaults()

	return req
}

// parseWord parses the word at i of words, with its value for an option, and
// returns the index of the next word. Each option that the parser knows takes
// one value.
func (req *curlRequest) parseWord(t *testing.T, words []string, i int) int {
	t.Helper()

	word := words[i]

	if !strings.HasPrefix(word, "-") {
		req.setURL(t, word)

		return i + 1
	}

	if i+1 >= len(words) {
		t.Fatalf("the curl option %s of %q has no value", word, words)
	}

	value := words[i+1]

	switch word {
	case "-X", "--request":
		req.method = value
	case "-H", "--header":
		name, v, ok := strings.Cut(value, ":")
		if !ok || strings.TrimSpace(name) == "" {
			t.Fatalf("the curl header %q of %q has no name", value, words)
		}

		req.header.Add(strings.TrimSpace(name), strings.TrimSpace(v))
	case "-d", "--data", "--data-binary", "--data-raw", "-T", "--upload-file":
		req.setBody(t, word, value)
	case "-o", "--output":
		req.output = value
	default:
		t.Fatalf("the curl option %s of %q is not known to the test", word, words)
	}

	return i + 2
}

// setURL sets the URL of the command. A second URL, or a URL that is not on
// the example host, fails the test.
func (req *curlRequest) setURL(t *testing.T, word string) {
	t.Helper()

	if req.url != "" {
		t.Fatalf("the curl command names two URLs: %s and %s", req.url, word)
	}

	if !strings.HasPrefix(word, docsHost+"/") {
		t.Fatalf("the curl URL %q is not on the example host %s", word, docsHost)
	}

	req.url = word
}

// setBody sets the body of the option opt with the value v as curl reads it.
func (req *curlRequest) setBody(t *testing.T, opt, v string) {
	t.Helper()

	if req.data != nil || req.dataFile != "" {
		t.Fatalf("the curl command gives a second body with %s", opt)
	}

	switch {
	case opt == "-T" || opt == "--upload-file":
		req.dataFile, req.upload = v, true
	case opt == "--data-raw":
		req.data = []byte(v)
	case strings.HasPrefix(v, "@"):
		req.dataFile, req.stripNewlines = strings.TrimPrefix(v, "@"), opt != "--data-binary"
	default:
		req.data = []byte(v)
	}
}

// setDefaults sets the method and the content type that curl sends when the
// command does not set them.
func (req *curlRequest) setDefaults() {
	hasBody := req.data != nil || req.dataFile != ""

	if req.method == "" {
		switch {
		case req.upload:
			req.method = http.MethodPut
		case hasBody:
			req.method = http.MethodPost
		default:
			req.method = http.MethodGet
		}
	}

	if hasBody && !req.upload && req.header.Get("Content-Type") == "" {
		req.header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
}

// shellCommands splits the text of one sh block into commands and each
// command into words, as a POSIX shell does for the constructs of the docs
// page: quotes, a backslash, a line continuation, the token variable and the
// command substitutions $(uuidgen) and $(jq -Rs . < file). Any other
// variable, substitution or shell operator fails the test.
func shellCommands(t *testing.T, text string, v docsVars) [][]string {
	t.Helper()

	lx := &shellLexer{t: t, text: text, vars: v, commands: nil, words: nil, cur: strings.Builder{}, inWord: false}

	for i := 0; i < len(text); {
		i = lx.step(i)
	}

	lx.endCommand()

	return lx.commands
}

// shellLexer holds the state of shellCommands.
type shellLexer struct {
	t        *testing.T
	text     string
	vars     docsVars
	commands [][]string
	words    []string
	cur      strings.Builder
	inWord   bool
}

// step reads the text at i and returns the index of the next byte to read.
func (lx *shellLexer) step(i int) int {
	lx.t.Helper()

	c := lx.text[i]

	switch {
	case c == '\n':
		lx.endCommand()

		return i + 1
	case c == ' ' || c == '\t':
		lx.endWord()

		return i + 1
	case c == '\\':
		return lx.escaped(i)
	case c == '\'':
		return lx.singleQuoted(i)
	case c == '"':
		lx.inWord = true

		return doubleQuoted(lx.t, lx.text, i+1, lx.vars, &lx.cur)
	case strings.IndexByte("$|&;<>()`*?[~", c) >= 0 || (c == '#' && !lx.inWord):
		lx.t.Fatalf("the docs block %q has the shell construct %q outside quotes, which the test does not run",
			lx.text, string(c))

		return len(lx.text)
	default:
		lx.cur.WriteByte(c)
		lx.inWord = true

		return i + 1
	}
}

// escaped reads the backslash at i: a line continuation, or the next byte as
// it is.
func (lx *shellLexer) escaped(i int) int {
	lx.t.Helper()

	if i+1 >= len(lx.text) {
		lx.t.Fatalf("the docs block %q ends with a backslash", lx.text)
	}

	if lx.text[i+1] != '\n' {
		lx.cur.WriteByte(lx.text[i+1])
		lx.inWord = true
	}

	return i + 2
}

// singleQuoted reads the single-quoted string at i as it is.
func (lx *shellLexer) singleQuoted(i int) int {
	lx.t.Helper()

	end := strings.IndexByte(lx.text[i+1:], '\'')
	if end < 0 {
		lx.t.Fatalf("the docs block %q has an open single quote", lx.text)
	}

	lx.cur.WriteString(lx.text[i+1 : i+1+end])
	lx.inWord = true

	return i + end + 2
}

// endWord ends the current word, if there is one.
func (lx *shellLexer) endWord() {
	if lx.inWord {
		lx.words = append(lx.words, lx.cur.String())
		lx.cur.Reset()
		lx.inWord = false
	}
}

// endCommand ends the current word and the current command, if there is one.
func (lx *shellLexer) endCommand() {
	lx.endWord()

	if len(lx.words) > 0 {
		lx.commands = append(lx.commands, lx.words)
		lx.words = nil
	}
}

// doubleQuoted reads the text of a double-quoted string from i to cur and
// returns the index after the closing quote.
func doubleQuoted(t *testing.T, text string, i int, v docsVars, cur *strings.Builder) int {
	t.Helper()

	for i < len(text) {
		c := text[i]

		switch c {
		case '"':
			return i + 1
		case '\\':
			if i+1 < len(text) && strings.IndexByte("\"\\$`\n", text[i+1]) >= 0 {
				if text[i+1] != '\n' {
					cur.WriteByte(text[i+1])
				}

				i += 2

				continue
			}

			cur.WriteByte(c)
			i++
		case '`':
			t.Fatalf("the docs block %q has a backquote, which the test does not run", text)
		case '$':
			i = expandDocs(t, text, i, v, cur)
		default:
			cur.WriteByte(c)
			i++
		}
	}

	t.Fatalf("the docs block %q has an open double quote", text)

	return i
}

// expandDocs writes the value of the expansion at i to cur and returns the
// index after it. It knows the token variable and the two command
// substitutions of the docs page.
func expandDocs(t *testing.T, text string, i int, v docsVars, cur *strings.Builder) int {
	t.Helper()

	rest := text[i+1:]

	if strings.HasPrefix(rest, "(") {
		end := strings.IndexByte(rest, ')')
		if end < 0 {
			t.Fatalf("the docs block %q has an open command substitution", text)
		}

		inner := rest[1:end]
		if strings.ContainsAny(inner, "($`\"'") {
			t.Fatalf("the command substitution %q is not known to the test", inner)
		}

		cur.WriteString(substituteDocs(t, inner, v))

		return i + 1 + end + 1
	}

	name := docsVariableName.FindString(rest)
	if name != docsShellVariable {
		t.Fatalf("the docs block %q uses a variable at %q that is not known to the test", text, rest)
	}

	cur.WriteString(v.token)

	return i + 1 + len(name)
}

// substituteDocs returns the output of the command substitution inner: a new
// UUID for uuidgen, and for jq -Rs . the JSON string of the file in v.dir,
// without the last newline, as the shell gives it.
func substituteDocs(t *testing.T, inner string, v docsVars) string {
	t.Helper()

	f := strings.Fields(inner)

	switch {
	case len(f) == 1 && f[0] == "uuidgen":
		return newDocsUUID(t)
	case len(f) == 5 && f[0] == "jq" && f[1] == "-Rs" && f[2] == "." && f[3] == "<":
		var buf bytes.Buffer

		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)

		if err := enc.Encode(string(readDocsFile(t, v.dir, f[4]))); err != nil {
			t.Fatalf("encode %s: %v", f[4], err)
		}

		return strings.TrimRight(buf.String(), "\n")
	default:
		t.Fatalf("the command substitution %q is not known to the test", inner)
	}

	return ""
}

// newDocsUUID returns a random UUID, as uuidgen writes it.
func newDocsUUID(t *testing.T) string {
	t.Helper()

	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatalf("random UUID: %v", err)
	}

	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80

	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// writeDocsFile writes data to the file name in dir. The name must be a
// local file name.
func writeDocsFile(t *testing.T, dir, name string, data []byte) {
	t.Helper()

	root := openDocsRoot(t, dir, name)

	if err := root.WriteFile(name, data, 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

// readDocsFile reads the file name in dir. The name must be a local file name.
func readDocsFile(t *testing.T, dir, name string) []byte {
	t.Helper()

	root := openDocsRoot(t, dir, name)

	data, err := root.ReadFile(name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}

	return data
}

// openDocsRoot opens dir for a file of a docs command, and refuses a name
// that is not a local file name of dir.
func openDocsRoot(t *testing.T, dir, name string) *os.Root {
	t.Helper()

	if !filepath.IsLocal(name) || filepath.Base(name) != name {
		t.Fatalf("the docs command names the file %q, which is not a file name", name)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("open %s: %v", dir, err)
	}

	t.Cleanup(func() {
		if err := root.Close(); err != nil {
			t.Errorf("close %s: %v", dir, err)
		}
	})

	return root
}
