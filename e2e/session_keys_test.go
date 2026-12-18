//go:build e2e

package e2e_test

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
)

// sessionKeysPath is the read of the session key ring.
const sessionKeysPath = "/api/dustpan/v1/session-keys"

// ringKeyDoc is one version of the ring.
type ringKeyDoc struct {
	KeyID string `json:"id"`
	State string `json:"state"`
}

// ringRotationDoc is the part of the rotation values that the steps read.
type ringRotationDoc struct {
	PeriodLayer string `json:"periodLayer"`
	PeriodDays  int    `json:"periodDays"`
}

// ringDoc is the part of the ring that the steps read.
type ringDoc struct {
	Keys     []ringKeyDoc    `json:"keys"`
	Purposes []string        `json:"purposes"`
	Rotation ringRotationDoc `json:"rotation"`
}

// readRing reads the ring of the server at base and fails t on a status other
// than 200.
func readRing(t *testing.T, base string) ringDoc {
	t.Helper()

	status, body := get(t, base, sessionKeysPath)
	if status != http.StatusOK {
		t.Fatalf("GET %s = %d, want 200 (%s)", sessionKeysPath, status, body)
	}

	var doc ringDoc
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("decode the ring %q: %v", body, err)
	}

	return doc
}

// keyIDs returns the key IDs of doc.
func keyIDs(doc ringDoc) []string {
	out := make([]string, 0, len(doc.Keys))
	for i := range doc.Keys {
		out = append(out, doc.Keys[i].KeyID)
	}

	return out
}

// TestSessionKeys runs the steps of the guide of the session keys against the
// real binary on SQLite: the read of the ring and of its setting, a rotation,
// a refused rotation, and a backup and a restore through the API, after which
// the server makes a new ring and records it.
func TestSessionKeys(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" {
		t.Skipf("the session key steps need Linux, not %s", runtime.GOOS)
	}

	t.Cleanup(http.DefaultClient.CloseIdleConnections)

	bin := e2e.BuildBinaryWithVersion(t.Context(), t, t.TempDir(), "")
	server := startProduction(t, bin, t.TempDir(), filepath.Join(t.TempDir(), "backups"))

	defer server.stop(t)

	before := sessionKeysReadAndRotate(t, server.url)

	// A backup and a restore through the API make a new ring.
	out, err := runBinary(t, bin, "backup", "--server", server.url)
	if err != nil {
		t.Fatalf("opendustpan backup: %v\n%s", err, out)
	}

	restoreID := startRestore(t, server, backupIDOf(t, out))
	waitProductionRestoreSucceeded(t, server, restoreID)

	waitNewRing(t, server.url, before)

	if status, body := get(t, server.url, "/api/audit/entries?organization=@server"); status != http.StatusOK ||
		!strings.Contains(body, "session:key-added") || !strings.Contains(body, `"restore"`) {
		t.Fatalf("audit entries = %d, want session:key-added with the cause restore (%s)", status, body)
	}
}

// sessionKeysReadAndRotate reads the ring and its setting, refuses a rotation
// with no reason, rotates, and returns the key IDs after the rotation.
func sessionKeysReadAndRotate(t *testing.T, base string) []string {
	t.Helper()

	// Read the ring: one version that seals, the default period.
	first := readRing(t, base)
	if len(first.Keys) != 1 || first.Keys[0].State != "sealing" || first.Rotation.PeriodDays != 30 ||
		first.Rotation.PeriodLayer != "default" || !slices.Contains(first.Purposes, "opendustpan plugin-download-url v1") {
		t.Fatalf("ring = %+v, want one sealing version, 30 days from the default and the purpose", first)
	}

	// The settings resource shows the period.
	if status, body := get(t, base, "/api/dustpan/v1/settings"); status != http.StatusOK ||
		!strings.Contains(body, "session.keyRotationDays") {
		t.Fatalf("GET settings = %d, want 200 with session.keyRotationDays (%s)", status, body)
	}

	// A rotation with no reason changes nothing.
	if status, body := post(t, base, sessionKeysPath+"/rotate", `{"reason":""}`); status !=
		http.StatusBadRequest || !strings.Contains(body, "session.reason-required") {
		t.Fatalf("rotate with no reason = %d, want 400 session.reason-required (%s)", status, body)
	}

	// A rotation adds a version that waits to seal.
	if status, body := post(t, base, sessionKeysPath+"/rotate", `{"reason":"e2e rotation"}`); status !=
		http.StatusOK {
		t.Fatalf("rotate = %d, want 200 (%s)", status, body)
	}

	ids := keyIDs(readRing(t, base))
	if len(ids) != 2 {
		t.Fatalf("keys after a rotation = %v, want 2", ids)
	}

	return ids
}

// waitNewRing waits up to two reload intervals until the ring of the server
// lists no key ID of before and has a version that seals.
func waitNewRing(t *testing.T, base string, before []string) {
	t.Helper()

	deadline := time.Now().Add(2 * time.Minute)

	for {
		status, body := get(t, base, sessionKeysPath)
		if status == http.StatusOK {
			var doc ringDoc
			if err := json.Unmarshal([]byte(body), &doc); err == nil && len(doc.Keys) > 0 &&
				!slices.ContainsFunc(keyIDs(doc), func(id string) bool { return slices.Contains(before, id) }) {
				return
			}
		}

		if time.Now().After(deadline) {
			t.Fatalf("the ring after the restore = %d %s, want no key ID of %v", status, body, before)
		}

		select {
		case <-t.Context().Done():
			t.Fatalf("wait for the new ring: %v", t.Context().Err())
		case <-time.After(time.Second):
		}
	}
}
