//go:build e2e

package e2e_test

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/internal/registry/pgpfixture"
)

const processProviderPath = "/v1/providers/" + e2e.Namespace + "/" + providerName

func TestRegistryProviderFlagAcrossProcesses(t *testing.T) {
	t.Parallel()
	instances, err := e2e.Instances()
	if err != nil {
		t.Fatal(err)
	}
	if !e2e.UseBinaryServer() || instances != 1 {
		t.Skip("needs E2E_SERVER=binary and E2E_INSTANCES=1 to select each process directly")
	}
	stores, err := e2e.Databases()
	if err != nil {
		t.Fatal(err)
	}
	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()
			checkProviderProcesses(t, store)
		})
	}
}

func checkProviderProcesses(t *testing.T, store e2e.Store) {
	t.Helper()
	ctx := t.Context()
	protocol := e2e.NoCLI()
	protocol.Tool = e2e.ToolTofu
	writer := e2e.NewEnvOverTLS(ctx, t, protocol, store)
	reader := writer
	if store == e2e.StorePostgres {
		reader = writer.StartPeer(ctx, t, e2e.BuildCurrentBinary(ctx, t, t.TempDir()))
	}

	api := pluginAPI(writer)
	signer := pgpfixture.NewSignerAt(t, time.Date(2025, time.January, 1, 0, 0, 0, 0, time.UTC))
	api.addKey(ctx, t, signer)
	damaged := buildProvider(t, signer, "1.0.0")
	healthy := buildProvider(t, signer, "2.0.0")
	releases := []registryProvider{damaged, healthy}
	for i := range releases {
		p := &releases[i]
		if got := api.publish(ctx, t, *p, p.asBuilt()); got.Status != http.StatusOK {
			t.Fatalf("publish %s = %d", p.version, got.Status)
		}
	}

	// Warm both indexes on the PostgreSQL peer before the other process writes the flag.
	checkProcessIndexes(t, reader, writer.Host(), damaged.version, healthy.version)
	failProviderDownload(t, writer, damaged)
	if store == e2e.StoreSQLite {
		writer.StopServer(ctx, t)
		writer.StartServer(ctx, t)
	}
	checkProcessIndexes(t, reader, writer.Host(), healthy.version)
	checkProcessFlagAudit(t, reader, damaged)
}

func processArchivePath(t *testing.T, writer *e2e.Env, p registryProvider) string {
	t.Helper()
	ctx := t.Context()
	base := processProviderPath + "/" + p.version
	doc := mirrorGet(ctx, t, writer, base+"/download/linux/amd64")
	var fields map[string]json.RawMessage
	var raw string
	if doc.Status != http.StatusOK || json.Unmarshal([]byte(doc.Body), &fields) != nil ||
		json.Unmarshal(fields["download_url"], &raw) != nil {
		t.Fatalf("invalid provider download document, status %d", doc.Status)
	}
	file, err := url.Parse(raw)
	if err != nil || file.Scheme != "https" || file.Host != writer.Host() ||
		file.Path != base+"/files/"+p.archiveSHA() {
		t.Fatal("unexpected provider archive address")
	}

	return file.RequestURI()
}

func failProviderDownload(t *testing.T, writer *e2e.Env, p registryProvider) {
	t.Helper()
	ctx := t.Context()
	// Use the same signed request before and after a change that preserves the size.
	path := processArchivePath(t, writer, p)
	before, err := writer.ServerAPIHeadersAs(ctx, writer.TokenA(), path)
	if err != nil || before.Status != http.StatusOK || !bytes.Equal([]byte(before.Body), p.archive) {
		t.Fatalf("intact archive download failed, status %d", before.Status)
	}
	broken := bytes.Clone(p.archive)
	broken[0] ^= 1
	writer.CorruptRegistryBlob(ctx, t, p.archiveSHA(), broken)
	after, err := writer.ServerAPIHeadersAs(ctx, writer.TokenA(), path)
	const refusal = `{"errors":["internal error"],"code":"server.internal"}` + "\n"
	if err != nil || after.Status != http.StatusInternalServerError || after.Body != refusal ||
		after.Header.Get("Cache-Control") != "no-store" || after.Header.Get("Content-Disposition") != "" {
		t.Fatalf("expected the registry integrity refusal, status %d", after.Status)
	}

	// Restore the bytes so a new check of the blob cannot explain the exclusion.
	writer.CorruptRegistryBlob(ctx, t, p.archiveSHA(), p.archive)
}

