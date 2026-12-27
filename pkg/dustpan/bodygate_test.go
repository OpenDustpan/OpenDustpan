package dustpan_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/bodygate"
	"opendustpan.org/opendustpan/internal/sqlitetest"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// newGateFixture returns a server whose body budget holds one streaming
// OpenTofu upload plus 1 MiB, so a second large body does not fit while the
// first runs.
func newGateFixture(t *testing.T) fixture {
	t.Helper()

	authn, err := identity.NewStaticToken("admin", adminToken)
	if err != nil {
		t.Fatalf("authenticator: %v", err)
	}

	return newBudgetFixture(t, authn, bodygate.StreamCost+1<<20)
}

// newBudgetFixture returns a server with a body budget of budget bytes.
func newBudgetFixture(t *testing.T, authn identity.Authenticator, budget int64) fixture {
	t.Helper()

	st, err := sqlite.Open(t.Context(), sqlitetest.Path(t))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	blobs, err := fs.Open(filepath.Join(t.TempDir(), "blobs"))
	if err != nil {
		t.Fatalf("open blob store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := blobs.Close(); closeErr != nil {
			t.Errorf("close blob store: %v", closeErr)
		}
	})

	wrapper, err := secret.NewBuiltinWrapper([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("key wrapper: %v", err)
	}

	srv, err := dustpan.NewServer(
		dustpan.WithInstallation(installationName),
		dustpan.WithNamespaceStore(st),
		dustpan.WithStackStore(st),
		dustpan.WithUpdateStore(st),
		dustpan.WithCheckpointStore(st),
		dustpan.WithEventStore(st),
		dustpan.WithSecretKeyStore(st),
		dustpan.WithSecretWrapper(wrapper),
		dustpan.WithWorkspaceStore(st),
		dustpan.WithStateStore(st),
		dustpan.WithBlobStore(blobs),
		dustpan.WithInventoryReader(st),
		dustpan.WithAuthenticator(authn),
		dustpan.WithSettings(st.SettingStore(), access.SettingDeclarations(), nil),
		dustpan.WithMaxBodyBytesInFlight(budget),
		dustpan.WithClock(func() time.Time { return time.Date(2026, time.October, 8, 21, 0, 0, 0, time.UTC) }),
	)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	ts := httptest.NewServer(startedHandler(t, srv))
	t.Cleanup(ts.Close)

	return fixture{store: st, server: ts, srv: srv}
}

// gateCreateBody returns a valid state version create body padded with
// trailing spaces to a declared Content-Length of size bytes.
func gateCreateBody(size int) string {
	body := `{"data":{"type":"state-versions","attributes":{` +
		`"serial":1,"lineage":"l1","md5":"d41d8cd98f00b204e9800998ecf8427e"}}}`

	return body + strings.Repeat(" ", size-len(body))
}

// postRaw sends one request with a Bearer token and a body reader, and
// returns its status, headers and body.
func postRaw(
	t *testing.T, client *http.Client, url, token, body string,
) (int, http.Header, string) {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}

	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/vnd.api+json")

	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("post %s: %v", url, err)
	}

	data, err := io.ReadAll(resp.Body)
	if closeErr := resp.Body.Close(); closeErr != nil {
		t.Fatalf("close body: %v", closeErr)
	}

	if err != nil {
		t.Fatalf("read body: %v", err)
	}

	return resp.StatusCode, resp.Header, string(data)
}

// TestSharedBodyGateAcrossAdapters proves one gate serves both OpenTofu
// adapters: while an http backend write holds StreamCost, because that many
// bytes arrived, a TFE state version create with a declared length of 2 MiB
// answers 503 with Retry-After. After the write ends, the create runs past
// the gate again.
func TestSharedBodyGateAcrossAdapters(t *testing.T) {
	t.Parallel()

	f := newGateFixture(t)
	f.createNamespace(t, "acme", installationName)

	name, err := workspace.ParseName("web")
	if err != nil {
		t.Fatalf("parse workspace name: %v", err)
	}

	ws, err := f.srv.Workspaces().Create(
		t.Context(), workspace.Ref{Namespace: "acme", Name: name}, placeWorkspace(t, f.store, "acme"),
	)
	if err != nil {
		t.Fatalf("create workspace: %v", err)
	}

	locked, err := f.srv.Workspaces().Lock(t.Context(), ws.ID, "admin", "apply")
	if err != nil {
		t.Fatalf("lock workspace: %v", err)
	}

	create := gateCreateBody(2 << 20)
	target := "/api/v2/workspaces/" + ws.ID.String() + "/state-versions"

	write := budgetRoute{
		routeCase{"", http.MethodPost, "/tofu/state/acme/web?ID=" + locked.Lock.ID}, "Bearer " + adminToken,
	}
	reads, end, done := make(chan struct{}), make(chan struct{}), make(chan struct{})

	go func() {
		defer close(done)

		write.serve(t, f, &blockedBody{left: bodygate.StreamCost, reads: reads, end: end}, "")
	}()

	select {
	case <-reads:
	case <-done:
		t.Fatal("the http backend write ended before its body")
	}

	status, header, _ := postRaw(t, f.server.Client(), f.server.URL+target, adminToken, create)
	if status != http.StatusServiceUnavailable || header.Get("Retry-After") != "1" {
		t.Errorf("create during the write = %d, Retry-After %q, want 503 and 1", status, header.Get("Retry-After"))
	}

	close(end)
	<-done

	status, _, body := postRaw(t, f.server.Client(), f.server.URL+target, adminToken, create)
	if status != http.StatusCreated {
		t.Errorf("create after the write = %d, want 201: %s", status, body)
	}
}
