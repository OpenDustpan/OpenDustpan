package storetest

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/localuser"
)

// The principal of the TOTP factor rows that the cases add to a backup.
const (
	mfaCasePerson  = "prn-mfa-case"
	mfaCaseSubject = "mfa-case-person"
	mfaCaseFactor  = "tot-mfa-case"
)

// restoreMFARefusalCases are the cases of a restore of a backup whose TOTP
// factor row the portable check refuses, and the control case of a row that
// it accepts.
func restoreMFARefusalCases() []restoreCase {
	return []restoreCase{
		{
			name: "a restore of a TOTP factor row with a last step above the cap fails as corrupt and writes one " +
				"failure entry",
			test: testMFALastStepAboveCap,
		},
		{name: "a restore of a TOTP factor row with a normal last step succeeds", test: testMFANormalLastStep},
		{name: "a restore refuses each TOTP factor row that the portable check refuses", test: testMFAFactorRefusals},
	}
}

// mfaRefusalRow is one row of the table of the refusals of the factor row:
// the column of the check, the value of the hostile row, and the text of the
// value that the log line must not hold ("" for a value with no text).
type mfaRefusalRow struct {
	name   string
	column string
	value  any
	marker string
}

// mfaRefusalRows are the refusals of the check of the factor row: a sealed
// value that is not valid, a flag that is not 0 or 1, an integer outside its
// range, a text outside its allowlist, and a failure count outside its range.
// Each value is below the fixed bound of the schema or one that the schema
// takes, so that only the portable check names the column.
func mfaRefusalRows() []mfaRefusalRow {
	const marker = "evilmarker"

	return []mfaRefusalRow{
		{name: "a sealed value that is not valid", column: "sealed", value: []byte{}, marker: ""},
		{name: "a flag that is not 0 or 1", column: "pending", value: nil, marker: ""},
		{
			name: "an integer outside its range", column: "locked_until_ms", value: int64(253402300799999),
			marker: "253402300799999",
		},
		{
			name: "a text outside its allowlist", column: "id",
			value: "tot-" + string(rune(0x202e)) + marker, marker: marker,
		},
		{name: "a failure count outside its range", column: "failures", value: int64(7777777), marker: "7777777"},
	}
}

func testMFALastStepAboveCap(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	runMFARefusal(t, newStore, mfaRefusalRow{
		name: "a last step of 2^62", column: "last_step", value: int64(1) << 62, marker: "4611686018427387904",
	})
}

func testMFAFactorRefusals(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	for _, row := range mfaRefusalRows() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()

			runMFARefusal(t, newStore, row)
		})
	}
}

func testMFANormalLastStep(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRig(t, newStore)
	factor := DevTOTPFactorRow(mfaCaseFactor, mfaCasePerson)
	factor["last_step"] = int64(1000)
	r.addMFABackupRows(t, factor)

	restores, _ := r.loggedService(t)
	id := r.start(t, restores, false, false)

	row := r.driveToEnd(t, restores, id)
	if row.State != backup.RestoreSucceeded {
		t.Fatalf("restore of a factor row with a normal last step = %q %q, want succeeded", row.State, row.Error)
	}

	rows := mfaFactorRows(t, r)
	if len(rows) != 1 || rows[0]["id"] != mfaCaseFactor || mfaInt(rows[0]["last_step"]) != 1000 {
		t.Fatalf("factor rows after the restore = %v, want the restored factor with last step 1000", rows)
	}
}

// runMFARefusal restores a backup that holds one factor row with the value
// of row in its column, and checks the four results of a refusal: the
// restore fails as ErrCorrupt, it writes exactly one failure entry, it
// applies no row of the MFA tables, and its log line names the table and the
// column of the check and does not hold the value.
func runMFARefusal(t *testing.T, newStore RestoreFactory, row mfaRefusalRow) {
	t.Helper()

	r := newWorkerRig(t, newStore)
	before := mfaFactorRows(t, r)

	factor := DevTOTPFactorRow(mfaCaseFactor, mfaCasePerson)
	factor[row.column] = row.value
	r.addMFABackupRows(t, factor)

	restores, logs := r.loggedService(t)
	id := r.start(t, restores, false, false)
	got := r.driveToEnd(t, restores, id)

	assertRefusalEntry(t, r, got)
	r.mustUnchanged(t)

	if after := mfaFactorRows(t, r); len(after) != len(before) {
		t.Fatalf("factor rows after the refused restore = %v, want the rows before it %v", after, before)
	}

	line := logs.String()
	if !strings.Contains(line, backup.TableTOTPFactors+"."+row.column+":") {
		t.Fatalf("log of the refused restore = %q, want the table and the column %s", line, row.column)
	}

	if row.marker != "" && strings.Contains(line, row.marker) {
		t.Fatalf("log of the refused restore holds the value %q", row.marker)
	}
}

