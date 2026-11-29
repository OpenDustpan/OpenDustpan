package storetest

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
)

const (
	// refusalPerson and refusalFactor are the person and the TOTP factor that
	// the refusal cases back up.
	refusalPerson = "prn-mfa-refusal"
	refusalFactor = "tot-mfa-refusal"

	// hostileLastStep is a last step far above the cap of a restore. No schema
	// clause refuses it: only the check of the restore does.
	hostileLastStep = int64(1) << 62

	// ordinaryLastStep is a last step below the cap of a restore.
	ordinaryLastStep = int64(1000)
)

// restoreMFARefusalCases are the cases of a restore of a TOTP factor row that
// the restore refuses. The refusal ends the restore failed with ErrCorrupt,
// keeps the cause in the restore record, and writes one failure entry in the
// audit log. A control with an ordinary last step restores, so the refusal
// comes from the value of the last step.
func restoreMFARefusalCases() []restoreCase {
	return []restoreCase{
		{
			name: "a restore of a TOTP factor row with a last step above the cap fails as corrupt and writes " +
				"one failure entry",
			test: testRestoreHostileLastStep,
		},
		{
			name: "a restore of a TOTP factor row with a last step below the cap restores the factor",
			test: testRestoreOrdinaryLastStep,
		},
		{
			name: "a restore of a TOTP factor row that a check of the row refuses fails as corrupt, writes one " +
				"failure entry, applies no factor and logs the table and the column without the value",
			test: testRestoreRefusedFactorRows,
		},
	}
}

// refusalTOTPStore is the part of the store that seeds a TOTP factor through
// its ports.
type refusalTOTPStore interface {
	stepup.TOTPStore
	CreatePrincipal(ctx context.Context, p principal.Principal, e audit.Entry) error
}

// backupTOTPFactor seeds the person with an active factor at last step
// lastStep through the ports of the store, and takes a new backup of the rig.
// The rig restores that backup after the call. AcceptStep stores a step that
// is above the cap, as a damaged database can hold it.
func (r *workerRig) backupTOTPFactor(t *testing.T, lastStep int64) {
	t.Helper()

	st, ok := r.st.(refusalTOTPStore)
	if !ok {
		t.Fatal("the store does not implement the TOTP port and the principal port")
	}

	at := now()
	person := principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: refusalPerson, Subject: "subject-" + refusalPerson,
		DisplayName: "Name of " + refusalPerson, Kind: principal.KindPerson, Source: principal.SourceLocal,
		Namespace: "", GroupCount: 0, BreakGlass: false,
	}

	if err := st.CreatePrincipal(t.Context(), person, ServerChange(at, "principal:"+refusalPerson)); err != nil {
		t.Fatalf("create person: %v", err)
	}

	factor := stepup.TOTP{
		ID: refusalFactor, PersonID: refusalPerson, Sealed: []byte("sealed"), Pending: true,
		PendingUntil: at.Add(time.Hour), LastStep: 0, Failures: 0, LockedUntil: time.Time{}, Disabled: false,
		SignInFailures: 0, SignInLockedUntil: time.Time{},
	}

	if err := st.EnrollTOTP(t.Context(), factor, ServerChange(at, "totp:"+refusalFactor)); err != nil {
		t.Fatalf("enroll factor: %v", err)
	}

	entry := ServerChange(at, "totp:"+refusalFactor)

	if err := st.ConfirmTOTP(t.Context(), refusalPerson, refusalFactor, at, entry); err != nil {
		t.Fatalf("confirm factor: %v", err)
	}

	attempt, err := st.BeginTOTPAttempt(t.Context(), refusalPerson, at, entry, entry)
	if err != nil {
		t.Fatalf("begin attempt: %v", err)
	}

	if err := st.AcceptStep(t.Context(), attempt, lastStep, at, entry); err != nil {
		t.Fatalf("accept step %d: %v", lastStep, err)
	}

	r.backupID = backup.ID(ident.NewID("bkp-"))

	if _, err := r.backups.Run(t.Context(), r.backupID); err != nil {
		t.Fatalf("run backup %s: %v", r.backupID, err)
	}
}

