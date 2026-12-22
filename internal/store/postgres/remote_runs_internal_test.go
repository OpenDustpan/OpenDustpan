package postgres

import (
	"crypto/sha256"
	"os"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/pgtest"
	"opendustpan.org/opendustpan/internal/remoterun"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/internal/token"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// Layers: the statement InsertRemoteRun, the foreign key of the version and the
// workspace, and the statement FinishConfigVersion. The test sends a run of
// workspace B with the version of workspace A straight to each of the first
// two, and a second upload straight to the third, with no check of the adapter.
func TestRemoteRunStatementsRefuseAlone(t *testing.T) {
	t.Parallel()

	base := os.Getenv(membershipURLEnv)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL test", membershipURLEnv)
	}

	st, err := Open(t.Context(), pgtest.MigratedURL(t, base))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(st.Close)

	seedPendingVersion(t, st)

	finish := func(body string) int64 {
		sum := sha256.Sum256([]byte(body))

		rows, finishErr := st.queries.FinishConfigVersion(t.Context(), db.FinishConfigVersionParams{
			State: string(remoterun.ConfigUploaded), BodySha256: sum[:], UploadedAtMs: 1, FileSet: body, Reason: "",
			ID: "cv-a",
		})
		if finishErr != nil {
			t.Fatalf("finish configuration version: %v", finishErr)
		}

		return rows
	}

	if first, second := finish("one"), finish("two"); first != 1 || second != 0 {
		t.Errorf("rows of the first and the second upload = %d and %d, want 1 and 0", first, second)
	}

	insert := func(ws string) int64 {
		rows, insertErr := st.queries.InsertRemoteRun(t.Context(), db.InsertRemoteRunParams{
			ID:                     "run-" + ws,
			CreatedBy:              "ada",
			CreatedAtMs:            1,
			Message:                "",
			ConfigurationVersionID: "cv-a",
			WorkspaceID:            ws,
		})
		if insertErr != nil {
			t.Fatalf("insert run of %s: %v", ws, insertErr)
		}

		return rows
	}

	if own, other := insert("ws-a"), insert("ws-b"); own != 1 || other != 0 {
		t.Errorf("rows of a run of workspace A and of B = %d and %d, want 1 and 0", own, other)
	}

	_, err = st.pool.Exec(t.Context(), `INSERT INTO remote_runs
		(id, workspace_id, configuration_version_id, created_by, created_at_ms, message)
		VALUES ('run-raw', 'ws-b', 'cv-a', 'ada', 1, '')`)
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "foreign key") {
		t.Errorf("raw insert of a run of workspace B = %v, want a foreign key error", err)
	}
}

// seedPendingVersion stores the workspaces ws-a and ws-b, and the pending
// version cv-a of ws-a.
func seedPendingVersion(t *testing.T, st *Store) {
	t.Helper()

	ns := namespace.Namespace{
		ID:                  namespace.NewID(),
		CreatedAt:           time.UnixMilli(1_700_000_000_000).UTC(),
		Name:                "acme",
		PrimaryInstallation: "local",
		FailoverVersion:     1,
		Overrides:           namespace.Overrides{Forced: false, Unlocked: false},
	}
	if err := st.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	for _, name := range []string{"a", "b"} {
		w := workspace.Workspace{
			NamespaceID:  ns.ID,
			CreatedAt:    ns.CreatedAt,
			UpdatedAt:    ns.CreatedAt,
			LastRelease:  workspace.NoRelease(),
			Lock:         workspace.Lock{TokenID: "", JobID: "", LockedAt: time.Time{}, ID: "", Holder: "", Reason: ""},
			InCollection: false,
			Overrides:    ns.Overrides,
			Origin:       identity.StateOrigin{Job: "", Commit: ""},
			ID: workspace.ID(
				"ws-" + name,
			),
			Ref:      workspace.Ref{Namespace: ns.Name, Name: workspace.Name(name)},
			Revision: 1,
		}
		if createErr := st.CreateWorkspace(t.Context(), w, ns.Fence()); createErr != nil {
			t.Fatalf("create workspace: %v", createErr)
		}
	}

	capability, err := token.New()
	if err != nil {
		t.Fatalf("new token: %v", err)
	}

	err = st.CreateConfigVersion(t.Context(), remoterun.ConfigVersion{
		CreatedAt: ns.CreatedAt, UploadExpiresAt: ns.CreatedAt.Add(time.Minute), UploadedAt: time.Time{},
		Upload: capability.Digest(), Body: [sha256.Size]byte{}, ID: "cv-a", Workspace: "ws-a", CreatedBy: "ada",
		Status: remoterun.ConfigPending, FileSet: "", Reason: "", Speculative: true,
	}, ns.Fence())
	if err != nil {
		t.Fatalf("create configuration version: %v", err)
	}
}
