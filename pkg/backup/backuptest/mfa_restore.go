package backuptest

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/installation"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
)

// MFARestoreStore is every port that the restore guards of the second factor
// use: the recovery codes, the TOTP factor, the persons, the audit log, the
// export of a backup, the stage of a restore and its swap. The swap is the
// restore of a caller who holds server:restore-access: it replaces the access
// tables.
type MFARestoreStore interface {
	mfa.RecoveryCodeStore
	stepup.TOTPStore
	principal.RecordStore
	audit.Store
	backup.PortableExporter
	backup.PortableStager
	backup.Applier
	// AccessKeepingApplier is the swap of a caller who does not hold
	// server:restore-access: it keeps the access tables.
	backup.AccessKeepingApplier
}

// AuditFaulter is the fault that the cases of the denial entries of
// RunMFARestore need. Each store of RunMFARestore must implement it, or those
// cases fail.
type AuditFaulter interface {
	// FailAuditAppends makes each later append of an audit entry with the
	// action fail inside its transaction, so that the transaction rolls back.
	FailAuditAppends(t *testing.T, action string)
}

// MFARestoreFactory returns a fresh, empty store for one subtest of
// RunMFARestore.
type MFARestoreFactory func(t *testing.T) MFARestoreStore

// RunMFARestore runs the hostile tests of the restore rules of the second
// factor against the stores that newStore returns. Each test fails when its
// guard is removed:
//
//   - a restore of an older backup does not make a used recovery code valid
//     again: the restore leaves the table of the recovery codes empty;
//   - a restore does not end a lock and does not make a used step valid again:
//     the carry step takes the stricter live lock state into the restored
//     factor, also when the backup holds the factor as pending;
//   - a restore that replaces access leaves no attempts row of a factor that
//     the restored data does not have, and writes one audit entry with the
//     count;
//   - a restore that replaces access ends the lock of a factor that the
//     restored data does not hold, and writes one audit entry with the count;
//     a factor that the restored data holds keeps its lock and no entry;
//   - a restore that keeps access keeps the live recovery codes, so a used
//     code stays refused and the other codes stay valid, and writes no entry
//     of removed codes;
//   - the refusals of ConfirmTOTP, EnrollTOTP and ResetTOTP write their denial
//     entry in the transaction of the call: each refusal commits exactly one
//     entry and changes no factor, and a rollback of the transaction leaves
//     neither the entry nor the change of the call.
func RunMFARestore(t *testing.T, newStore MFARestoreFactory) {
	t.Helper()

	if newStore == nil {
		t.Fatal("backuptest.RunMFARestore needs a store factory")
	}

	for _, c := range mfaRestoreCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			c.test(t, newStore(t))
		})
	}
}

// mfaRestoreCase is one hostile test of RunMFARestore.
type mfaRestoreCase struct {
	test func(t *testing.T, s MFARestoreStore)
	name string
}

// mfaRestoreCases returns the hostile tests of RunMFARestore.
func mfaRestoreCases() []mfaRestoreCase {
	return []mfaRestoreCase{
		{
			name: "a restore of an older backup does not make a used recovery code valid again",
			test: testRestoreKeepsUsedRecoveryCode,
		},
		{
			name: "a restore does not end a lock and does not make a used step valid again",
			test: testRestoreKeepsLock,
		},
		{
			name: "a restore of a backup that holds the factor as pending does not end a lock and does not make " +
				"a used step valid again",
			test: testRestoreKeepsLockOnPendingFactor,
		},
		{
			name: "a restore that replaces access leaves no attempts row of a factor that the restored data does " +
				"not have, and writes one audit entry with the count",
			test: testRestoreDropsAttempts,
		},
		{
			name: "a restore that keeps access keeps the live recovery codes and writes no entry of removed codes",
			test: testRestoreKeepingAccessKeepsRecoveryCodes,
		},
		{
			name: "a restore that replaces access and removes no recovery code writes no recovery-code entry",
			test: testRestoreWithoutCodesWritesNoEntry,
		},
		{
			name: "a restore that replaces access and drops no attempt writes no dropped-attempts entry",
			test: testRestoreWithoutAttemptsWritesNoEntry,
		},
		{
			name: "a restore that replaces access ends the lock of a factor that the restored data does not hold, " +
				"and writes one audit entry with the count",
			test: testRestoreEndsLockOfFactorNotInBackup,
		},
		{
			name: "a restore that replaces access keeps the lock of a factor that the restored data holds and " +
				"writes no ended-lock entry",
			test: testRestoreKeepsLockOfFactorInBackup,
		},
		{
			name: "a restore that replaces access keeps the lock of a factor that replaced the restored factor of " +
				"its person, and writes no ended-lock entry",
			test: testRestoreKeepsLockOfLaterFactor,
		},
		{
			name: "a restore that replaces access and loses the disable of a factor writes one audit entry " +
				"for the factor",
			test: testRestoreRecordsLostDisable,
		},
		{
			name: "a restore that replaces access keeps the disable of a factor that the restored data holds",
			test: testRestoreKeepsDisableOfFactorInBackup,
		},
		{
			name: "a refused ConfirmTOTP writes its denial entry in its transaction, and a rollback removes both",
			test: testConfirmRefusalEntryInTransaction,
		},
		{
			name: "a refused EnrollTOTP writes its denial entry in its transaction, and a rollback removes both",
			test: testEnrollRefusalEntryInTransaction,
		},
		{
			name: "a refused ResetTOTP writes its denial entry in its transaction, and a rollback removes both",
			test: testResetRefusalEntryInTransaction,
		},
	}
}

