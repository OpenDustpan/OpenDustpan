package servertest_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/registry/pgpfixture"
	"opendustpan.org/opendustpan/internal/servertest"
	"opendustpan.org/opendustpan/internal/sessionkeysvc/sessionkeytest"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/registry"
)

const (
	acmeRegistry  = "/api/dustpan/v1/namespaces/acme/registry"
	pluginLookup  = "/api/registry/packages/private/acme/payments/versions/latest"
	pluginArchive = "/pulumi-resource-payments-v1.0.0-linux-amd64.tar.gz"
)

// TestServer_PluginURLAcrossInstances signs a plugin URL on one server and
// downloads the archive from the other: both read one session key ring from
// the database. The download sends no Authorization header. No log record of
// either server, at any level, and no metric holds a part of the token.
func TestServer_PluginURLAcrossInstances(t *testing.T) {
	t.Parallel()

	var logs sessionkeytest.LogBuffer

	c := servertest.Start(t, 2, dustpan.WithLogger(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{
		AddSource: false, Level: slog.LevelDebug, ReplaceAttr: nil,
	}))))
	archive := publishPlugin(t, c)

	status, body := c.Do(t, 0, http.MethodGet, pluginLookup, "")

	var pkg struct {
		URL string `json:"pluginDownloadURL"`
	}

	if err := json.Unmarshal([]byte(body), &pkg); err != nil || status != http.StatusOK {
		t.Fatalf("lookup on server 0 = %d, %v", status, err)
	}

	path, found := strings.CutPrefix(pkg.URL, c.URL(0))
	if !found {
		t.Fatal("the URL does not name server 0")
	}

	token := path[strings.LastIndexByte(path, '/')+1:]
	parts := strings.Split(token, ".")

	if status, got := fetch(t, c.URL(1)+path+pluginArchive); status != http.StatusOK || !bytes.Equal(got, archive) {
		t.Fatalf("download from server 1 = %d with %d bytes, want 200 with the archive", status, len(got))
	}

	// The last characters of the MAC are not the ones of the token.
	forged := path[:len(path)-43] + strings.Repeat("A", 43)
	if status, got := fetch(t, c.URL(1)+forged+pluginArchive); status != http.StatusForbidden ||
		strings.Contains(string(got), parts[2]) {
		t.Fatalf("download with a forged MAC = %d, want 403 with no part of the token", status)
	}

	text := logs.String() + metricsOf(t, c, 0) + metricsOf(t, c, 1)
	for _, secret := range []string{parts[2], parts[3]} {
		if strings.Contains(text, secret) {
			t.Error("a log record or a metric holds a part of the token")
		}
	}
}

// metricsOf returns the metrics of server i.
func metricsOf(t *testing.T, c *servertest.Cluster, i int) string {
	t.Helper()

	status, metrics := c.Do(t, i, http.MethodGet, "/api/server/metrics", "")
	if status != http.StatusOK || metrics == "" {
		t.Fatalf("metrics of server %d = %d", i, status)
	}

	return metrics
}

// fetch sends a GET with no Authorization header.
func fetch(t *testing.T, url string) (int, []byte) {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, http.NoBody)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}

	return exchange(t, req)
}

// reader is a principal with an access token.
type reader struct {
	ID     string `json:"id"`
	Secret string `json:"secret"`
}

// newReader makes the service principal ci-reader with a role in acme that gives registry:read,
// with an access token.
func newReader(t *testing.T, c *servertest.Cluster) reader {
	t.Helper()

	var made reader

	role := createRole(t, c)

	for _, step := range []func() (string, string){
		func() (string, string) { return "/api/server/principals", `{"subject":"ci-reader","kind":"service"}` },
		func() (string, string) {
			return "/api/server/namespaces/acme/grants", `{"subject":"principal:` + made.ID + `","role":"` + role + `"}`
		},
		func() (string, string) { return "/api/server/principals/" + made.ID + "/tokens", `{"name":"ci"}` },
	} {
		path, body := step()
		id := made.ID

		status, answer := c.Do(t, 0, http.MethodPost, path, body)
		if err := json.Unmarshal([]byte(answer), &made); err != nil || status != http.StatusCreated {
			t.Fatalf("POST %s = %d, %v", path, status, err)
		}

		if id != "" {
			made.ID = id
		}
	}

	return made
}

// createRole makes a custom role that gives registry:read and returns its ID.
// The name of a role is unique, so it holds a random part.
func createRole(t *testing.T, c *servertest.Cluster) string {
	t.Helper()

	status, answer := c.Do(t, 0, http.MethodPost, "/api/server/roles",
		`{"name":"plugin-reader-`+strings.ToLower(rand.Text())+`","actions":["namespace:read","registry:read"]}`)

	var role struct {
		ID string `json:"id"`
	}

	if err := json.Unmarshal([]byte(answer), &role); err != nil || status != http.StatusCreated {
		t.Fatalf("make the role = %d %s, %v", status, answer, err)
	}

	return role.ID
}

