package servertest_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/servertest"
	"opendustpan.org/opendustpan/internal/stucktest"
	"opendustpan.org/opendustpan/pkg/backup"
	blobfs "opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/dustpan"
)

// tofuState returns a small OpenTofu state with serial and lineage.
func tofuState(lineage string) string {
	return `{"version":4,"terraform_version":"1.10.0","serial":1,"lineage":"` + lineage +
		`","outputs":{"name":{"value":"` + lineage + `","type":"string"}},"resources":[],"check_results":null}`
}

// tofuDo sends one request of the OpenTofu http backend to server 0, with the
// token as the password of basic auth, as the CLI sends it.
func tofuDo(t *testing.T, c *servertest.Cluster, method, path, body string) (int, string) {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), method, c.URL(0)+path, strings.NewReader(body))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}

	req.SetBasicAuth("tofu", servertest.Token)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}

	data, readErr := io.ReadAll(resp.Body)
	if closeErr := resp.Body.Close(); closeErr != nil || readErr != nil {
		t.Fatalf("read the answer of %s %s: %v %v", method, path, readErr, closeErr)
	}

	return resp.StatusCode, string(data)
}

// writeWorkspace writes one state of workspace name with LOCK, POST ?ID= and
// UNLOCK, as the OpenTofu http backend does.
func writeWorkspace(t *testing.T, c *servertest.Cluster, name string) {
	t.Helper()

	path := "/tofu/state/acme/" + name
	lock := `{"ID":"lock-` + name + `","Operation":"OperationTypeApply","Info":"","Who":"qa","Version":"1.10.0",` +
		`"Created":"2026-11-01T00:00:00Z","Path":""}`

	for _, step := range []struct{ method, path, body string }{
		{method: "LOCK", path: path, body: lock},
		{method: http.MethodPost, path: path + "?ID=lock-" + name, body: tofuState(name)},
		{method: "UNLOCK", path: path, body: lock},
	} {
		if status, body := tofuDo(t, c, step.method, step.path, step.body); status != http.StatusOK {
			t.Fatalf("%s %s: status %d, body %s", step.method, step.path, status, body)
		}
	}
}

// stateBlobs returns the keys of the sealed state blobs in the blob
// directory of the cluster, relative to it, in order. It fails the test when
// the directory does not hold want of them.
func stateBlobs(t *testing.T, root *os.Root, want int) []string {
	t.Helper()

	out := make([]string, 0, want)

	err := fs.WalkDir(root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if !d.IsDir() && strings.Contains(path, "/tofu/") {
			out = append(out, path)
		}

		return nil
	})
	if err != nil {
		t.Fatalf("walk the blob directory: %v", err)
	}

	if len(out) != want {
		t.Fatalf("state blobs = %v, want %d", out, want)
	}

	slices.Sort(out)

	return out
}

// restoreWarningDoc is one warning of a restore answer.
type restoreWarningDoc struct {
	Code string `json:"code"`
}

// findingsDoc is what the backup before a restore found at the live blobs.
type findingsDoc struct {
	Named   int       `json:"named"`
	Missing int       `json:"missing"`
	Damaged int       `json:"damaged"`
	Keys    []string  `json:"keys"`
	Files   []fileDoc `json:"files"`
}

// fileDoc is one missing or damaged live file.
type fileDoc struct {
	Kind      string `json:"kind"`
	State     string `json:"state"`
	Reason    string `json:"reason"`
	Restored  string `json:"restoredBackup"`
	Key       string `json:"key"`
	Text      string `json:"text"`
	Namespace string `json:"namespace"`
	Unit      string `json:"unit"`
	Number    int64  `json:"number"`
}

// mustNameState checks that found names one file: the state of a workspace of
// the namespace acme at key, with the state want.
func mustNameState(t *testing.T, name string, found *findingsDoc, key, want string) {
	t.Helper()

	if found == nil || len(found.Files) != 1 {
		t.Fatalf("%s: findings = %+v, want one file", name, found)
	}

	file := found.Files[0]
	if file.Kind != string(backup.LiveFileState) || file.State != want || file.Key != key ||
		file.Namespace != "acme" || file.Unit == "" || file.Number != 1 ||
		!strings.HasPrefix(file.Text, "state of workspace "+strconv.Quote(file.Unit)+` in namespace "acme", version `) {
		t.Fatalf("%s: file = %+v, want the %s state of a workspace of acme at %s", name, file, want, key)
	}
}