const (
	mfaPerson = "prn-mfa-restore"
	mfaFactor = "tot-mfa-restore"
	// mfaLaterFactor is the factor that replaces mfaFactor after the backup.
	mfaLaterFactor = "tot-mfa-restore-later"
	// mfaCodes is the count of the recovery codes of a person.
	mfaCodes = mfa.RecoveryCodeCount
	// mfaUsedStep is the time step that the lock test uses before the restore.
	mfaUsedStep = int64(41)
	// mfaOlderStep is the step that a restore of the older backup would make valid
	// again, one step after the used one.
	mfaOlderStep = int64(40)
)

// mfaNow is the time of the rows that the tests write. It is the time of the
// real clock, with whole milliseconds, because a lock that ended before the
// restore is no lock.
func mfaNow() time.Time {
	return time.Now().UTC().Truncate(time.Millisecond)
}

// mfaEntry returns a valid audit entry in the scope @server.
func mfaEntry(at time.Time, action, object string) audit.Entry {
	return audit.Entry{
		At:            at,
		Namespace:     audit.ServerScope,
		Subject:       "admin",
		IDPSubject:    "",
		TokenID:       "",
		Action:        action,
		Object:        object,
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "",
		UserAgent:     "",
		Channel:       audit.ChannelAPI,
		Kind:          audit.KindChange,
		Outcome:       audit.OutcomeSuccess,
		RequestID:     "",
		ObjectID:      "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		PrincipalKind: "",
		JobID:         "",
		Reason:        "",
		Origin:        nil,
	}
}

// mfaCase is one case: the store, its context and the time of its rows.
type mfaCase struct {
	s   MFARestoreStore
	t   *testing.T
	now time.Time
	// factorID is the ID of the factor that the helpers enroll, confirm and
	// use.
	factorID string
	// attempted is the count of the attempts that the case sent.
	attempted int
}

func newMFACase(t *testing.T, s MFARestoreStore) *mfaCase {
	t.Helper()

	return &mfaCase{s: s, t: t, now: mfaNow(), factorID: mfaFactor, attempted: 0}
}

// person makes the person of the case.
func (c *mfaCase) person() {
	c.t.Helper()

	p := principal.Principal{
		CreatedAt:   c.now,
		UpdatedAt:   c.now,
		DisabledAt:  time.Time{},
		ID:          mfaPerson,
		Subject:     "person-mfa-restore",
		DisplayName: "Person of the restore case",
		Kind:        principal.KindPerson,
		Source:      principal.SourceLocal,
		Namespace:   "",
		GroupCount:  0,
		BreakGlass:  false,
	}

	create := mfaEntry(c.now, "person:create", principal.Ref(mfaPerson))

	if err := c.s.CreatePrincipal(c.t.Context(), p, create); err != nil {
		c.t.Fatalf("create the person: %v", err)
	}
}

// codes gives the person a set of recovery codes.
func (c *mfaCase) codes() []mfa.Digest {
	c.t.Helper()

	ds := make([]mfa.Digest, 0, mfaCodes)
	for i := range mfaCodes {
		ds = append(ds, mfa.DigestOf([]byte(fmt.Sprintf("mfa-restore-code-%d", i))))
	}

	e := mfaEntry(c.now, "person:replace-recovery-codes", "recovery-codes:"+mfaPerson)
	if err := c.s.ReplaceRecoveryCodes(c.t.Context(), mfaPerson, ds, e); err != nil {
		c.t.Fatalf("replace the recovery codes: %v", err)
	}

	return ds
}

// factor gives the person an active TOTP factor.
func (c *mfaCase) factor() {
	c.t.Helper()

	c.enroll()
	c.confirm()
}

// enroll gives the person a pending TOTP factor.
func (c *mfaCase) enroll() {
	c.t.Helper()

	f := c.pendingFactor(c.factorID)

	if err := c.s.EnrollTOTP(c.t.Context(), f, mfaEntry(c.now, "person:enroll-totp", "totp:"+c.factorID)); err != nil {
		c.t.Fatalf("enroll the factor: %v", err)
	}
}

// pendingFactor returns a new pending factor id of the person, whose wait
// ends one hour after the time of the case.
func (c *mfaCase) pendingFactor(id string) stepup.TOTP {
	return stepup.TOTP{
		ID:           id,
		PersonID:     mfaPerson,
		Sealed:       []byte("sealed-mfa-restore"),
		Pending:      true,
		PendingUntil: c.now.Add(time.Hour),
		LastStep:     0,
		Failures:     0,
		LockedUntil:  time.Time{},
		Disabled:     false,

		SignInFailures:    0,
		SignInLockedUntil: time.Time{},
	}
}

// confirm makes the pending TOTP factor of the person active.
func (c *mfaCase) confirm() {
	c.t.Helper()

	confirm := mfaEntry(c.now, "person:confirm-totp", "totp:"+c.factorID)
	if err := c.s.ConfirmTOTP(c.t.Context(), mfaPerson, c.factorID, c.now, confirm); err != nil {
		c.t.Fatalf("confirm the factor: %v", err)
	}
}

