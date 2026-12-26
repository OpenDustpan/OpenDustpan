package postgres

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/pgtest"
	"opendustpan.org/opendustpan/internal/remoterun"
	"opendustpan.org/opendustpan/internal/remoterun/remoteruntest"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/internal/token"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// Layers: the statements InsertRemoteRun, FinishConfigVersion and EndRemoteRun,
// and the foreign key of the version and the workspace. The test sends each
// hostile write straight to its layer, with no check of the adapter: a run of a
// version that waits, a run of workspace B with the version of workspace A, a
// second upload and a second end.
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

	if rows := insertRun(t, st, "ws-a"); rows != 0 {
		t.Errorf("rows of a run of a version that waits = %d, want 0", rows)
	}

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

	if own, other := insertRun(t, st, "ws-a"), insertRun(t, st, "ws-b"); own != 1 || other != 0 {
		t.Errorf("rows of a run of workspace A and of B = %d and %d, want 1 and 0", own, other)
	}

	_, err = st.pool.Exec(t.Context(), `INSERT INTO remote_runs
		(id, workspace_id, configuration_version_id, created_by, created_at_ms, message)
		VALUES ('run-raw', 'ws-b', 'cv-a', 'ada', 1, '')`)
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "foreign key") {
		t.Errorf("raw insert of a run of workspace B = %v, want a foreign key error", err)
	}
}

// Layer: the statement EndRemoteRun, with no check of the adapter.
func TestEndRemoteRunStatementKeepsTheFirstEnd(t *testing.T) {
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

	sum := sha256.Sum256([]byte("one"))

	_, err = st.queries.FinishConfigVersion(t.Context(), db.FinishConfigVersionParams{
		State: string(
			remoterun.ConfigUploaded,
		),
		BodySha256:   sum[:],
		UploadedAtMs: 1,
		FileSet:      "one",
		Reason:       "",
		ID:           "cv-a",
	})
	if err != nil {
		t.Fatalf("finish configuration version: %v", err)
	}

	if rows := insertRun(t, st, "ws-a"); rows != 1 {
		t.Fatalf("rows of the run = %d, want 1", rows)
	}

	end := func(reason string) int64 {
		rows, endErr := st.queries.EndRemoteRun(t.Context(), db.EndRemoteRunParams{
			EndState: string(remoterun.Errored), Reason: reason, EndedAtMs: 1, ID: "run-ws-a", JobID: "job-ws-a",
		})
		if endErr != nil {
			t.Fatalf("end run: %v", endErr)
		}

		return rows
	}

	if first, second := end("one"), end("two"); first != 1 || second != 0 {
		t.Errorf("rows of the first and the second end = %d and %d, want 1 and 0", first, second)
	}
}

// insertRun sends a run of cv-a in the workspace ws straight to the statement,
// and returns the count of the new rows.
func insertRun(t *testing.T, st *Store, ws string) int64 {
	t.Helper()

	rows, err := st.queries.InsertRemoteRun(t.Context(), db.InsertRemoteRunParams{
		ID:                     "run-" + ws,
		CreatedBy:              "ada",
		CreatedAtMs:            1,
		Message:                "",
		ConfigurationVersionID: "cv-a",
		WorkspaceID:            ws,
	})
	if err != nil {
		t.Fatalf("insert run of %s: %v", ws, err)
	}

	return rows
}

// Layer: the count of the changed rows in FinishConfigUpload. The trigger makes
// the update change no row, as a lost lock would. The upload must not answer that
// it took the version.
func TestUploadThatChangesNoRowIsDenied(t *testing.T) {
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

	capability := seedPendingVersion(t, st)

	for _, statement := range []string{
		`CREATE FUNCTION lose_upload() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RETURN NULL; END'`,
		`CREATE TRIGGER lose_upload BEFORE UPDATE ON configuration_versions
			FOR EACH ROW EXECUTE FUNCTION lose_upload()`,
	} {
		if _, execErr := st.pool.Exec(t.Context(), statement); execErr != nil {
			t.Fatalf("make the trigger: %v", execErr)
		}
	}

	sum := sha256.Sum256([]byte("content"))

	_, uploadErr := st.FinishConfigUpload(t.Context(), remoterun.Upload{
		At: time.UnixMilli(1_700_000_000_000), Capability: capability, Body: sum, ID: "cv-a",
		FileSet: fmt.Sprintf("sha256:%x", sum), Reason: "",
	}, namespace.Fence{Namespace: "acme", FailoverVersion: 1})
	if !errors.Is(uploadErr, remoterun.ErrUploadDenied) {
		t.Errorf("upload that changes no row = %v, want ErrUploadDenied", uploadErr)
	}
}

// Layer: the checks of the schema. The test sends each row straight to the
// database, as a damaged backup does.
func TestRemoteRunSchemaRefuses(t *testing.T) {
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

	const run = `INSERT INTO remote_runs
		(id, workspace_id, configuration_version_id, created_by, created_at_ms, message)
		VALUES ('run-a', 'ws-a', 'cv-a', 'ada', 1, '')`

	if _, runErr := st.pool.Exec(t.Context(), run); runErr != nil {
		t.Fatalf("insert run: %v", runErr)
	}

	for name, statement := range remoteruntest.SchemaViolations() {
		if _, refused := st.pool.Exec(t.Context(), statement); !isCheckViolation(refused) {
			t.Errorf("%s = %v, want a check violation", name, refused)
		}
	}

	const end = `UPDATE configuration_versions SET upload_expires_at_ms = 0`

	if _, endErr := st.pool.Exec(t.Context(), end); endErr != nil {
		t.Errorf("end of a capability: %v", endErr)
	}
}

// seedPendingVersion stores the workspaces ws-a and ws-b, and the pending
// version cv-a of ws-a. It returns the upload capability.
func seedPendingVersion(t *testing.T, st *Store) token.Token {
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

	return capability
}
