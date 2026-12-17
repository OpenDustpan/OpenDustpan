//go:build e2e

package e2e_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/internal/registry/pgpfixture"
)

// TestRegistryEffectiveLimits reads the bounds before the first publish.
func TestRegistryEffectiveLimits(t *testing.T) {
	t.Parallel()
	stores, err := e2e.Databases()
	if err != nil {
		t.Fatal(err)
	}
	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			env := e2e.NewEnv(ctx, t, e2e.NoCLI(), store)
			r := registryAPI{env: env, base: "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/registry"}
			r.checkLimits(ctx, t)
		})
	}
}

// checkLimits compares each advertised limit with the refusal of that upload or publish.
func (r registryAPI) checkLimits(ctx context.Context, t *testing.T) {
	t.Helper()
	resp := r.call(ctx, t, http.MethodGet, "/limits", "")
	var limits map[string]struct {
		Value int64  `json:"value"`
		Unit  string `json:"unit"`
	}
	if resp.Status != http.StatusOK || json.Unmarshal([]byte(resp.Body), &limits) != nil || len(limits) != 6 {
		t.Fatalf("limits: %d %s", resp.Status, resp.Body)
	}
	r.checkUploadLimit(ctx, t, limits["request"].Value)
	signer := pgpfixture.NewSigner(t)
	r.addKey(ctx, t, signer)
	for i, tc := range []struct {
		name        string
		count, size int
		message     string
	}{
		{"files", 1025, 1, "more than %d files"},
		{"file", 1, 16<<20 + 1, "over %d bytes"},
		{"expansion", 1, 1 << 20, "more than %d times"},
		{"unpacked", 5, 13 << 20, "more than %d unpacked bytes"},
		{"manifest", 1, 1, "larger than %d bytes"},
	} {
		data := make([]byte, tc.size)
		// Keep each entry below the expansion bound while the archive stays small on the wire.
		if tc.name == "unpacked" {
			rand.Read(data[:tc.size/32])
		}
		archive := limitArchive(t, tc.count, data)
		p := releaseOf(t, signer, fmt.Sprintf("7.0.%d", i), archive)
		if tc.name == "manifest" {
			p.manifest = make([]byte, 64<<10+1)
		}
		got := r.publish(ctx, t, p, p.asBuilt())
		want := fmt.Sprintf(tc.message, limits[tc.name].Value)
		if got.Status != http.StatusBadRequest || !strings.Contains(got.Body, want) {
			t.Fatalf("%s: %d %s, want 400 with %q", tc.name, got.Status, got.Body, want)
		}
	}
}

func limitArchive(t *testing.T, count int, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	archive := zip.NewWriter(&buf)
	for i := range count {
		w, err := archive.Create(fmt.Sprintf("entry-%d", i))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// checkUploadLimit sends the length first so the server can refuse the upload
// without the test allocating or sending a full-size file.
func (r registryAPI) checkUploadLimit(ctx context.Context, t *testing.T, limit int64) {
	t.Helper()
	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		r.env.URL+r.base+"/uploads",
		io.LimitReader(rand.Reader, limit+1),
	)
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = limit + 1
	req.Header.Set("Expect", "100-continue")
	req.Header.Set("Authorization", "Bearer "+r.env.TokenA())
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := r.env.BrowserClient(t).Do(req)
	if err != nil {
		t.Fatal(err)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if closeErr := resp.Body.Close(); closeErr != nil {
		t.Error(closeErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusRequestEntityTooLarge ||
		!strings.Contains(string(body), fmt.Sprintf("at most %d bytes", limit)) {
		t.Fatalf("upload: %d %s, want 413 with %d bytes", resp.StatusCode, body, limit)
	}
}