// failureEntries returns the entries of the restore id in the scope @server
// with the outcome failure.
func (r *workerRig) failureEntries(t *testing.T, id backup.RestoreID) []audit.Entry {
	t.Helper()

	listing, err := r.st.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the audit log: %v", err)
	}

	var found []audit.Entry

	for i := range listing.Entries {
		e := listing.Entries[i]
		if e.Action == string(identity.ActionServerRestore) && e.Outcome == audit.OutcomeFailure &&
			strings.Contains(e.Object, id.String()) {
			found = append(found, e)
		}
	}

	return found
}

func testRestoreHostileLastStep(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRig(t, newStore)
	r.backupTOTPFactor(t, hostileLastStep)

	a := r.service(t, workerService{
		owner: "instance-a", ops: nil, live: nil, maint: nil, blobs: nil, afterApply: nil, lockWait: 0,
	})

	id := r.start(t, a, false, false)
	row := r.driveToEnd(t, a, id)

	if row.State != backup.RestoreFailed || !strings.Contains(row.Error, backup.ErrCorrupt.Error()) {
		t.Fatalf("restore of a last step above the cap = %q %q, want failed as corrupt", row.State, row.Error)
	}

	if !r.hasLater(t) {
		t.Fatal("the refused restore changed the live data")
	}

	failures := r.failureEntries(t, id)
	if len(failures) != 1 {
		t.Fatalf("failure entries of restore %s = %d, want 1", id, len(failures))
	}
}

func testRestoreOrdinaryLastStep(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRig(t, newStore)
	r.backupTOTPFactor(t, ordinaryLastStep)

	a := r.service(t, workerService{
		owner: "instance-a", ops: nil, live: nil, maint: nil, blobs: nil, afterApply: nil, lockWait: 0,
	})

	id := r.start(t, a, false, false)
	row := r.driveToEnd(t, a, id)

	if row.State != backup.RestoreSucceeded {
		t.Fatalf("restore of a last step below the cap = %q (%s), want succeeded", row.State, row.Error)
	}

	st, ok := r.st.(refusalTOTPStore)
	if !ok {
		t.Fatal("the store does not implement the TOTP port and the principal port")
	}

	factor, err := st.TOTP(t.Context(), refusalPerson)
	if err != nil {
		t.Fatalf("read the restored factor: %v", err)
	}

	if factor.LastStep != ordinaryLastStep {
		t.Fatalf("restored last step = %d, want %d", factor.LastStep, ordinaryLastStep)
	}

	if n := len(r.failureEntries(t, id)); n != 0 {
		t.Fatalf("failure entries of restore %s = %d, want 0", id, n)
	}
}

// refusalRow is one row of the table of refusals: a value that one check of
// pkg/backup/portable_mfa.go refuses, put in one column of the factor row of a
// backup.
type refusalRow struct {
	// value is the JSON value of the column in the portable file.
	value any
	name  string
	// column is the column that the check names.
	column string
	// leak is text of the value that the log must not hold, or empty for a
	// value with no text.
	leak string
}

// refusalRows returns one row for each refusal of the check of the factor row.
// The decoder of the portable reader refuses a value of another JSON type
// before the check runs, so each value has the type of its column, or is null.
func refusalRows() []refusalRow {
	const (
		hostileFailures = 91827
		hostilePerson   = "prn bad"
	)

	longSealed := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("S"), 4097))

	return []refusalRow{
		{name: "a sealed value above its size", column: "sealed", value: longSealed, leak: longSealed},
		{name: "a flag that is not a boolean", column: "disabled", value: nil, leak: ""},
		{
			name: "an integer above its range", column: "locked_until_ms", value: hostileLastStep,
			leak: strconv.FormatInt(hostileLastStep, 10),
		},
		{name: "a text outside its allowlist", column: "person_id", value: hostilePerson, leak: hostilePerson},
		{
			name: "a failure count above its range", column: "failures", value: hostileFailures,
			leak: strconv.Itoa(hostileFailures),
		},
	}
}

// logCapture is the buffer of a log that the services of a rig write to.
type logCapture struct {
	buf bytes.Buffer
	mu  sync.Mutex
}

func (l *logCapture) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	n, err := l.buf.Write(p)
	if err != nil {
		return n, fmt.Errorf("write the log capture: %w", err)
	}

	return n, nil
}

func (l *logCapture) text() string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.buf.String()
}