// attempt sends one wrong code of the person and returns its reservation.
func (c *mfaCase) attempt() stepup.Attempt {
	c.t.Helper()

	attempt := mfaEntry(c.now, "person:totp-attempt", "totp:"+c.factorID)
	lockout := mfaEntry(c.now, "person:totp-lockout", "totp:"+c.factorID)

	a, err := c.s.BeginTOTPAttempt(c.t.Context(), mfaPerson, c.now, attempt, lockout)
	if err != nil {
		c.t.Fatalf("begin an attempt: %v", err)
	}

	c.attempted++

	return a
}

// signIn sends one sign-in step of the person at the time at.
func (c *mfaCase) signIn(step int64, at time.Time) error {
	c.t.Helper()

	st := stepup.SignInStep{At: at, PersonID: mfaPerson, TOTPID: c.factorID, Step: step}

	return c.s.AcceptSignInStep(c.t.Context(), st, mfaEntry(at, "person:totp-sign-in-refused", "totp:"+c.factorID))
}

// lockSignIn sends the failed sign-in checks that lock the sign-in of the
// factor at the time of the case.
func (c *mfaCase) lockSignIn() {
	c.t.Helper()

	lockout := mfaEntry(c.now, "person:totp-sign-in-lockout", "totp:"+c.factorID)
	refusal := mfaEntry(c.now, "person:totp-sign-in-refused", "totp:"+c.factorID)

	failure := stepup.SignInFailure{At: c.now, PersonID: mfaPerson, TOTPID: c.factorID}

	for range stepup.TOTPSignInMaxFailures {
		if err := c.s.FailSignInStep(c.t.Context(), failure, lockout, refusal); err != nil {
			c.t.Fatalf("fail a sign-in check: %v", err)
		}
	}
}

// entriesOf returns the entries of the log with the action.
func (c *mfaCase) entriesOf(action string) []audit.Entry {
	c.t.Helper()

	listing, err := c.s.List(c.t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		c.t.Fatalf("list the audit entries: %v", err)
	}

	var out []audit.Entry

	for i := range listing.Entries {
		if listing.Entries[i].Action == action {
			out = append(out, listing.Entries[i])
		}
	}

	return out
}

// memorySink holds the bytes of each file of an export.
type memorySink struct {
	files map[string]*bytes.Buffer
}

// memoryWriter is the writer of one file of a memorySink.
type memoryWriter struct{ *bytes.Buffer }

// Close does nothing: the buffer stays in the sink.
func (memoryWriter) Close() error { return nil }

func (m *memorySink) open(path string) (io.WriteCloser, error) {
	buf := &bytes.Buffer{}
	m.files[path] = buf

	return memoryWriter{Buffer: buf}, nil
}

func (m *memorySink) read(path string) (io.ReadCloser, error) {
	buf, ok := m.files[path]
	if !ok {
		return nil, io.ErrUnexpectedEOF
	}

	return io.NopCloser(bytes.NewReader(buf.Bytes())), nil
}

// olderBackup is an export of the store as it was at one time: the older
// backup of a case.
type olderBackup struct {
	sink  *memorySink
	sum   backup.Summary
	files []backup.PortableFile
}

// export makes the older backup of the store as it is now.
func (c *mfaCase) export() *olderBackup {
	c.t.Helper()

	sink := &memorySink{files: map[string]*bytes.Buffer{}}

	sum, files, err := c.s.ExportPortable(c.t.Context(), sink.open)
	if err != nil {
		c.t.Fatalf("export the older backup: %v", err)
	}

	return &olderBackup{sink: sink, sum: sum, files: files}
}

// restore stages the older backup and swaps it in, as a caller who holds
// server:restore-access does.
func (c *mfaCase) restore(b *olderBackup) {
	c.t.Helper()

	c.stage(b)

	if err := c.s.ApplyStaging(c.t.Context()); err != nil {
		c.t.Fatalf("restore the older backup: %v", err)
	}
}

// restoreKeepingAccess stages the older backup and swaps it in, as a caller
// who does not hold server:restore-access does: the swap keeps the live access
// tables.
func (c *mfaCase) restoreKeepingAccess(b *olderBackup) {
	c.t.Helper()

	c.stage(b)

	if _, err := c.s.ApplyStagingKeepingAccess(c.t.Context()); err != nil {
		c.t.Fatalf("restore the older backup and keep access: %v", err)
	}
}

// stage stages the older backup.
func (c *mfaCase) stage(b *olderBackup) {
	c.t.Helper()

	opts := backup.StageOptions{
		BackupKind: installation.KindProduction,
		AllowDev:   false,
		RestoreAt:  time.Date(2100, time.January, 1, 0, 0, 0, 0, time.UTC),
	}

	if claimer, ok := c.s.(installation.KindStore); ok {
		if _, err := claimer.ClaimKind(c.t.Context(), installation.KindProduction); err != nil {
			c.t.Fatalf("claim the installation kind: %v", err)
		}
	}

	if _, err := c.s.StagePortable(c.t.Context(), b.sink.read, b.sum, b.files, opts); err != nil {
		c.t.Fatalf("stage the older backup: %v", err)
	}
}