// getHeld reads path on server 0 and returns the notHeld value of the answer.
func getHeld(t *testing.T, c *servertest.Cluster, path string) *findingsDoc {
	t.Helper()

	status, body := c.Do(t, 0, http.MethodGet, path, "")
	if status != http.StatusOK {
		t.Fatalf("GET %s: status %d, body %s", path, status, body)
	}

	var doc struct {
		NotHeld *findingsDoc `json:"notHeld"`
	}
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("GET %s answer %q: %v", path, body, err)
	}

	return doc.NotHeld
}

// limitDoc is the bound on missing live blobs in a restore answer.
type limitDoc struct {
	Count        int `json:"count"`
	Percent      int `json:"percent"`
	PercentAbove int `json:"percentAbove"`
}

// restoreDoc is the part of the answer of GET /api/dustpan/v1/restores/{id} that
// these tests read.
type restoreDoc struct {
	ID               string              `json:"id"`
	State            string              `json:"state"`
	PreBackupID      string              `json:"preBackupID"`
	Error            string              `json:"error"`
	Warnings         []restoreWarningDoc `json:"warnings"`
	PreBackupFound   *findingsDoc        `json:"preBackupFound"`
	NotHeld          *findingsDoc        `json:"notHeld"`
	MissingBlobLimit limitDoc            `json:"missingBlobLimit"`
	Cleanup          cleanupDoc          `json:"cleanup"`
}

// cleanupDoc is the count of cleanup tries that waited for a lock on the old
// data, with the limit.
type cleanupDoc struct {
	Deferrals int    `json:"deferrals"`
	Limit     int    `json:"limit"`
	LastWait  string `json:"lastWait"`
}

// startRestore starts a restore of backupID on server 0 and returns its ID.
func startRestore(t *testing.T, c *servertest.Cluster, backupID string) string {
	t.Helper()

	return startRestoreBody(t, c, `{"backupID":"`+backupID+`"}`)
}

// startRestoreBody starts a restore on server 0 with the request body and
// returns its ID.
func startRestoreBody(t *testing.T, c *servertest.Cluster, reqBody string) string {
	t.Helper()

	status, body := c.Do(t, 0, http.MethodPost, "/api/dustpan/v1/restores", reqBody)
	if status != http.StatusAccepted {
		t.Fatalf("start restore: status %d, body %s", status, body)
	}

	var doc restoreDoc
	if err := json.Unmarshal([]byte(body), &doc); err != nil || doc.ID == "" {
		t.Fatalf("start restore answer %q: %v", body, err)
	}

	return doc.ID
}

// runRestore restores backupID on server 0 and returns the ended restore.
func runRestore(t *testing.T, c *servertest.Cluster, backupID string) restoreDoc {
	t.Helper()

	return waitRestoreEnd(t, c, startRestore(t, c, backupID), stucktest.Start(t))
}

// waitRestoreEnd waits for the restore id on server 0 to end and returns it.
// limit only ends a stuck wait.
func waitRestoreEnd(t *testing.T, c *servertest.Cluster, id string, limit stucktest.Deadline) restoreDoc {
	t.Helper()

	ctx, cancel := limit.Context()
	defer cancel()

	for ctx.Err() == nil {
		status, header, body := c.GetHeader(ctx, t, 0, "/api/dustpan/v1/restores/"+id)
		doc, delay, err := restorePoll(id, status, header, body)
		if err != nil {
			t.Fatalf("read restore %s: %v, status %d, body %s", id, err, status, body)
		}
		if delay == 0 {
			return doc
		}

		select {
		case <-ctx.Done():
			t.Fatalf("wait for restore %s: %v", id, ctx.Err())
		case <-time.After(delay):
		}
	}

	t.Fatalf("restore %s did not end in time", id)

	return restoreDoc{
		ID: id, State: "", PreBackupID: "", Error: "", Warnings: nil, PreBackupFound: nil, NotHeld: nil,
		MissingBlobLimit: limitDoc{Count: 0, Percent: 0, PercentAbove: 0},
		Cleanup:          cleanupDoc{Deferrals: 0, Limit: 0, LastWait: ""},
	}
}