// assertRefusalEntry checks that the restore row failed with exactly the
// stable text of backup.ErrCorrupt, with no wrapped cause, and that the
// audit log holds exactly one failure entry of the restore. The failure entry
// holds no text of the cause: its object says that the restore failed before
// the swap and changed no live data, and its reason is empty.
func assertRefusalEntry(t *testing.T, r *workerRig, row backup.RestoreRecord) {
	t.Helper()

	if row.State != backup.RestoreFailed || row.Error != backup.ErrCorrupt.Error() {
		t.Fatalf("restore %s = %q %q, want failed with exactly %q", row.ID, row.State, row.Error, backup.ErrCorrupt)
	}

	listing, err := r.st.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the audit log: %v", err)
	}

	want := "restore " + row.ID.String() + " of backup " + row.BackupID.String() +
		" failed before the swap. The live state, history and access tables did not change."

	var failures []audit.Entry

	for i := range listing.Entries {
		if listing.Entries[i].Outcome == audit.OutcomeFailure &&
			strings.HasPrefix(listing.Entries[i].Object, "restore "+row.ID.String()) {
			failures = append(failures, listing.Entries[i])
		}
	}

	if len(failures) != 1 {
		t.Fatalf("failure entries of restore %s = %d, want 1", row.ID, len(failures))
	}

	if failures[0].Object != want || failures[0].Reason != "" {
		t.Fatalf("failure entry = %q (reason %q), want exactly %q with no reason",
			failures[0].Object, failures[0].Reason, want)
	}
}

// addMFABackupRows adds the person of the cases and factor to the backup of
// the rig, and rewrites the descriptors and the totals of its manifest, so
// that only the checks of the restore can refuse the rows.
func (r *workerRig) addMFABackupRows(t *testing.T, factor map[string]any) {
	t.Helper()

	r.addBackupRows(t, backup.TablePrincipals, DevPrincipalRow(mfaCasePerson, mfaCaseSubject))
	r.addBackupRows(t, backup.TableTOTPFactors, factor)
}

// addBackupRows appends rows to the table file of table in the backup of the
// rig, and rewrites the descriptor of the file, the row count and the totals
// of the SQL part in the manifest.
func (r *workerRig) addBackupRows(t *testing.T, table string, rows ...map[string]any) {
	t.Helper()

	key := manifestKey(t, r.target, r.backupID)

	var manifest backup.Manifest
	if err := json.Unmarshal(readBlob(t, r.target, key.String()), &manifest); err != nil {
		t.Fatalf("decode the manifest: %v", err)
	}

	dir := strings.TrimSuffix(key.String(), "manifest.json")
	path := backup.PortablePath(table)
	fileKey := mustBlobKey(t, dir+path)

	sum := backup.Summary{
		Dialect: "", PrimaryInstallations: nil, WrapperIDs: nil, RowCounts: manifest.RowCounts, Blobs: nil,
		RegistryFiles: nil, Unverified: nil, SchemaVersion: 0,
	}

	files, descs, newSum := AddPortableRows(
		t, map[string][]byte{path: readBlob(t, r.target, fileKey.String())}, manifest.SQLFiles, sum, table, rows...,
	)

	manifest.SQLFiles = descs
	manifest.RowCounts = newSum.RowCounts
	manifest.SQLSize, manifest.SQLSHA256 = sqlTotals(t, descs)

	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("encode the manifest: %v", err)
	}

	putBlob(t, r.target, fileKey, files[path])
	putBlob(t, r.target, key, data)
}

// sqlTotals returns the total size of the table files of descs and the
// SHA-256 of the JSON of descs, in hex, as the manifest pins them.
func sqlTotals(t *testing.T, descs []backup.PortableFile) (int64, string) {
	t.Helper()

	var size int64
	for _, d := range descs {
		size += d.Size
	}

	raw, err := json.Marshal(descs)
	if err != nil {
		t.Fatalf("encode the table file descriptors: %v", err)
	}

	digest := sha256.Sum256(raw)

	return size, hex.EncodeToString(digest[:])
}

// loggedService returns the restore service of instance-a over the rig, with
// a logger that writes to the returned buffer.
func (r *workerRig) loggedService(t *testing.T) (*backup.RestoreService, *lockedLog) {
	t.Helper()

	logs := &lockedLog{mu: sync.Mutex{}, buf: bytes.Buffer{}}

	restores, err := backup.NewRestoreService(backup.RestoreConfig{
		Live:            r.st,
		Operations:      r.ops,
		Backups:         r.backups,
		Maintenance:     StateMaintenance{State: r.st, Hold: false},
		Blobs:           r.live,
		Leases:          r.st,
		Target:          r.target,
		Key:             r.key,
		Installation:    "local",
		AfterApply:      nil,
		Admit:           nil,
		AllowDevBackups: false,
		AllowDevHint:    "",
		Owner:           "instance-a",
		Lease:           r.lease,
		CleanupLockWait: 0,
		RetryBase:       time.Millisecond,
		Now:             nil,
		Logger: slog.New(
			slog.NewTextHandler(logs, &slog.HandlerOptions{AddSource: false, Level: nil, ReplaceAttr: nil}),
		),
		AccessSetting:       nil,
		AccessSettingStatic: nil,
		SignInPath:          localuser.SignInPath{},
	})
	if err != nil {
		t.Fatalf("restore service with a logger: %v", err)
	}

	return restores, logs
}

// lockedLog is a log buffer that several goroutines can write.
type lockedLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write appends p to the buffer.
func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	n, err := l.buf.Write(p)
	if err != nil {
		return n, fmt.Errorf("write the log buffer: %w", err)
	}

	return n, nil
}

// String returns the text of the buffer.
func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.buf.String()
}

// mfaFactorRows returns the rows of the table of TOTP factors of the live
// store of the rig, from a portable export.
func mfaFactorRows(t *testing.T, r *workerRig) []map[string]any {
	t.Helper()

	s, ok := r.st.(PortableStore)
	if !ok {
		t.Fatal("the store of the rig does not export portable files")
	}

	return tableRows(t, s, backup.TableTOTPFactors)
}

// mfaInt returns the integer of a decoded JSON number, or -1.
func mfaInt(v any) int64 {
	if n, ok := v.(float64); ok {
		return int64(n)
	}

	return -1
}