func testRestoreKeepsUsedRecoveryCode(t *testing.T, s MFARestoreStore) {
	t.Helper()

	c := newMFACase(t, s)
	c.person()

	ds := c.codes()
	older := c.export()

	// The person uses one code after the older backup.
	use := mfaEntry(c.now, "person:use-recovery-code", "recovery-codes:"+mfaPerson)
	if left, err := s.UseRecoveryCode(t.Context(), mfaPerson, ds[0], use); err != nil || left != mfaCodes-1 {
		t.Fatalf("use a recovery code: left %d, err %v", left, err)
	}

	c.restore(older)

	// A backup carries no recovery code, so the restore leaves none: the used
	// code is refused, and so is each code of the set.
	for i, d := range ds {
		_, err := s.UseRecoveryCode(t.Context(), mfaPerson, d, mfaEntry(c.now, "person:use-recovery-code", "x"))
		if !errors.Is(err, mfa.ErrNotFound) {
			t.Errorf("code %d after the restore: err = %v, want ErrNotFound", i, err)
		}
	}

	if left, err := s.RecoveryCodesLeft(t.Context(), mfaPerson); err != nil || left != 0 {
		t.Fatalf("codes left after the restore = %d, err %v, want 0", left, err)
	}

	entries := c.entriesOf(backup.ActionClearedRecoveryCodes)
	if len(entries) != 1 || !strings.Contains(entries[0].Object, fmt.Sprintf("%d recovery codes", mfaCodes-1)) {
		t.Fatalf("entries of the removal of the recovery codes = %+v, want one that names %d codes", entries,
			mfaCodes-1)
	}

	if !strings.Contains(entries[0].Reason, "not valid again") {
		t.Fatalf("the reason of the removal of the recovery codes = %q, want one that says why", entries[0].Reason)
	}
}

func testRestoreWithoutCodesWritesNoEntry(t *testing.T, s MFARestoreStore) {
	t.Helper()

	c := newMFACase(t, s)
	c.person()

	// The person has no recovery code, so the restore removes none.
	older := c.export()

	c.restore(older)

	if entries := c.entriesOf(backup.ActionClearedRecoveryCodes); len(entries) != 0 {
		t.Fatalf("entries of the removal of the recovery codes = %+v, want none", entries)
	}
}

func testRestoreKeepingAccessKeepsRecoveryCodes(t *testing.T, s MFARestoreStore) {
	t.Helper()

	c := newMFACase(t, s)
	c.person()

	ds := c.codes()
	older := c.export()

	use := mfaEntry(c.now, "person:use-recovery-code", "recovery-codes:"+mfaPerson)
	if left, err := s.UseRecoveryCode(t.Context(), mfaPerson, ds[0], use); err != nil || left != mfaCodes-1 {
		t.Fatalf("use a recovery code: left %d, err %v", left, err)
	}

	c.restoreKeepingAccess(older)

	// The swap keeps the live codes: the used code stays refused, and the
	// person keeps the other codes.
	if _, err := s.UseRecoveryCode(t.Context(), mfaPerson, ds[0], use); !errors.Is(err, mfa.ErrNotFound) {
		t.Errorf("the used code after the restore: err = %v, want ErrNotFound", err)
	}

	if left, err := s.RecoveryCodesLeft(t.Context(), mfaPerson); err != nil || left != mfaCodes-1 {
		t.Fatalf("codes left after the restore = %d, err %v, want %d", left, err, mfaCodes-1)
	}

	if entries := c.entriesOf(backup.ActionClearedRecoveryCodes); len(entries) != 0 {
		t.Fatalf("entries of the removal of the recovery codes = %+v, want none", entries)
	}
}

func testRestoreKeepsLock(t *testing.T, s MFARestoreStore) {
	t.Helper()

	c := newMFACase(t, s)
	c.person()
	c.factor()

	// The older backup holds an unlocked factor that never saw a step.
	older := c.export()

	locked := c.lockLive()

	c.restore(older)

	c.wantStricter(locked)
	c.wantLockedAndUsed()
}

// lockLive uses a step, and then locks the step-up and the sign-in of the
// active factor. It returns the locked factor.
func (c *mfaCase) lockLive() stepup.TOTP {
	c.t.Helper()

	if err := c.signIn(mfaUsedStep, c.now); err != nil {
		c.t.Fatalf("use a step: %v", err)
	}

	for range stepup.TOTPLockLimit - c.attempted {
		c.attempt()
	}

	c.lockSignIn()

	locked, err := c.s.TOTP(c.t.Context(), mfaPerson)
	if err != nil || locked.LockedUntil.IsZero() || locked.Failures != stepup.TOTPLockLimit ||
		locked.SignInLockedUntil.IsZero() || locked.SignInFailures != stepup.TOTPSignInMaxFailures {
		c.t.Fatalf("the live factor before the restore: %+v, err %v, want a step-up lock and a sign-in lock", locked,
			err)
	}

	return locked
}

func testRestoreKeepsLockOnPendingFactor(t *testing.T, s MFARestoreStore) {
	t.Helper()

	c := newMFACase(t, s)
	c.person()
	c.enroll()

	// The older backup holds the factor of the person as pending only: it was
	// taken before the confirm.
	older := c.export()

	c.confirm()

	locked := c.lockLive()

	c.restore(older)

	// The restored factor is pending. The confirm makes it active and keeps
	// its lock state, so the person gets the stricter live state back.
	c.confirm()

	c.wantStricter(locked)
	c.wantLockedAndUsed()
}