var errRestorePoll = errors.New("unexpected restore response")

// restorePoll returns a zero delay only for a terminal record of this restore.
// During the swap, only the documented database gap permits another GET.
func restorePoll(id string, status int, header http.Header, body string) (restoreDoc, time.Duration, error) {
	var doc restoreDoc
	if status == http.StatusServiceUnavailable && slices.Equal(header.Values("Retry-After"), []string{"5"}) {
		var problem struct {
			Code string `json:"errorCode"`
		}
		if json.Unmarshal([]byte(body), &problem) == nil && problem.Code == "namespace.unavailable" {
			return doc, 5 * time.Second, nil
		}
	}
	if status != http.StatusOK {
		return doc, 0, errRestorePoll
	}
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		return doc, 0, fmt.Errorf("decode restore: %w", err)
	}
	if doc.ID != id {
		return doc, 0, fmt.Errorf("%w: got restore %q", errRestorePoll, doc.ID)
	}
	switch backup.RestoreState(doc.State) {
	case backup.RestoreSucceeded, backup.RestoreFailed:
		return doc, 0, nil
	case backup.RestoreChecking, backup.RestoreApplying:
		return doc, 50 * time.Millisecond, nil
	default:
		return doc, 0, fmt.Errorf("%w: unknown state %q", errRestorePoll, doc.State)
	}
}

func TestRestorePoll(t *testing.T) {
	t.Parallel()

	const gap = `{"errorCode":"namespace.unavailable"}`
	for name, tc := range map[string]struct {
		status  int
		retry   []string
		body    string
		delay   time.Duration
		state   string
		wantErr bool
	}{
		"swap":          {503, []string{"5"}, gap, 5 * time.Second, "", false},
		"other status":  {500, []string{"5"}, gap, 0, "", true},
		"missing delay": {503, nil, gap, 0, "", true},
		"other delay":   {503, []string{"1"}, gap, 0, "", true},
		"two delays":    {503, []string{"5", "1"}, gap, 0, "", true},
		"other code":    {503, []string{"5"}, `{"errorCode":"other"}`, 0, "", true},
		"bad error":     {503, []string{"5"}, "{", 0, "", true},
		"bad record":    {200, nil, "{", 0, "", true},
		"other restore": {200, nil, `{"id":"other","state":"succeeded"}`, 0, "", true},
		"unknown":       {200, nil, `{"id":"r","state":"unknown"}`, 0, "", true},
		"checking":      {200, nil, `{"id":"r","state":"checking"}`, 50 * time.Millisecond, "checking", false},
		"applying":      {200, nil, `{"id":"r","state":"applying"}`, 50 * time.Millisecond, "applying", false},
		"succeeded":     {200, nil, `{"id":"r","state":"succeeded"}`, 0, "succeeded", false},
		"failed":        {200, nil, `{"id":"r","state":"failed"}`, 0, "failed", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			doc, delay, err := restorePoll("r", tc.status, http.Header{"Retry-After": tc.retry}, tc.body)
			if (err != nil) != tc.wantErr || delay != tc.delay || (!tc.wantErr && doc.State != tc.state) {
				t.Fatalf("state %q, delay %s, error %v, want %q, %s, error %t",
					doc.State, delay, err, tc.state, tc.delay, tc.wantErr)
			}
		})
	}
}

// readFile reads the file of key under root.
func readFile(t *testing.T, root *os.Root, key string) []byte {
	t.Helper()

	data, err := root.ReadFile(key)
	if err != nil {
		t.Fatalf("read %s: %v", key, err)
	}

	return data
}

// damagedRig is a server with OpenTofu workspaces and a backup of them.
type damagedRig struct {
	c        *servertest.Cluster
	root     *os.Root
	target   *os.Root
	backupID string
	victim   string
	first    []byte
	other    []byte
	names    []string
}

