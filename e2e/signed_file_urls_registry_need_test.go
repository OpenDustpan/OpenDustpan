//go:build e2e

package e2e_test

import (
	"bytes"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/internal/registry/pgpfixture"
)

// TestRegistrySignedURLOnAnotherProcess signs a provider file URL on one
// server process and downloads the file from another process of the same
// PostgreSQL database. Both processes read one session key ring, so the
// second process accepts the URL. A changed URL and an unknown format get
// 403 registry.signature-invalid on the second process.
func TestRegistrySignedURLOnAnotherProcess(t *testing.T) {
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
		if store != e2e.StorePostgres {
			continue
		}

		t.Run(string(store), func(t *testing.T) {
			t.Parallel()
			checkSignedURLOnPeer(t, store)
		})
	}
}

func checkSignedURLOnPeer(t *testing.T, store e2e.Store) {
	t.Helper()

	ctx := t.Context()
	protocol := e2e.NoCLI()
	protocol.Tool = e2e.ToolTofu
	signer := e2e.NewEnvOverTLS(ctx, t, protocol, store)
	peer := signer.StartPeer(ctx, t, e2e.BuildCurrentBinary(ctx, t, t.TempDir()))

	api := pluginAPI(signer)
	key := pgpfixture.NewSignerAt(t, time.Date(2025, time.January, 1, 0, 0, 0, 0, time.UTC))
	api.addKey(ctx, t, key)

	p := buildProvider(t, key, "1.0.0")
	if got := api.publish(ctx, t, p, p.asBuilt()); got.Status != http.StatusOK {
		t.Fatalf("publish = %d", got.Status)
	}

	path := processArchivePath(t, signer, p)

	got := peerFile(t, peer, signer.Host(), path)
	if got.status != http.StatusOK || !bytes.Equal(got.body, p.archive) {
		t.Fatalf("the peer answered %d for a URL of the other process, want 200 and the archive", got.status)
	}

	u, err := url.Parse(path)
	if err != nil {
		t.Fatal(err)
	}

	changed := u.Query()
	changed.Set("sig", "rf1."+strings.Repeat("A", 43))

	unknown := u.Query()
	unknown.Set("v", "2")

	for name, target := range map[string]string{
		"a changed signature": u.Path + "?" + changed.Encode(),
		"an unknown format":   u.Path + "?" + unknown.Encode(),
	} {
		refused := peerFile(t, peer, signer.Host(), target)
		if refused.status != http.StatusForbidden ||
			!strings.Contains(string(refused.body), "registry.signature-invalid") {
			t.Fatalf("%s: the peer answered %d %s, want 403 registry.signature-invalid",
				name, refused.status, refused.body)
		}
	}

	denied := 0

	entries := readProcessAudit(t, peer)
	for i := range entries {
		if entries[i].Subject == "registry-signed-url" && entries[i].Outcome == "denied" {
			denied++
		}
	}

	if denied == 0 {
		t.Fatal("no denied audit entry of the signed URL check")
	}
}

// peerAnswer is the status and the body of one file request.
type peerAnswer struct {
	status int
	body   []byte
}

// peerFile fetches the signed file target from the process of env, with no
// credential and with the public host of the installation, as OpenTofu does.
func peerFile(t *testing.T, env *e2e.Env, host, target string) peerAnswer {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, env.URL+target, http.NoBody)
	if err != nil {
		t.Fatal("cannot build the file request")
	}

	req.Host = host

	resp, err := env.BrowserClient(t).Do(req)
	if err != nil {
		t.Fatal("file request failed")
	}

	body, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()

	if readErr != nil || closeErr != nil {
		t.Fatal("cannot read the file answer")
	}

	return peerAnswer{status: resp.StatusCode, body: body}
}