// wantStricter fails the test unless the factor after the restore holds the
// lock state of the live factor before it.
func (c *mfaCase) wantStricter(live stepup.TOTP) {
	c.t.Helper()

	got, err := c.s.TOTP(c.t.Context(), mfaPerson)
	if err != nil {
		c.t.Fatalf("read the factor after the restore: %v", err)
	}

	weaker := got.Failures < live.Failures || got.LockedUntil.Before(live.LockedUntil) ||
		(live.Disabled && !got.Disabled) || got.LastStep < mfaUsedStep ||
		got.SignInFailures < live.SignInFailures || got.SignInLockedUntil.Before(live.SignInLockedUntil)
	if weaker {
		c.t.Fatalf("the factor after the restore is %+v, want the stricter live state of %+v", got, live)
	}
}

// wantLockedAndUsed fails the test unless an attempt is refused for the lock,
// and the step that the person used before the restore, and the step before
// it, are refused as used.
func (c *mfaCase) wantLockedAndUsed() {
	c.t.Helper()

	attempt := mfaEntry(c.now, "person:totp-attempt", "totp:"+c.factorID)
	lockout := mfaEntry(c.now, "person:totp-lockout", "totp:"+c.factorID)

	_, err := c.s.BeginTOTPAttempt(c.t.Context(), mfaPerson, c.now, attempt, lockout)
	if !errors.Is(err, stepup.ErrLocked) {
		c.t.Fatalf("an attempt after the restore: err = %v, want ErrLocked", err)
	}

	// The sign-in lock holds, also for a step that is higher than each used step.
	if err := c.signIn(mfaUsedStep+1, c.now); !errors.Is(err, stepup.ErrLocked) {
		c.t.Errorf("a new step after the restore: err = %v, want ErrLocked", err)
	}

	// After the sign-in lock the used steps stay used.
	after := c.now.Add(stepup.TOTPLockDuration)

	for _, step := range []int64{mfaUsedStep, mfaOlderStep} {
		if err := c.signIn(step, after); !errors.Is(err, stepup.ErrUsed) {
			c.t.Errorf("step %d after the restore: err = %v, want ErrUsed", step, err)
		}
	}
}

func testRestoreWithoutAttemptsWritesNoEntry(t *testing.T, s MFARestoreStore) {
	t.Helper()

	c := newMFACase(t, s)
	c.person()
	c.factor()

	// The live store has no attempt, so the restore drops none.
	older := c.export()

	c.restore(older)

	if entries := c.entriesOf(backup.ActionDroppedTOTPAttempts); len(entries) != 0 {
		t.Fatalf("entries of the dropped attempts = %+v, want none", entries)
	}

	// A person who has a factor in the restored data keeps the reservation,
	// also when the live factor has another ID than the restored one.
	c.wantKeepsAttemptsOfPersonWithFactor(older)
}

func testRestoreDropsAttempts(t *testing.T, s MFARestoreStore) {
	t.Helper()

	c := newMFACase(t, s)
	c.person()

	// The older backup holds the person and no factor.
	older := c.export()

	c.factor()

	const attempts = 2

	reserved := make([]stepup.Attempt, 0, attempts)
	for range attempts {
		reserved = append(reserved, c.attempt())
	}

	c.restore(older)

	if _, err := s.TOTP(t.Context(), mfaPerson); !errors.Is(err, stepup.ErrNotFound) {
		t.Fatalf("the factor after the restore: err = %v, want ErrNotFound", err)
	}

	for i, a := range reserved {
		refusal := mfaEntry(a.At, "person:totp-step-refused", "totp:"+a.TOTPID)

		if err := s.AcceptStep(t.Context(), a, mfaUsedStep, a.At, refusal); !errors.Is(err, stepup.ErrNotFound) {
			t.Errorf("reservation %d after the restore: err = %v, want ErrNotFound", i, err)
		}
	}

	entries := c.entriesOf(backup.ActionDroppedTOTPAttempts)
	if len(entries) != 1 || !strings.Contains(entries[0].Object, fmt.Sprintf("%d TOTP attempts", attempts)) {
		t.Fatalf("entries of the dropped attempts = %+v, want one that names %d attempts", entries, attempts)
	}

	// The factor was not locked, so no lock ended.
	if entries := c.entriesOf(backup.ActionEndedTOTPLocks); len(entries) != 0 {
		t.Fatalf("entries of the ended locks = %+v, want none for a factor with no lock", entries)
	}
}

// wantKeepsAttemptsOfPersonWithFactor replaces the factor of the person by
// another one, makes a reservation of it, and restores older, which holds the
// first factor. The restored data holds a factor of the person, so the restore
// drops no attempt and writes no entry, and the reservation still fails for
// the factor ID that its holder knows.
func (c *mfaCase) wantKeepsAttemptsOfPersonWithFactor(older *olderBackup) {
	c.t.Helper()

	c.factorID = mfaLaterFactor
	c.factor()

	reserved := c.attempt()

	c.restore(older)

	if entries := c.entriesOf(backup.ActionDroppedTOTPAttempts); len(entries) != 0 {
		c.t.Fatalf("entries of the dropped attempts = %+v, want none for a person who has a factor", entries)
	}

	refusal := mfaEntry(reserved.At, "person:totp-step-refused", "totp:"+reserved.TOTPID)

	err := c.s.AcceptStep(c.t.Context(), reserved, mfaUsedStep, reserved.At, refusal)
	if !errors.Is(err, stepup.ErrNotFound) {
		c.t.Errorf("the reservation after the restore: err = %v, want ErrNotFound", err)
	}
}