// newDamagedRig starts a server, writes the workspaces w1 and w2, and takes a
// backup. Each workspace has one state blob.
func newDamagedRig(t *testing.T) damagedRig {
	t.Helper()

	const n = 2

	targetDir := t.TempDir()

	target, err := blobfs.Open(targetDir)
	if err != nil {
		t.Fatalf("open backup target: %v", err)
	}

	c := servertest.Start(t, 1, dustpan.WithBackupTarget(target, "test"))

	status, body := c.Do(t, 0, http.MethodPost, "/api/server/namespaces", `{"name":"acme"}`)
	if status != http.StatusCreated {
		t.Fatalf("create namespace: status %d, body %s", status, body)
	}

	names := make([]string, 0, n)

	for i := range n {
		name := "w" + strconv.Itoa(i+1)
		writeWorkspace(t, c, name)
		names = append(names, name)
	}

	backupID := startBackup(t, c, 0)
	if got := waitBackup(t, c, 0, backupID, stucktest.Start(t)); got.State != string(backup.StateSucceeded) {
		t.Fatalf("backup %s = %q (%s), want succeeded", backupID, got.State, got.Error)
	}

	root := openRoot(t, c.BlobDir())
	blobs := stateBlobs(t, root, n)

	return damagedRig{
		c: c, root: root, target: openRoot(t, targetDir), backupID: backupID, victim: blobs[0],
		first: readFile(t, root, blobs[0]), other: readFile(t, root, blobs[1]), names: names,
	}
}

// openRoot opens dir until the test ends.
func openRoot(t *testing.T, dir string) *os.Root {
	t.Helper()

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("open the directory: %v", err)
	}

	t.Cleanup(func() {
		if err := root.Close(); err != nil {
			t.Errorf("close the directory: %v", err)
		}
	})

	return root
}

// mustStatesRead checks that the state of each workspace of the rig reads
// back.
func (r damagedRig) mustStatesRead(t *testing.T, name string) {
	t.Helper()

	for _, ws := range r.names {
		status, body := tofuDo(t, r.c, http.MethodGet, "/tofu/state/acme/"+ws, "")
		if status != http.StatusOK || !strings.Contains(body, `"lineage":"`+ws+`"`) {
			t.Fatalf("%s: read state %s: status %d, body %.200s", name, ws, status, body)
		}
	}
}

// TestRestoreWritesAMissingStateBlob runs the reproduction of a restore over
// a lost live state blob: two workspaces, a backup, then one live blob that
// is deleted. One missing blob is within the bound at every size, so the
// restore writes the blob of the backup at the absent key: that adds a key
// and changes none. The answer names the missing blob and the bound, and
// every state reads back.
func TestRestoreWritesAMissingStateBlob(t *testing.T) {
	t.Parallel()

	r := newDamagedRig(t)

	if err := r.root.Remove(r.victim); err != nil {
		t.Fatalf("delete the live blob: %v", err)
	}

	doc := runRestore(t, r.c, r.backupID)
	if doc.State != string(backup.RestoreSucceeded) {
		t.Fatalf("restore = %q (%s), want succeeded", doc.State, doc.Error)
	}

	if !slices.Contains(doc.Warnings, restoreWarningDoc{Code: string(backup.WarnMissingLiveBlobs)}) {
		t.Fatalf("warnings = %+v, want %q", doc.Warnings, backup.WarnMissingLiveBlobs)
	}

	if doc.PreBackupFound == nil || doc.PreBackupFound.Missing != 1 || doc.PreBackupFound.Named != 2 ||
		doc.PreBackupFound.Damaged != 0 || !slices.Contains(doc.PreBackupFound.Keys, r.victim) {
		t.Fatalf("preBackupFound = %+v, want 1 missing of 2 with the key %s", doc.PreBackupFound, r.victim)
	}

	if doc.MissingBlobLimit != (limitDoc{Count: 10, Percent: 20, PercentAbove: 1}) {
		t.Fatalf("missingBlobLimit = %+v, want 10 blobs, or 20 percent when more than 1", doc.MissingBlobLimit)
	}

	if doc.Cleanup != (cleanupDoc{Deferrals: 0, Limit: 10, LastWait: ""}) {
		t.Fatalf("cleanup = %+v, want no wait of a limit of 10", doc.Cleanup)
	}

	if got := readFile(t, r.root, r.victim); !bytes.Equal(got, r.first) {
		t.Fatalf("live blob after the restore = %d bytes, want its first bytes", len(got))
	}

	r.mustStatesRead(t, "a live blob that is absent")

	mustNameState(t, "preBackupFound", doc.PreBackupFound, r.victim, string(backup.DamageMissing))

	r.mustUndo(t, doc.PreBackupID)
}