type processProviderVersion struct {
	Version string `json:"version"`
}

func checkProcessIndexes(t *testing.T, reader *e2e.Env, host string, want ...string) {
	t.Helper()
	var providers struct {
		Versions []processProviderVersion `json:"versions"`
	}
	var mirror struct {
		Versions map[string]struct{} `json:"versions"`
	}
	readProcessIndex(t, reader, host, processProviderPath+"/versions", &providers)
	readProcessIndex(t, reader, host, "/v1/mirror/"+host+"/"+e2e.Namespace+"/"+providerName+"/index.json", &mirror)
	versions := make([]string, 0, len(providers.Versions))
	for _, row := range providers.Versions {
		versions = append(versions, row.Version)
	}
	slices.Sort(versions)
	slices.Sort(want)
	if !slices.Equal(versions, want) {
		t.Errorf("registry index does not list exactly %v", want)
	}
	if !slices.Equal(slices.Sorted(maps.Keys(mirror.Versions)), want) {
		t.Errorf("mirror index does not list exactly %v", want)
	}
}

func readProcessIndex(t *testing.T, reader *e2e.Env, host, path string, dst any) {
	t.Helper()
	// StartPeer copies the public URL. Dial its own TLS proxy with the shared public Host.
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, reader.URL+path, http.NoBody)
	if err != nil {
		t.Fatal("cannot build the index request")
	}
	req.Host = host
	req.Header.Set("Authorization", "Bearer "+reader.TokenA())
	resp, err := reader.BrowserClient(t).Do(req)
	if err != nil {
		t.Fatal("index request failed")
	}
	body, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil || closeErr != nil || resp.StatusCode != http.StatusOK ||
		resp.Header.Get("Cache-Control") != "no-store" || json.Unmarshal(body, dst) != nil {
		t.Fatalf("invalid index at %s, status %d", path, resp.StatusCode)
	}
}

type processAuditChange struct {
	Key string `json:"key"`
	New string `json:"new"`
}

type processAuditEntry struct {
	Subject string               `json:"subject"`
	Action  string               `json:"action"`
	Object  string               `json:"object"`
	Version string               `json:"version"`
	Kind    string               `json:"kind"`
	Outcome string               `json:"outcome"`
	Reason  string               `json:"reason"`
	Changes []processAuditChange `json:"changes"`
}

func readProcessAudit(t *testing.T, reader *e2e.Env) []processAuditEntry {
	t.Helper()
	var page struct {
		Entries []processAuditEntry `json:"entries"`
	}
	path := "/api/audit/entries?organization=" + e2e.Namespace
	status, body, err := reader.APIStatus(t.Context(), http.MethodGet, path, "")
	if err != nil || status != http.StatusOK || json.Unmarshal([]byte(body), &page) != nil {
		t.Fatalf("cannot read the namespace audit entries, status %d", status)
	}
	return page.Entries
}

func checkProcessFlagAudit(t *testing.T, reader *e2e.Env, p registryProvider) {
	t.Helper()
	entries := readProcessAudit(t, reader)
	var flags, denials int
	for i := range entries {
		entry := &entries[i]
		switch entry.Subject {
		case "registry-integrity-check":
			flags++
			checkProcessFlagEntry(t, entry, p.archiveSHA())
		case "registry-file-url":
			denials++
			checkProcessDenial(t, entry)
		default:
			continue
		}
		if entry.Action != "registry:read" || entry.Object != "provider/"+providerName+"@"+p.version ||
			entry.Version != p.version {
			t.Fatal("incorrect audit scope for the provider download")
		}
	}
	if flags != 1 || denials != 1 {
		t.Fatalf("got %d flags and %d denials, want one of each", flags, denials)
	}
}

func checkProcessFlagEntry(t *testing.T, entry *processAuditEntry, digest string) {
	t.Helper()
	if entry.Kind != "change" || entry.Outcome != "success" ||
		entry.Reason != "digest mismatch: the server flagged the provider file" ||
		len(entry.Changes) != 1 || entry.Changes[0].Key != "registry.corruptFile" || entry.Changes[0].New != digest {
		t.Fatal("unexpected provider flag entry")
	}
}

func checkProcessDenial(t *testing.T, entry *processAuditEntry) {
	t.Helper()
	if entry.Kind != "tool-operation" || entry.Outcome != "denied" ||
		entry.Reason != "stored provider file fails its checksum" || len(entry.Changes) != 0 {
		t.Fatal("unexpected provider download denial")
	}
}
