package servertest_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/servertest"
	"opendustpan.org/opendustpan/internal/stucktest"
	"opendustpan.org/opendustpan/pkg/backup"
	blobfs "opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// TestRestoreEndsSessionsOnEveryInstance proves that no instance takes a
// session from before a restore: also not the instance that did not run the
// restore and that used the session just before it.
func TestRestoreEndsSessionsOnEveryInstance(t *testing.T) {
	t.Parallel()

	target, err := blobfs.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open backup target: %v", err)
	}

	c := servertest.Start(t, 2, dustpan.WithBackupTarget(target, "test"), dustpan.WithPublicURL(publicURL))
	secret := startStoredSession(t, c)

	id := startBackup(t, c, 0)
	if got := waitSessionBackup(t, c, id); got.State != string(backup.StateSucceeded) {
		t.Fatalf("backup ended %q (%s), want succeeded", got.State, got.Error)
	}

	for i := range 2 {
		if got := preferencesStatus(t, c, i, secret); got != http.StatusOK {
			t.Fatalf("instance %d takes the session before the restore with status %d, want %d", i, got, http.StatusOK)
		}
	}

	if got := runRestore(t, c, id); got.State != string(backup.RestoreSucceeded) {
		t.Fatalf("restore ended %q (%s), want succeeded", got.State, got.Error)
	}

	for i := range 2 {
		if got := preferencesStatus(t, c, i, secret); got != http.StatusUnauthorized {
			t.Errorf("instance %d answers the session after the restore with status %d, want %d", i, got,
				http.StatusUnauthorized)
		}
	}
}

// waitSessionBackup polls the backup id on the instance 0 until it ends, and
// returns its last status.
func waitSessionBackup(t *testing.T, c *servertest.Cluster, id string) backupStatus {
	t.Helper()

	ctx, cancel := stucktest.Start(t).Context()
	defer cancel()

	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()

	for {
		got := readBackup(t, c, 0, id)
		if got.State != string(backup.StateRunning) {
			return got
		}

		select {
		case <-ctx.Done():
			t.Fatalf("wait for the backup %s, now %q: %v", id, got.State, ctx.Err())
		case <-tick.C:
		}
	}
}

// startStoredSession makes a person with a console session and returns the
// secret of the session.
func startStoredSession(t *testing.T, c *servertest.Cluster) session.Secret {
	t.Helper()

	status, body := c.Do(t, 0, http.MethodPost, "/api/server/principals", `{"subject":"corp:restore","kind":"person"}`)

	var person struct {
		ID string `json:"id"`
	}

	if err := json.Unmarshal([]byte(body), &person); err != nil || status != http.StatusCreated {
		t.Fatalf("create the person: status %d, %v, body %s", status, err, body)
	}

	sessions, err := session.NewSessions(
		session.SessionsConfig{Store: c.Store(t, 0), Providers: nil, Inactivity: nil, Now: nil},
	)
	if err != nil {
		t.Fatalf("sessions: %v", err)
	}

	now := sessions.Now()

	entry := storetest.ServerChange(now, person.ID)
	entry.Action = "session:start"

	_, secret, err := sessions.Start(t.Context(), entry, session.Start{
		AuthTime: now, PrincipalID: person.ID, Provider: "corp", SourceIP: "192.0.2.1", UserAgent: "test",
		Generation: 0, Reason: "", Stored: false, Alert: nil,
	})
	if err != nil {
		t.Fatalf("start the session: %v", err)
	}

	return secret
}

// preferencesStatus reads the preferences of the person of the session on the
// instance i and returns the status.
func preferencesStatus(t *testing.T, c *servertest.Cluster, i int, secret session.Secret) int {
	t.Helper()

	url := c.URL(i) + "/api/dustpan/v1/me/preferences"

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, http.NoBody)
	if err != nil {
		t.Fatalf("make the request: %v", err)
	}

	req.Header.Set("Cookie", "__Host-dustpan_session="+secret.Reveal())
	req.Header.Set("Sec-Fetch-Site", "same-origin")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("send the request: %v", err)
	}

	if err := resp.Body.Close(); err != nil {
		t.Errorf("close the body: %v", err)
	}

	return resp.StatusCode
}