// mustUndo checks the backup pre from before the restore, which holds no copy of
// the victim: both answers name the file, the check does not call it complete,
// and a restore of it succeeds and names the file. The full backup of the rig is
// complete and names none.
func (r damagedRig) mustUndo(t *testing.T, pre string) {
	t.Helper()

	const backups = "/api/dustpan/v1/backups/"

	for _, suffix := range []string{"", "/check"} {
		mustNameState(t, suffix, getHeld(t, r.c, backups+pre+suffix), r.victim, string(backup.DamageMissing))

		if held := getHeld(t, r.c, backups+r.backupID+suffix); held != nil {
			t.Fatalf("notHeld of the full backup = %+v, want none", held)
		}
	}

	for id, want := range map[string]string{pre: `"complete":false`, r.backupID: `"complete":true`} {
		status, body := r.c.Do(t, 0, http.MethodGet, backups+id+"/check", "")
		if status != http.StatusOK || !strings.Contains(body, want) {
			t.Fatalf("check of backup %s: status %d, body %s, want %s", id, status, body, want)
		}
	}

	undo := runRestore(t, r.c, pre)
	if undo.State != string(backup.RestoreSucceeded) {
		t.Fatalf("restore of the backup before the restore = %q (%s), want succeeded", undo.State, undo.Error)
	}

	mustNameState(t, "notHeld", undo.NotHeld, r.victim, string(backup.DamageMissing))
}

// TestRestoreStopsWhenTooManyStateBlobsAreMissing deletes both live state
// blobs, as a blob store setting that names another store does: 2 of 2 is
// above the bound. The restore stops before any change of the live data with
// the text that names the count and the next step, and the keys stay absent.
func TestRestoreStopsWhenTooManyStateBlobsAreMissing(t *testing.T) {
	t.Parallel()

	r := newDamagedRig(t)
	blobs := stateBlobs(t, r.root, 2)

	for _, key := range blobs {
		if err := r.root.Remove(key); err != nil {
			t.Fatalf("delete the live blob: %v", err)
		}
	}

	doc := runRestore(t, r.c, r.backupID)
	if doc.State != string(backup.RestoreFailed) || !strings.Contains(doc.Error, "found 2 of 2 live blobs missing") ||
		!strings.Contains(doc.Error, "store check --target blobs") {
		t.Fatalf("restore = %q (%s), want failed at the bound", doc.State, doc.Error)
	}

	if doc.PreBackupFound == nil || doc.PreBackupFound.Missing != 2 {
		t.Fatalf("preBackupFound = %+v, want 2 missing", doc.PreBackupFound)
	}

	for _, key := range blobs {
		if _, err := r.root.Stat(key); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("stat the live blob %s = %v, want absent", key, err)
		}
	}
}

// TestRestoreStopsAtSealedStateThatDoesNotOpen runs the reproduction of a
// restore over a live state blob whose sealed bytes do not open or do not
// match: bytes that are not sealed, a flipped byte, a truncated blob, and the
// sealed bytes of the other workspace. The restore stops before any change of
// the live data, the error of the restore answer names the key and the next
// step, and the live blob keeps its bytes. After the wrong file is moved away,
// the same restore writes the good sealed bytes back, and every state reads.
func TestRestoreStopsAtSealedStateThatDoesNotOpen(t *testing.T) {
	t.Parallel()

	r := newDamagedRig(t)

	flipped := bytes.Clone(r.first)
	flipped[len(flipped)/2] ^= 0xff

	for _, tc := range []struct {
		name  string
		bytes []byte
	}{
		{name: "a live blob that holds other bytes", bytes: []byte("tampered")},
		{name: "a live blob with one flipped byte", bytes: flipped},
		{name: "a live blob that is truncated", bytes: r.first[:len(r.first)/2]},
		{name: "a live blob that holds the sealed bytes of the other workspace", bytes: r.other},
	} {
		if err := r.root.WriteFile(r.victim, tc.bytes, 0o600); err != nil {
			t.Fatalf("%s: damage the live blob: %v", tc.name, err)
		}

		doc := runRestore(t, r.c, r.backupID)
		if doc.State != string(backup.RestoreFailed) || !strings.Contains(doc.Error, strconv.Quote(r.victim)) ||
			!strings.Contains(
				doc.Error,
				"changed no live data",
			) || !strings.Contains(doc.Error, "opendustpan restore") {
			t.Fatalf("%s: restore = %q (%s), want failed with the key and the next step", tc.name, doc.State, doc.Error)
		}

		r.mustNameDamaged(t, tc.name, doc)

		if got := readFile(t, r.root, r.victim); !bytes.Equal(got, tc.bytes) {
			t.Fatalf("%s: live blob after the restore = %d bytes, want the bytes that it held", tc.name, len(got))
		}

		r.mustRestoreAfterMove(t, tc.name)
	}
}