// tamperTOTPRow puts value in the column of the only row of the file of TOTP
// factors in the backup of the rig. It writes the new size and SHA-256 in the
// descriptor of the file, and the totals of the manifest, so that only the
// checks of the row can refuse the backup.
func (r *workerRig) tamperTOTPRow(t *testing.T, column string, value any) {
	t.Helper()

	manifestAt := manifestKey(t, r.target, r.backupID)

	var manifest backup.Manifest
	if err := json.Unmarshal(readBlob(t, r.target, manifestAt.String()), &manifest); err != nil {
		t.Fatalf("decode the manifest: %v", err)
	}

	idx := slices.IndexFunc(manifest.SQLFiles, func(f backup.PortableFile) bool {
		return f.Table == backup.TableMFATOTPFactors
	})
	if idx < 0 {
		t.Fatalf("the backup holds no file of table %s", backup.TableMFATOTPFactors)
	}

	file := &manifest.SQLFiles[idx]
	fileAt := mustBlobKey(t, strings.TrimSuffix(manifestAt.String(), "manifest.json")+file.Path)
	edited := editedTOTPFile(t, readBlob(t, r.target, fileAt.String()), column, value)

	digest := sha256.Sum256(edited)
	file.SHA256 = hex.EncodeToString(digest[:])
	file.Size = int64(len(edited))
	manifest.SQLSize = 0

	for _, f := range manifest.SQLFiles {
		manifest.SQLSize += f.Size
	}

	descriptors, err := json.Marshal(manifest.SQLFiles)
	if err != nil {
		t.Fatalf("encode the descriptors: %v", err)
	}

	total := sha256.Sum256(descriptors)
	manifest.SQLSHA256 = hex.EncodeToString(total[:])

	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("encode the manifest: %v", err)
	}

	putBlob(t, r.target, fileAt, edited)
	putBlob(t, r.target, manifestAt, raw)
}

// editedTOTPFile returns the gzip bytes of the file of TOTP factors with value
// in the column of its only row.
func editedTOTPFile(t *testing.T, data []byte, column string, value any) []byte {
	t.Helper()

	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("open the gzip of the factor file: %v", err)
	}

	plain, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("read the factor file: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(string(plain)), "\n")
	if len(lines) != 1 {
		t.Fatalf("the factor file holds %d rows, want 1", len(lines))
	}

	var row map[string]json.RawMessage
	if err = json.Unmarshal([]byte(lines[0]), &row); err != nil {
		t.Fatalf("decode the factor row: %v", err)
	}

	if _, ok := row[column]; !ok {
		t.Fatalf("the factor row has no column %q", column)
	}

	if row[column], err = json.Marshal(value); err != nil {
		t.Fatalf("encode the value of %q: %v", column, err)
	}

	line, err := json.Marshal(row)
	if err != nil {
		t.Fatalf("encode the factor row: %v", err)
	}

	var out bytes.Buffer

	zw := gzip.NewWriter(&out)

	if _, err = zw.Write(append(line, '\n')); err != nil {
		t.Fatalf("write the factor file: %v", err)
	}

	if err = zw.Close(); err != nil {
		t.Fatalf("finish the factor file: %v", err)
	}

	return out.Bytes()
}

// testRestoreRefusedFactorRows restores a backup whose factor row holds a value
// that one check of the row refuses. Each restore fails as corrupt with one
// failure entry, applies no factor row, and logs the table and the column of
// the check without the value. The restore row and the entry keep only the
// stable text of the sentinel.
func testRestoreRefusedFactorRows(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	for _, tc := range refusalRows() {
		t.Run(tc.name, func(t *testing.T) { runRefusedFactorRow(t, newStore, tc) })
	}
}