func testRestoreEndsLockOfFactorNotInBackup(t *testing.T, s MFARestoreStore) {
	t.Helper()

	c := newMFACase(t, s)
	c.person()

	// The older backup holds the person and no factor: the person enrolls the
	// factor after the backup, and the step-up and the sign-in lock it.
	older := c.export()

	c.factor()

	reserved := c.attempt()

	c.lockLive()

	c.restore(older)

	// The lock ended with the factor, and no attempts row of it stays.
	if _, err := s.TOTP(t.Context(), mfaPerson); !errors.Is(err, stepup.ErrNotFound) {
		t.Fatalf("the factor after the restore: err = %v, want ErrNotFound", err)
	}

	refusal := mfaEntry(reserved.At, "person:totp-step-refused", "totp:"+reserved.TOTPID)

	err := s.AcceptStep(t.Context(), reserved, mfaUsedStep, reserved.At, refusal)
	if !errors.Is(err, stepup.ErrNotFound) {
		t.Errorf("the reservation after the restore: err = %v, want ErrNotFound", err)
	}

	// A new factor of the person starts with no lock.
	c.factor()

	attempt := mfaEntry(c.now, "person:totp-attempt", "totp:"+mfaFactor)
	lockout := mfaEntry(c.now, "person:totp-lockout", "totp:"+mfaFactor)

	if _, err := s.BeginTOTPAttempt(t.Context(), mfaPerson, c.now, attempt, lockout); err != nil {
		t.Errorf("an attempt of the new factor after the restore: err = %v, want none", err)
	}

	entries := c.entriesOf(backup.ActionEndedTOTPLocks)
	if len(entries) != 1 || !strings.Contains(entries[0].Object, "1 locked TOTP factor") {
		t.Fatalf("entries of the ended locks = %+v, want one that names 1 locked factor", entries)
	}
}

// disableLive sends wrong codes of the active factor until the disable holds.
// Each attempt is in the past, a lock period after the one before, so that
// each lock has ended and only the disable holds at the time of the restore.
func (c *mfaCase) disableLive() {
	c.t.Helper()

	step := stepup.TOTPLockDuration + time.Second
	at := c.now.Add(-step * stepup.TOTPDisableLimit)

	for range stepup.TOTPDisableLimit {
		attempt := mfaEntry(at, "person:totp-attempt", "totp:"+c.factorID)
		lockout := mfaEntry(at, "person:totp-lockout", "totp:"+c.factorID)

		if _, err := c.s.BeginTOTPAttempt(c.t.Context(), mfaPerson, at, attempt, lockout); err != nil {
			c.t.Fatalf("begin an attempt to disable the factor: %v", err)
		}

		at = at.Add(step)
	}

	got, err := c.s.TOTP(c.t.Context(), mfaPerson)
	if err != nil || !got.Disabled || !got.LockedUntil.Before(c.now) {
		c.t.Fatalf("the live factor before the restore: %+v, err %v, want a disabled factor and no live lock",
			got, err)
	}
}

func testRestoreRecordsLostDisable(t *testing.T, s MFARestoreStore) {
	t.Helper()

	c := newMFACase(t, s)
	c.person()

	// The older backup holds the person and no factor, so the restore loses the
	// disable of the factor that the person enrolled after the backup.
	older := c.export()

	c.factor()
	c.disableLive()

	c.restore(older)

	if _, err := s.TOTP(t.Context(), mfaPerson); !errors.Is(err, stepup.ErrNotFound) {
		t.Fatalf("the factor after the restore: err = %v, want ErrNotFound", err)
	}

	// The loss of the disable has its own entry, which names the factor.
	entries := c.entriesOf(backup.ActionEndedTOTPDisable)
	if len(entries) != 1 || !strings.Contains(entries[0].Object, c.factorID) {
		t.Fatalf("entries of the ended disable = %+v, want one that names factor %s", entries, c.factorID)
	}

	// The disable left no live lock, so no lock ended.
	if entries := c.entriesOf(backup.ActionEndedTOTPLocks); len(entries) != 0 {
		t.Fatalf("entries of the ended locks = %+v, want none for a disabled factor with no live lock", entries)
	}
}

func testRestoreKeepsDisableOfFactorInBackup(t *testing.T, s MFARestoreStore) {
	t.Helper()

	c := newMFACase(t, s)
	c.person()
	c.factor()

	// The older backup holds the factor enabled. The live factor is disabled
	// after the backup, with no lock that still holds, so only the carry of the
	// disable keeps it.
	older := c.export()

	c.disableLive()

	c.restore(older)

	got, err := s.TOTP(t.Context(), mfaPerson)
	if err != nil || !got.Disabled {
		t.Fatalf("the factor after the restore: %+v, err %v, want a disabled factor", got, err)
	}

	attempt := mfaEntry(c.now, "person:totp-attempt", "totp:"+c.factorID)
	lockout := mfaEntry(c.now, "person:totp-lockout", "totp:"+c.factorID)

	_, err = s.BeginTOTPAttempt(t.Context(), mfaPerson, c.now, attempt, lockout)
	if !errors.Is(err, stepup.ErrDisabled) {
		t.Fatalf("an attempt after the restore: err = %v, want ErrDisabled", err)
	}

	if entries := c.entriesOf(backup.ActionEndedTOTPLocks); len(entries) != 0 {
		t.Fatalf("entries of the ended locks = %+v, want none for a factor that the restored data holds", entries)
	}

	if entries := c.entriesOf(backup.ActionEndedTOTPDisable); len(entries) != 0 {
		t.Fatalf("entries of the ended disable = %+v, want none for a factor that the restored data holds", entries)
	}

	// The carry changed the restored factor from enabled to disabled: it is an
	// automatic action, so it has one entry for that factor.
	entries := c.entriesOf(backup.ActionCarriedTOTPDisable)
	if len(entries) != 1 || !strings.Contains(entries[0].Object, c.factorID) {
		t.Fatalf("entries of the carried disable = %+v, want one that names factor %s", entries, c.factorID)
	}
}