// mustRestoreAfterMove takes the way out with no copy of the blob store: it moves
// the wrong file of the victim away and restores again. The backup holds the
// sealed bytes of the state, so the restore writes them back.
func (r damagedRig) mustRestoreAfterMove(t *testing.T, name string) {
	t.Helper()

	if err := r.root.Rename(r.victim, "moved-away"); err != nil {
		t.Fatalf("%s: move the live blob away: %v", name, err)
	}

	if again := runRestore(t, r.c, r.backupID); again.State != string(backup.RestoreSucceeded) {
		t.Fatalf("%s: restore after the move = %q (%s), want succeeded", name, again.State, again.Error)
	}

	if got := readFile(t, r.root, r.victim); !bytes.Equal(got, r.first) {
		t.Fatalf("%s: live blob after the move = %d bytes, want its first bytes", name, len(got))
	}

	r.mustStatesRead(t, name)
}

// mustNameDamaged checks the answer of a restore that stopped at the wrong bytes
// of the victim: the error starts with the lost state.
func (r damagedRig) mustNameDamaged(t *testing.T, name string, doc restoreDoc) {
	t.Helper()

	if doc.PreBackupFound == nil || doc.PreBackupFound.Damaged != 1 {
		t.Fatalf("%s: preBackupFound = %+v, want 1 damaged", name, doc.PreBackupFound)
	}

	mustNameState(t, name, doc.PreBackupFound, r.victim, string(backup.DamageMismatch))

	if !strings.Contains(doc.Error, doc.PreBackupFound.Files[0].Text+" (damaged). The backup") {
		t.Fatalf("%s: error = %q, want the lost state", name, doc.Error)
	}
}

// TestRestoreNamesMissingStateAtAStopForDamagedState has both faults in one
// backup, in both orders of the keys: one state blob is missing and the other
// one has wrong bytes. The wrong bytes stop the restore. The error and the
// stored findings name the missing state first.
func TestRestoreNamesMissingStateAtAStopForDamagedState(t *testing.T) {
	t.Parallel()

	r := newDamagedRig(t)
	blobs := stateBlobs(t, r.root, 2)
	good := map[string][]byte{blobs[0]: readFile(t, r.root, blobs[0]), blobs[1]: readFile(t, r.root, blobs[1])}

	for _, tc := range []struct{ missing, damaged string }{
		{missing: blobs[0], damaged: blobs[1]},
		{missing: blobs[1], damaged: blobs[0]},
	} {
		if err := r.root.WriteFile(tc.damaged, []byte("tampered"), 0o600); err != nil {
			t.Fatalf("damage the live blob: %v", err)
		}

		if err := r.root.Remove(tc.missing); err != nil {
			t.Fatalf("delete the live blob: %v", err)
		}

		doc := runRestore(t, r.c, r.backupID)
		if doc.State != string(backup.RestoreFailed) {
			t.Fatalf("restore = %q (%s), want failed", doc.State, doc.Error)
		}

		mustNameBoth(t, doc, tc.missing, tc.damaged)

		for key, data := range good {
			if err := r.root.WriteFile(key, data, 0o600); err != nil {
				t.Fatalf("put the live blob back: %v", err)
			}
		}
	}
}