// TestServer_PluginURLOfDeletedPrincipal deletes the principal of a URL and
// makes a new one with the same subject and the same role. The URL belongs to
// the deleted principal, so it opens nothing. A URL of the new one downloads.
func TestServer_PluginURLOfDeletedPrincipal(t *testing.T) {
	t.Parallel()

	c := servertest.Start(t, 1)
	archive := publishPlugin(t, c)
	old := newReader(t, c)
	oldURL := lookupAs(t, c, old.Secret)

	if status, got := fetch(t, oldURL); status != http.StatusOK || !bytes.Equal(got, archive) {
		t.Fatalf("download before the delete = %d, want 200", status)
	}

	status, body := c.Do(t, 0, http.MethodDelete, "/api/server/principals/"+old.ID, "")
	if status != http.StatusNoContent {
		t.Fatalf("delete the principal = %d %s", status, body)
	}

	renewed := newReader(t, c)
	if renewed.ID == old.ID {
		t.Fatal("the new principal has the ID of the deleted one")
	}

	if status, got := fetch(t, oldURL); status != http.StatusNotFound || bytes.Equal(got, archive) {
		t.Errorf("download with the URL of the deleted principal = %d, want 404", status)
	}

	if status, got := fetch(t, lookupAs(t, c, renewed.Secret)); status != http.StatusOK || !bytes.Equal(got, archive) {
		t.Errorf("download with the URL of the new principal = %d, want 200", status)
	}
}

// lookupAs asks server 0 for the plugin with token and returns the URL of the
// archive.
func lookupAs(t *testing.T, c *servertest.Cluster, token string) string {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, c.URL(0)+pluginLookup, http.NoBody)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}

	req.Header.Set("Authorization", "token "+token)

	status, body := exchange(t, req)

	var pkg struct {
		URL string `json:"pluginDownloadURL"`
	}

	if err := json.Unmarshal(body, &pkg); err != nil || status != http.StatusOK {
		t.Fatalf("lookup = %d, %v", status, err)
	}

	return pkg.URL + pluginArchive
}

func exchange(t *testing.T, req *http.Request) (int, []byte) {
	t.Helper()

	transport := &http.Transport{}
	defer transport.CloseIdleConnections()

	resp, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatalf("send: %v", err)
	}

	data, readErr := io.ReadAll(resp.Body)
	if closeErr := resp.Body.Close(); readErr != nil || closeErr != nil {
		t.Fatalf("read the answer: %v, %v", readErr, closeErr)
	}

	return resp.StatusCode, data
}

// publishPlugin publishes version 1.0.0 of the plugin payments in the new
// namespace acme on server 0, and returns the archive of linux-amd64.
func publishPlugin(t *testing.T, c *servertest.Cluster) []byte {
	t.Helper()

	signer := pgpfixture.NewSigner(t)
	archive := pluginArchiveBytes(t)
	name := registry.PluginArchiveName("payments", "1.0.0", "linux_amd64")
	sum := sha256.Sum256(archive)
	sums := []byte(hex.EncodeToString(sum[:]) + "  " + name + "\n")

	send(t, c,
		request{
			server: 0, method: http.MethodPost, path: "/api/server/namespaces", body: `{"name":"acme"}`,
			want: http.StatusCreated,
		},
		request{
			server: 0, method: http.MethodPost, path: acmeRegistry + "/keys",
			body: fmt.Sprintf(`{"armoredPublicKey":%q}`, signer.Key.Armored), want: http.StatusCreated,
		},
	)
	// The uploads need the namespace, so this is a second call.
	send(t, c,
		request{
			server: 0, method: http.MethodPut, path: acmeRegistry + "/plugins/payments/versions/1.0.0",
			body: fmt.Sprintf(`{"files":[{"role":"sums","name":%q,"upload":%q},`+
				`{"role":"signature","name":%q,"upload":%q},{"role":"archive","name":%q,"upload":%q}]}`,
				registry.PluginSumsName("payments", "1.0.0"), stage(t, c, sums),
				registry.PluginSignatureName("payments", "1.0.0"), stage(t, c, signer.Detach(t, sums)),
				name, stage(t, c, archive)),
			want: http.StatusOK,
		},
	)

	return archive
}

// stage uploads data to the registry of acme and returns its upload token.
func stage(t *testing.T, c *servertest.Cluster, data []byte) string {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, c.URL(0)+acmeRegistry+"/uploads",
		bytes.NewReader(data))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}

	req.Header.Set("Authorization", "Bearer "+servertest.Token)
	req.Header.Set("Content-Type", "application/octet-stream")

	status, body := exchange(t, req)

	var doc struct {
		Upload string `json:"upload"`
	}

	if err := json.Unmarshal(body, &doc); err != nil || status != http.StatusCreated {
		t.Fatalf("upload = %d %s, %v", status, body, err)
	}

	return doc.Upload
}

// pluginArchiveBytes returns a plugin archive with one file.
func pluginArchiveBytes(t *testing.T) []byte {
	t.Helper()

	var buf bytes.Buffer

	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	binary := []byte("plugin bytes")

	err := tw.WriteHeader(&tar.Header{Name: "pulumi-resource-payments", Mode: 0o755, Size: int64(len(binary))})
	if err != nil {
		t.Fatalf("write tar header: %v", err)
	}

	if _, err := tw.Write(binary); err != nil {
		t.Fatalf("write tar entry: %v", err)
	}

	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}

	if err := zw.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}

	return buf.Bytes()
}