func testRestoreKeepsLockOfFactorInBackup(t *testing.T, s MFARestoreStore) {
	t.Helper()

	c := newMFACase(t, s)
	c.person()
	c.factor()

	// The older backup holds the factor, so the restore keeps its lock.
	older := c.export()

	locked := c.lockLive()

	c.restore(older)

	c.wantStricter(locked)
	c.wantLockedAndUsed()

	if entries := c.entriesOf(backup.ActionEndedTOTPLocks); len(entries) != 0 {
		t.Fatalf("entries of the ended locks = %+v, want none for a factor that the restored data holds", entries)
	}
}

func testRestoreKeepsLockOfLaterFactor(t *testing.T, s MFARestoreStore) {
	t.Helper()

	c := newMFACase(t, s)
	c.person()
	c.factor()

	// The older backup holds the first factor of the person.
	older := c.export()

	// After the backup, a second factor of the person replaces the first one,
	// and the step-up and the sign-in lock the second factor.
	c.factorID = mfaLaterFactor
	c.factor()

	locked := c.lockLive()

	c.restore(older)

	// The restored data holds the first factor of the person. The lock of the
	// second factor goes to it, so the lock holds and no lock ended.
	c.factorID = mfaFactor

	c.wantStricter(locked)

	// The sign-in with the restored factor is refused with ErrLocked, and the
	// refusal has its audit entry.
	const refused = "person:totp-sign-in-refused"

	before := len(c.entriesOf(refused))

	if err := c.signIn(mfaUsedStep+1, c.now); !errors.Is(err, stepup.ErrLocked) {
		t.Fatalf("a sign-in with the restored factor: err = %v, want ErrLocked", err)
	}

	if got := len(c.entriesOf(refused)); got != before+1 {
		t.Fatalf("entries of the refused sign-in = %d, want %d", got, before+1)
	}

	c.wantLockedAndUsed()

	if entries := c.entriesOf(backup.ActionEndedTOTPLocks); len(entries) != 0 {
		t.Fatalf("entries of the ended locks = %+v, want none for a person whose restored data holds a factor",
			entries)
	}
}

const (
	// mfaAbsentPerson is a person ID that no person has.
	mfaAbsentPerson = "prn-mfa-absent"
	// mfaAfterWait is a time after the end of the wait of a pending factor,
	// from the time of the case.
	mfaAfterWait = 2 * time.Hour
)

// mfaCall is one call of a case of the denial entries, with the entry e of
// the call. want is the error of the call, or nil for a call that passes.
type mfaCall struct {
	call func(e audit.Entry) error
	want error
	name string
}

// wantDenialEntries sends each refused call with an entry of the action. Each
// call must return its error and commit exactly one entry of the action.
func (c *mfaCase) wantDenialEntries(action string, calls []mfaCall) {
	c.t.Helper()

	for _, mc := range calls {
		before := len(c.entriesOf(action))

		if err := mc.call(mfaEntry(c.now, action, "totp:"+c.factorID)); !errors.Is(err, mc.want) {
			c.t.Fatalf("%s: err = %v, want %v", mc.name, err, mc.want)
		}

		if got := len(c.entriesOf(action)); got != before+1 {
			c.t.Fatalf("%s: entries of %s = %d, want %d", mc.name, action, got, before+1)
		}
	}
}

// wantRolledBack makes each append of an entry of the action fail inside its
// transaction, and sends each refused call and then the call pass again. Each
// call must fail and leave no entry of the action. The caller checks that the
// change of pass is gone too.
func (c *mfaCase) wantRolledBack(action string, refusals []mfaCall, pass mfaCall) {
	c.t.Helper()

	faulter, ok := c.s.(AuditFaulter)
	if !ok {
		c.t.Fatalf("the store %T has no audit fault: implement backuptest.AuditFaulter", c.s)
	}

	faulter.FailAuditAppends(c.t, action)

	for _, mc := range refusals {
		c.wantFailedAppend(action, mc)
	}

	c.wantFailedAppend(action, pass)
}

// wantFailedAppend sends the call mc while the append of its entry fails. The
// call must fail and leave no entry of the action.
func (c *mfaCase) wantFailedAppend(action string, mc mfaCall) {
	c.t.Helper()

	before := len(c.entriesOf(action))

	if err := mc.call(mfaEntry(c.now, action, "totp:"+c.factorID)); err == nil {
		c.t.Fatalf("%s with a failed append of its entry: err = nil, want an error", mc.name)
	}

	if got := len(c.entriesOf(action)); got != before {
		c.t.Fatalf("%s with a failed append of its entry: entries of %s = %d, want %d", mc.name, action, got, before)
	}
}