// mustNameBoth checks that doc names the missing state first and then the
// damaged one, in the findings and in the error.
func mustNameBoth(t *testing.T, doc restoreDoc, missing, damaged string) {
	t.Helper()

	if doc.PreBackupFound == nil || len(doc.PreBackupFound.Files) != 2 {
		t.Fatalf("preBackupFound = %+v, want two files", doc.PreBackupFound)
	}

	first, second := doc.PreBackupFound.Files[0], doc.PreBackupFound.Files[1]
	if first.Key != missing || second.Key != damaged {
		t.Fatalf("files = %+v, want the missing state %s first", doc.PreBackupFound.Files, missing)
	}

	want := "lost state: " + first.Text + " (missing); " + second.Text + " (damaged). The backup"
	if !strings.Contains(doc.Error, want) {
		t.Fatalf("error = %q, want %q", doc.Error, want)
	}
}

// TestRestoreAfterACopyOfTheStateFromTheBackup damages every state file of the
// live store, and one that is newer than the backup. The answer says which files
// the backup holds. To move the files away stops the next restore at the bound
// on missing files. To copy them from the backup target has no bound: the
// restore then succeeds and every state of the backup reads.
func TestRestoreAfterACopyOfTheStateFromTheBackup(t *testing.T) {
	t.Parallel()

	r := newDamagedRig(t)
	old := stateBlobs(t, r.root, 2)
	writeWorkspace(t, r.c, "newer")

	for _, key := range stateBlobs(t, r.root, 3) {
		if err := r.root.WriteFile(key, []byte("tampered"), 0o600); err != nil {
			t.Fatalf("damage the live blob: %v", err)
		}
	}

	doc := runRestore(t, r.c, r.backupID)
	mustSayCopies(t, doc, old)

	for i, key := range stateBlobs(t, r.root, 3) {
		if err := r.root.Rename(key, "moved-"+strconv.Itoa(i)); err != nil {
			t.Fatalf("move the live blob away: %v", err)
		}
	}

	moved := runRestore(t, r.c, r.backupID)
	if moved.State != string(backup.RestoreFailed) ||
		!strings.Contains(moved.Error, "found 3 of 3 live blobs missing") {
		t.Fatalf("restore after 3 moves = %q (%s), want failed at the bound", moved.State, moved.Error)
	}

	r.copyFromBackup(t, old)

	if again := runRestore(t, r.c, r.backupID); again.State != string(backup.RestoreSucceeded) {
		t.Fatalf("restore after the copy = %q (%s), want succeeded", again.State, again.Error)
	}

	if got := readFile(t, r.root, r.victim); !bytes.Equal(got, r.first) {
		t.Fatalf("live blob after the copy = %d bytes, want its first bytes", len(got))
	}

	r.mustStatesRead(t, "state copied from the backup")
}

// copyFromBackup copies the file of each key from the backup target to the live
// store.
func (r damagedRig) copyFromBackup(t *testing.T, keys []string) {
	t.Helper()

	for _, key := range keys {
		if err := r.root.WriteFile(key, readFile(t, r.target, "blobs/"+key), 0o600); err != nil {
			t.Fatalf("copy the state from the backup: %v", err)
		}
	}
}

// mustSayCopies checks that doc is a stop at 3 state files that do not open, and
// that the answer and the text say that the backup holds a copy of held only.
func mustSayCopies(t *testing.T, doc restoreDoc, held []string) {
	t.Helper()

	if doc.State != string(backup.RestoreFailed) || doc.PreBackupFound == nil || len(doc.PreBackupFound.Files) != 3 {
		t.Fatalf("restore = %q (%s) %+v, want failed with 3 files", doc.State, doc.Error, doc.PreBackupFound)
	}

	for _, text := range []string{"holds a copy of 2 of these 3.", "Keep each wrong file under another name first."} {
		if !strings.Contains(doc.Error, text) {
			t.Fatalf("error = %q, want %q", doc.Error, text)
		}
	}

	for i := range doc.PreBackupFound.Files {
		file := &doc.PreBackupFound.Files[i]

		want := string(backup.CopyNotHeld)
		if slices.Contains(held, file.Key) {
			want = string(backup.CopyHeld)
		}

		if file.Restored != want || file.Reason != string(backup.ReasonUnopened) {
			t.Fatalf("file %s = %q with reason %q, want %q and %q",
				file.Key, file.Restored, file.Reason, want, backup.ReasonUnopened)
		}
	}
}