// runRefusedFactorRow runs the restore of one row of refusalRows and checks
// its four results.
func runRefusedFactorRow(t *testing.T, newStore RestoreFactory, tc refusalRow) {
	t.Helper()

	r := newWorkerRig(t, newStore)
	logs := &logCapture{buf: bytes.Buffer{}, mu: sync.Mutex{}}
	r.logger = slog.New(slog.NewTextHandler(logs, nil))

	r.backupTOTPFactor(t, ordinaryLastStep)
	r.tamperTOTPRow(t, tc.column, tc.value)

	// The live data holds no factor after this call, so a factor that the
	// restore applied would show.
	st, ok := r.st.(refusalMFAStore)
	if !ok {
		t.Fatal("the store does not implement the TOTP, portable, recovery code and pending sign-in ports")
	}

	// The export counts the live factor, so its count of 0 after the restore
	// shows that no factor is there.
	if n := portableSummaryOf(t, st).RowCounts[backup.TableMFATOTPFactors]; n != 1 {
		t.Fatalf("rows of %s before the reset = %d, want 1", backup.TableMFATOTPFactors, n)
	}

	if err := st.ResetTOTP(t.Context(), refusalPerson, ServerChange(now(), "totp:"+refusalFactor)); err != nil {
		t.Fatalf("reset the live factor: %v", err)
	}

	a := r.service(t, workerService{
		owner: "instance-a", ops: nil, live: nil, maint: nil, blobs: nil, afterApply: nil, lockWait: 0,
	})

	id := r.start(t, a, false, false)
	row := r.driveToEnd(t, a, id)

	// The restore row keeps only the stable text of the sentinel: a cause or a
	// value added to it fails the case.
	if row.State != backup.RestoreFailed || row.Error != backup.ErrCorrupt.Error() {
		t.Fatalf("restore with %s = %q %q, want failed with exactly %q",
			tc.name, row.State, row.Error, backup.ErrCorrupt.Error())
	}

	failures := r.failureEntries(t, id)
	if len(failures) != 1 {
		t.Fatalf("failure entries of restore %s = %d, want 1", id, len(failures))
	}

	assertRefusalEntry(t, failures[0], tc)
	r.assertNoMFARowApplied(t)
	assertRefusalLog(t, logs.text(), tc)
}

// assertRefusalEntry fails the test unless the failure entry of the refused
// restore holds no text of the cause and no text of the value. The failure
// entry of a restore has no reason, so a reason of any text fails the case.
func assertRefusalEntry(t *testing.T, e audit.Entry, tc refusalRow) {
	t.Helper()

	if e.Reason != "" {
		t.Fatalf("reason of the failure entry = %q, want no reason", e.Reason)
	}

	if tc.leak != "" && strings.Contains(e.Object, tc.leak) {
		t.Fatalf("object of the failure entry holds the value of %s", tc.column)
	}

	if strings.Contains(e.Object, backup.TableMFATOTPFactors) {
		t.Fatalf("object of the failure entry = %q, want no cause", e.Object)
	}
}

// refusalMFAStore is the part of the store that reads the MFA tables of a
// refused restore.
type refusalMFAStore interface {
	refusalTOTPStore
	PortableStore
	mfa.RecoveryCodeStore
	mfa.PendingStore
}

// assertNoMFARowApplied fails the test unless the live data holds no row of
// the MFA tables after a refused restore. The live data held none before the
// restore, so a row that the restore applied would show. The portable export
// counts the factors of every person, also of a person ID that a case put in
// the row. The attempts end with their factor (the foreign key deletes them),
// so no factor also means no attempt.
func (r *workerRig) assertNoMFARowApplied(t *testing.T) {
	t.Helper()

	st, ok := r.st.(refusalMFAStore)
	if !ok {
		t.Fatal("the store does not implement the TOTP, portable, recovery code and pending sign-in ports")
	}

	if _, err := st.TOTP(t.Context(), refusalPerson); !errors.Is(err, stepup.ErrNotFound) {
		t.Fatalf("factor of the person after the refused restore: err = %v, want ErrNotFound", err)
	}

	if n := portableSummaryOf(t, st).RowCounts[backup.TableMFATOTPFactors]; n != 0 {
		t.Fatalf("rows of %s after the refused restore = %d, want 0", backup.TableMFATOTPFactors, n)
	}

	left, err := st.RecoveryCodesLeft(t.Context(), refusalPerson)
	if err != nil || left != 0 {
		t.Fatalf("recovery codes after the refused restore = %d (%v), want 0", left, err)
	}

	// A time after the end of each pending sign-in makes the prune count every
	// row of the table.
	pruned, err := st.PrunePending(t.Context(), now().Add(1000*time.Hour))
	if err != nil || pruned != 0 {
		t.Fatalf("pending sign-ins after the refused restore = %d (%v), want 0", pruned, err)
	}
}

// assertRefusalLog fails the test unless the log line of the failed restore
// names the table and the column of the check and holds no text of the value.
func assertRefusalLog(t *testing.T, logged string, tc refusalRow) {
	t.Helper()

	want := backup.TableMFATOTPFactors + "." + tc.column
	if !strings.Contains(logged, want) {
		t.Fatalf("log of the refused restore does not name %q:\n%s", want, logged)
	}

	if tc.leak != "" && strings.Contains(logged, tc.leak) {
		t.Fatalf("log of the refused restore holds the value of %s", tc.column)
	}
}
