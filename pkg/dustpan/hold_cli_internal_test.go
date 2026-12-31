package dustpan

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/placementtest"
	"opendustpan.org/opendustpan/internal/sqlitetest"
	"opendustpan.org/opendustpan/pkg/workspace"
)

const holdCLIUnit = "ws-cli"

// TestMountedCLIReleaseHold goes through the binary's command table, stdin,
// the server's ordinary mux and the real SQLite commit.
func TestMountedCLIReleaseHold(t *testing.T) {
	t.Parallel()
	dir := buildHoldCLI(t)
	path := sqlitetest.Path(t)
	st, err := OpenStore(t.Context(), "sqlite:"+path, WithStoreInsecureTransport())
	if err != nil {
		t.Fatal(err)
	}
	srv, _ := holdHTTPServer(t, st)
	ns := createNamespaceOverHTTP(t, srv, st, "acme")
	// Keep the binary arguments constant. Place the fixture through the same
	// store transaction that the workspace service calls after allocating an ID.
	placed, ok := st.StorePorts.(workspace.PlacedStore)
	if !ok {
		t.Fatal("missing placement store")
	}
	var ws workspace.Workspace
	ws.Ref, ws.ID, ws.NamespaceID = workspace.Ref{Namespace: ns.Name, Name: "web"}, holdCLIUnit, ns.ID
	ws.CreatedAt, ws.UpdatedAt, ws.Revision = ns.CreatedAt, ns.CreatedAt, 1
	placement := placementtest.Workspace(t, st, ns.Fence())
	placement.Entry.At = ns.CreatedAt
	if err = placed.CreateWorkspacePlaced(t.Context(), ws, placement, ns.Fence()); err != nil {
		t.Fatal(err)
	}
	before := seedHoldHTTPState(t, srv.workspaces, ws.ID)
	seedCLIHold(t, path)
	listener := httptest.NewServer(srv.Handler())
	defer listener.Close()
	confirmCLIHold(t, dir, listener.URL)
	req := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodGet,
		"/api/dustpan/v1/namespaces/acme/units/"+ws.ID.String()+"/change-hold",
		http.NoBody,
	)
	req.Header.Set("Authorization", "Bearer "+holdPersonalKey("a"))
	req.RemoteAddr = "127.0.0.1:12345"
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"changeHolds":[]`) {
		t.Fatalf("expected no remaining holds, status %d", rec.Code)
	}
	after, err := st.CurrentStateVersion(t.Context(), ws.ID)
	if err != nil || after.Lineage == before.Lineage || after.FenceBy != "user:al" || !after.Sealed {
		t.Fatalf("missing release fence: %v", err)
	}
	checkHoldHTTPAudit(t, st, ws.ID)
}

func seedCLIHold(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+path+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if closeErr := db.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	}()
	if _, err = db.ExecContext(t.Context(), seedHTTPHold); err != nil {
		t.Fatal(err)
	}
}

func buildHoldCLI(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	build := exec.CommandContext(t.Context(), "go", "install", "../../cmd/opendustpan")
	build.Env = append(os.Environ(), "GOBIN="+dir)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build CLI: %v\n%s", err, out)
	}
	return dir
}

func confirmCLIHold(t *testing.T, dir, server string) {
	t.Helper()
	const reason = "operator checked resources"
	cmd := exec.CommandContext(
		t.Context(),
		"./opendustpan",
		"units",
		"release-hold",
		"--namespace",
		"acme",
		holdCLIUnit,
		"--reason",
		reason,
	)
	cmd.Dir = dir
	cmd.Env = []string{"DUSTPAN_SERVER=" + server, "DUSTPAN_ADMIN_TOKEN=" + holdPersonalKey("a")}
	cmd.Stdin = strings.NewReader("yes\n")
	out, err := cmd.CombinedOutput()
	text := string(out)
	if strings.Contains(text, holdPersonalKey("a")) || strings.Contains(text, reason) {
		t.Fatal("CLI exposed token or reason")
	}
	if err != nil || !strings.Contains(text, "job-lost") || !strings.Contains(text, "Type yes") {
		t.Fatalf("release: %v, output %q", err, text)
	}
}