// activeFactor returns the active factor of the person.
func (c *mfaCase) activeFactor() stepup.TOTP {
	c.t.Helper()

	f, err := c.s.TOTP(c.t.Context(), mfaPerson)
	if err != nil {
		c.t.Fatalf("read the active factor: %v", err)
	}

	return f
}

// wantActive fails the case unless the active factor of the person is want.
func (c *mfaCase) wantActive(want stepup.TOTP) {
	c.t.Helper()

	if got := c.activeFactor(); !reflect.DeepEqual(got, want) {
		c.t.Fatalf("the active factor = %+v, want %+v", got, want)
	}
}

// wantNoActiveFactor fails the case unless the person has no active factor.
func (c *mfaCase) wantNoActiveFactor() {
	c.t.Helper()

	if f, err := c.s.TOTP(c.t.Context(), mfaPerson); !errors.Is(err, stepup.ErrNotFound) {
		c.t.Fatalf("the active factor = %+v, err = %v; want ErrNotFound", f, err)
	}
}

func testConfirmRefusalEntryInTransaction(t *testing.T, s MFARestoreStore) {
	t.Helper()

	c := newMFACase(t, s)
	c.person()
	c.enroll()

	const action = "person:confirm-totp-case"

	refusals := []mfaCall{
		{
			name: "a confirm of a factor that does not exist", want: stepup.ErrNotFound,
			call: func(e audit.Entry) error {
				return c.s.ConfirmTOTP(t.Context(), mfaPerson, "tot-mfa-none", c.now, e)
			},
		},
		{
			name: "a confirm after the end of the wait", want: stepup.ErrExpired,
			call: func(e audit.Entry) error {
				return c.s.ConfirmTOTP(t.Context(), mfaPerson, c.factorID, c.now.Add(mfaAfterWait), e)
			},
		},
	}

	c.wantDenialEntries(action, refusals)
	c.wantNoActiveFactor()

	pass := mfaCall{
		name: "a confirm that passes", want: nil,
		call: func(e audit.Entry) error { return c.s.ConfirmTOTP(t.Context(), mfaPerson, c.factorID, c.now, e) },
	}

	c.wantRolledBack(action, refusals, pass)

	// The rollback removed the change of the confirm with its entry: the factor
	// stays pending, and a later confirm makes it active.
	c.wantNoActiveFactor()
	c.confirm()
}

func testEnrollRefusalEntryInTransaction(t *testing.T, s MFARestoreStore) {
	t.Helper()

	c := newMFACase(t, s)
	c.person()
	c.factor()

	active := c.activeFactor()

	const action = "person:enroll-totp-case"

	refusals := []mfaCall{
		{
			name: "an enroll with a factor ID in use", want: stepup.ErrInvalid,
			call: func(e audit.Entry) error {
				f := c.pendingFactor(c.factorID)
				f.Sealed = []byte("sealed-mfa-restore-other")

				return c.s.EnrollTOTP(t.Context(), f, e)
			},
		},
		{
			name: "an enroll of a person that does not exist", want: stepup.ErrInvalid,
			call: func(e audit.Entry) error {
				f := c.pendingFactor(mfaLaterFactor)
				f.PersonID = mfaAbsentPerson

				return c.s.EnrollTOTP(t.Context(), f, e)
			},
		},
	}

	c.wantDenialEntries(action, refusals)
	c.wantActive(active)

	pass := mfaCall{
		name: "an enroll that passes", want: nil,
		call: func(e audit.Entry) error { return c.s.EnrollTOTP(t.Context(), c.pendingFactor(mfaLaterFactor), e) },
	}

	c.wantRolledBack(action, refusals, pass)

	// The rollback removed the pending factor with its entry: a confirm finds
	// no pending factor, and the active factor did not change.
	c.wantActive(active)

	confirm := mfaEntry(c.now, "person:confirm-totp", "totp:"+mfaLaterFactor)

	err := c.s.ConfirmTOTP(t.Context(), mfaPerson, mfaLaterFactor, c.now, confirm)
	if !errors.Is(err, stepup.ErrNotFound) {
		t.Fatalf("a confirm of the rolled-back factor: err = %v, want ErrNotFound", err)
	}
}

func testResetRefusalEntryInTransaction(t *testing.T, s MFARestoreStore) {
	t.Helper()

	c := newMFACase(t, s)
	c.person()
	c.factor()

	active := c.activeFactor()

	const action = "person:reset-totp-case"

	refusals := []mfaCall{
		{
			name: "a reset of a person ID that is not valid", want: stepup.ErrInvalid,
			call: func(e audit.Entry) error { return c.s.ResetTOTP(t.Context(), mfaPerson+"' OR '1'='1", e) },
		},
	}

	c.wantDenialEntries(action, refusals)
	c.wantActive(active)

	pass := mfaCall{
		name: "a reset that passes", want: nil,
		call: func(e audit.Entry) error { return c.s.ResetTOTP(t.Context(), mfaPerson, e) },
	}

	c.wantRolledBack(action, refusals, pass)

	// The rollback removed the delete of the factors with its entry: the active
	// factor stays.
	c.wantActive(active)
}
