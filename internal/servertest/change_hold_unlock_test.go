package servertest_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/servertest"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// TestForceUnlockOnHeldWorkspace sends both protocols to one workspace.
// The hold opens after the writer takes the lock. Only the writer can
// release that lock without a reason, with an ordinary UNLOCK.
func TestForceUnlockOnHeldWorkspace(t *testing.T) {
	t.Parallel()

	h := newRoundTripHarness(t, traceOff, dustpan.WithPublicURL(publicURL))
	id := h.createWorkspace("web")
	writer := h.storedTokens()[0]
	target := h.cluster.URL(0) + "/tofu/state/acme/web"
	body := tofuLock("first")
	if code, _ := h.send("LOCK", target, basic(writer), body); code != http.StatusOK {
		t.Fatalf("LOCK = %d, want 200", code)
	}

	conn, err := pgx.Connect(t.Context(), h.cluster.SchemaURL())
	if err != nil {
		t.Fatal("cannot connect to the test schema")
	}
	defer closeTestConn(t, conn, "hold")

	if _, err := conn.Exec(t.Context(), storetest.OpenHoldStatement(id)); err != nil {
		t.Fatalf("open hold: %v", err)
	}

	force := "/api/v2/workspaces/" + id + "/actions/force-unlock"
	h.token = writer
	denied := h.call(http.MethodPost, force, "", http.StatusForbidden)
	if strings.Contains(denied, "release-hold") {
		t.Fatal("the denied request disclosed the hold")
	}

	h.token = ""
	tfe := h.call(http.MethodPost, force, "", http.StatusConflict)
	code, backend := h.send("UNLOCK", target, basic(servertest.Token), body)
	if code != http.StatusConflict {
		t.Fatalf("forced UNLOCK = %d, want 409", code)
	}

	command := "opendustpan units release-hold --namespace acme " + id + " --reason TEXT"
	for name, answer := range map[string]string{"TFE": tfe, "HTTP": backend} {
		if !strings.Contains(answer, command) || strings.Contains(answer, "job-lost") {
			t.Fatalf("%s = %q, want %q without the job ID", name, answer, command)
		}
	}

	if code, _ := h.send("UNLOCK", target, basic(writer), body); code != http.StatusOK {
		t.Fatalf("ordinary UNLOCK = %d, want 200", code)
	}

	free := h.call(http.MethodPost, force, "", http.StatusConflict)
	if !strings.Contains(free, command) {
		t.Fatalf("force-unlock after ordinary unlock = %q, want %q", free, command)
	}
}
