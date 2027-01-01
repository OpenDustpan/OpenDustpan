package backuptest

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/mfa"
)

// MFARestoreStore is every port that the second-factor restore suite needs:
// the ports of the agent restore suite, the TOTP and recovery code ports, the
// audit log, and two hooks of the test of the adapter.
type MFARestoreStore interface {
	AgentRestoreStore
	stepup.TOTPStore
	mfa.RecoveryCodeStore
	audit.Store
	// FailAppendOf makes each later append of an entry about object fail,
	// inside the transaction of the write.
	FailAppendOf(object string)
	// TOTPAttemptRows returns the count of the rows of mfa_totp_attempts of
	// the person personID.
	TOTPAttemptRows(personID string) int
}

// MFARestoreFactory returns a fresh store for one subtest.
type MFARestoreFactory func(t *testing.T) MFARestoreStore

// The counts of the suite.
const (
	// mfaLockLimit is the count of wrong step-up codes that locks a factor.
	mfaLockLimit = stepup.TOTPLockLimit
	// mfaDisableRounds is the count of lock rounds that disables a factor.
	mfaDisableRounds = stepup.TOTPDisableLimit / stepup.TOTPLockLimit
	// mfaPendingFor is how long an enrolled factor waits for its confirm.
	mfaPendingFor = 10 * time.Minute
	// mfaStepSeconds is the length of one TOTP time step.
	mfaStepSeconds = 30
)

// RunMFARestore runs the hostile tests of the backup and restore rules of the
// second factors. Each test fails when its guard is removed.
func RunMFARestore(t *testing.T, newStore MFARestoreFactory) {
	t.Helper()

	cases := []mfaRestoreCase{
		{name: "a restore of an older backup does not make a used recovery code valid again", test: testMFAUsedCode},
		{
			name: "a restore does not end a lock and does not make a used step valid again",
			test: testMFALockAndStepKept,
		},
		{
			name: "a restore that replaces access drops the attempts of a person with no restored factor",
			test: testMFADroppedAttempts,
		},
		{
			name: "a restore ends the lock of a factor whose person has no restored factor, with one entry",
			test: testMFAEndedLock,
		},
		{
			name: "a restore that keeps access keeps the live factor and its lock, and writes no carry entry",
			test: testMFAKeepAccessKeepsFactor,
		},
		{
			name: "the lock of a factor enrolled after the backup carries over to the restored factor of the person",
			test: testMFALockMatchedByPerson,
		},
		{name: "a restore that removes recovery codes writes one entry with the count", test: testMFAClearedCodes},
		{
			name: "a restore that removes no recovery code and a swap that keeps access write no code entry",
			test: testMFANoCodeEntry,
		},
		{
			name: "the refusals of ConfirmTOTP, EnrollTOTP and ResetTOTP write their entry in their transaction",
			test: testMFARefusalEntries,
		},
	}

	for _, carry := range carryCases() {
		cases = append(cases, carry...)
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.test(t, newStore)
		})
	}
}

// mfaRestoreCase is one case of RunMFARestore.
type mfaRestoreCase struct {
	test func(t *testing.T, newStore MFARestoreFactory)
	name string
}

// carryTOTPLocks is the name of the step that keeps the live lock and the live
// disable of a TOTP factor. A test of the store suite compares it with the table
// of the ended records. This package is domain code, so it cannot import the
// table.
const carryTOTPLocks = "totp-locks"

// carryCases returns the cases of each step of the swap that carries ends over
// and that this suite proves, by the name of the step.
func carryCases() map[string][]mfaRestoreCase {
	return map[string][]mfaRestoreCase{
		carryTOTPLocks: {
			{name: "a restored factor keeps the live lock of its person", test: testMFARestoredFactorKeepsLock},
			{name: "a restore that loses the disable of a factor writes one entry for it", test: testMFACarriedDisable},
		},
	}
}

// CarriedEnds returns the names of the steps that RunMFARestore proves.
func CarriedEnds() []string {
	out := make([]string, 0, len(carryCases()))
	for step := range carryCases() {
		out = append(out, step)
	}

	slices.Sort(out)

	return out
}

// mfaRig is one store of a case, with the time of its writes.
type mfaRig struct {
	t   *testing.T
	s   MFARestoreStore
	now time.Time
	n   int
}

// mfaBackup is one portable export of a store.
type mfaBackup struct {
	files map[string][]byte
	sum   backup.Summary
	descs []backup.PortableFile
}

func newMFARig(t *testing.T, newStore MFARestoreFactory) *mfaRig {
	t.Helper()

	return &mfaRig{t: t, s: newStore(t), now: agentNow(), n: 0}
}

// entry returns a new audit entry of the scope @server with outcome, with an
// object that no other entry of the rig has.
func (r *mfaRig) entry(outcome audit.Outcome) audit.Entry {
	r.n++

	var e audit.Entry
	e.Subject = "prn-admin"
	e.Channel = audit.ChannelStartup
	e.Kind = audit.KindSecurity
	e.Action = "mfa:restore-case"
	e.Object = fmt.Sprintf("mfa-restore-case-%d", r.n)
	e.Outcome = outcome
	e.Namespace = audit.ServerScope
	e.At = r.now

	return e
}

// person seeds the person id.
func (r *mfaRig) person(id string) {
	r.t.Helper()

	seedAgentPerson(r.t, r.s, id, id+"@example.com")
}

// activeFactor enrolls and confirms the factor id of the person.
func (r *mfaRig) activeFactor(person, id string) {
	r.t.Helper()

	var f stepup.TOTP
	f.ID = id
	f.PersonID = person
	f.Sealed = []byte{1, 2, 3}
	f.Pending = true
	f.PendingUntil = r.now.Add(mfaPendingFor)

	err := r.s.EnrollTOTP(
		r.t.Context(),
		f,
		r.entry(audit.OutcomeSuccess),
		r.entry(audit.OutcomeDenied),
	)
	if err != nil {
		r.t.Fatalf("enroll factor %s: %v", id, err)
	}

	_, err = r.s.ConfirmTOTP(
		r.t.Context(),
		stepup.TOTPConfirm{PersonID: person, ID: id, Step: 1, At: r.now, Generation: 0},
		r.entry(audit.OutcomeSuccess),
		r.entry(audit.OutcomeDenied),
	)
	if err != nil {
		r.t.Fatalf("confirm factor %s: %v", id, err)
	}
}

// begin reserves one step-up attempt of the person at at.
func (r *mfaRig) begin(person string, at time.Time) (stepup.Attempt, error) {
	return r.s.BeginTOTPAttempt(r.t.Context(), person, at, r.entry(audit.OutcomeSuccess), r.entry(audit.OutcomeSuccess))
}

// lockStepUp reserves attempts of the person until the step-up lock holds.
func (r *mfaRig) lockStepUp(person string) {
	r.t.Helper()

	for i := range mfaLockLimit {
		if _, err := r.begin(person, r.now); err != nil {
			r.t.Fatalf("attempt %d of %s: %v", i, person, err)
		}
	}

	r.mustStepUpLocked(person)
}

// lockSignIn counts failed sign-in checks of the factor until the sign-in
// lock holds.
func (r *mfaRig) lockSignIn(person, factor string) {
	r.t.Helper()

	for i := range stepup.TOTPSignInMaxFailures {
		err := r.s.FailSignInStep(
			r.t.Context(),
			stepup.TOTPRef{PersonID: person, ID: factor},
			r.now,
			r.entry(audit.OutcomeDenied),
			r.entry(audit.OutcomeSuccess),
		)
		if err != nil {
			r.t.Fatalf("failed sign-in check %d of %s: %v", i, factor, err)
		}
	}

	r.mustSignInLocked(person, factor)
}

// step returns the time step of now.
func (r *mfaRig) step() int64 {
	return r.now.Unix() / mfaStepSeconds
}

// mustStepUpLocked fails the test when the step-up of the person is not
// locked.
func (r *mfaRig) mustStepUpLocked(person string) {
	r.t.Helper()

	if _, err := r.begin(person, r.now); !errors.Is(err, stepup.ErrLocked) {
		r.t.Fatalf("step-up of %s: err = %v, want ErrLocked", person, err)
	}
}

// mustSignInLocked fails the test when the sign-in with factor is not
// locked.
func (r *mfaRig) mustSignInLocked(person, factor string) {
	r.t.Helper()

	err := r.s.AcceptSignInStep(
		r.t.Context(),
		stepup.TOTPRef{PersonID: person, ID: factor},
		r.step()+1,
		r.now,
		r.entry(audit.OutcomeDenied),
	)
	if !errors.Is(err, stepup.ErrLocked) {
		r.t.Fatalf("sign-in of %s with %s: err = %v, want ErrLocked", person, factor, err)
	}
}

// backup exports the store.
func (r *mfaRig) backup() mfaBackup {
	r.t.Helper()

	files, sum, descs := exportAgentStore(r.t, r.s)

	return mfaBackup{files: files, sum: sum, descs: descs}
}

// replaceAccess stages b and applies it with the access tables of b, as a
// caller with server:restore-access does.
func (r *mfaRig) replaceAccess(b mfaBackup) {
	r.t.Helper()

	stageAgentBackup(r.t, r.s, b.files, b.sum, b.descs)

	if err := r.s.ApplyStaging(r.t.Context()); err != nil {
		r.t.Fatalf("apply the backup that replaces access: %v", err)
	}
}

// keepAccess stages b and applies it with the live access tables.
func (r *mfaRig) keepAccess(b mfaBackup) {
	r.t.Helper()

	stageAgentBackup(r.t, r.s, b.files, b.sum, b.descs)

	if _, err := r.s.ApplyStagingKeepingAccess(r.t.Context()); err != nil {
		r.t.Fatalf("apply the backup that keeps access: %v", err)
	}
}

// entriesOf returns the entries of the scope @server with the action.
func (r *mfaRig) entriesOf(action string) []audit.Entry {
	r.t.Helper()

	listing, err := r.s.List(r.t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		r.t.Fatalf("list the audit log: %v", err)
	}

	var out []audit.Entry

	for i := range listing.Entries {
		if listing.Entries[i].Action == action {
			out = append(out, listing.Entries[i])
		}
	}

	return out
}

// mustOneEntry fails the test unless the log holds exactly one entry with
// the action, whose object is object and whose reason is not empty.
func (r *mfaRig) mustOneEntry(action, object string) audit.Entry {
	r.t.Helper()

	got := r.entriesOf(action)
	if len(got) != 1 {
		r.t.Fatalf("entries of %s = %d, want 1", action, len(got))
	}

	if got[0].Object != object || got[0].Reason == "" || got[0].Subject != "@server" {
		r.t.Fatalf("entry of %s = %q (reason %q, subject %q), want %q with a reason, by @server",
			action, got[0].Object, got[0].Reason, got[0].Subject, object)
	}

	return got[0]
}

// codes returns count digests of recovery codes of the set.
func codes(set string, count int) []mfa.Digest {
	out := make([]mfa.Digest, 0, count)
	for i := range count {
		out = append(out, mfa.DigestOf(fmt.Appendf(nil, "recovery-%s-%d", set, i)))
	}

	return out
}

// testMFAUsedCode uses a recovery code after a backup and restores the backup
// with server:restore-access: the code is refused and the person holds no
// code. The test fails when the restore keeps or brings back the rows of
// mfa_recovery_codes.
func testMFAUsedCode(t *testing.T, newStore MFARestoreFactory) {
	t.Helper()

	r := newMFARig(t, newStore)
	r.person("prn-code")

	ds := codes("a", mfa.RecoveryCodeCount)
	err := r.s.ReplaceRecoveryCodes(
		t.Context(),
		"prn-code",
		ds,
		r.entry(audit.OutcomeSuccess),
		r.entry(audit.OutcomeDenied),
	)
	if err != nil {
		t.Fatalf("store recovery codes: %v", err)
	}

	b := r.backup()

	_, useErr := r.s.UseRecoveryCode(
		t.Context(),
		"prn-code",
		ds[0],
		r.entry(audit.OutcomeSuccess),
		r.entry(audit.OutcomeDenied),
	)
	if useErr != nil {
		t.Fatalf("use a recovery code: %v", useErr)
	}

	r.replaceAccess(b)

	_, useErr = r.s.UseRecoveryCode(
		t.Context(),
		"prn-code",
		ds[0],
		r.entry(audit.OutcomeSuccess),
		r.entry(audit.OutcomeDenied),
	)
	if useErr == nil {
		t.Fatal("the used recovery code works again after the restore")
	}

	if left, err := r.s.RecoveryCodesLeft(t.Context(), "prn-code"); err != nil || left != 0 {
		t.Fatalf("recovery codes after the restore = %d, %v; want 0, nil", left, err)
	}
}

// testMFALockAndStepKept locks a factor for the step-up and the sign-in and
// uses a step after a backup, and restores the backup with server:restore-
// access: the factor stays locked for both and the used step stays used. The
// test fails when the carry step is removed.
func testMFALockAndStepKept(t *testing.T, newStore MFARestoreFactory) {
	t.Helper()

	r := newMFARig(t, newStore)
	r.person("prn-lock")
	r.activeFactor("prn-lock", "tot-lock")

	b := r.backup()

	err := r.s.AcceptSignInStep(
		t.Context(),
		stepup.TOTPRef{PersonID: "prn-lock", ID: "tot-lock"},
		r.step(),
		r.now,
		r.entry(audit.OutcomeDenied),
	)
	if err != nil {
		t.Fatalf("use a step: %v", err)
	}

	r.lockStepUp("prn-lock")
	r.lockSignIn("prn-lock", "tot-lock")

	r.replaceAccess(b)

	r.mustStepUpLocked("prn-lock")
	r.mustSignInLocked("prn-lock", "tot-lock")

	f, err := r.s.TOTP(t.Context(), "prn-lock")
	if err != nil || f.LastStep < r.step() {
		t.Fatalf("factor after the restore = %+v, %v; want the used step %d", f, err, r.step())
	}
}

// testMFADroppedAttempts reserves attempts of a factor that the person
// enrolled after the backup, and restores the backup with server:restore-
// access: no attempts row of the person stays, and one entry gives the count.
// The test fails when the delete step is removed.
func testMFADroppedAttempts(t *testing.T, newStore MFARestoreFactory) {
	t.Helper()

	r := newMFARig(t, newStore)
	r.person("prn-drop")

	b := r.backup()

	r.activeFactor("prn-drop", "tot-drop")

	for range 2 {
		if _, err := r.begin("prn-drop", r.now); err != nil {
			t.Fatalf("reserve an attempt: %v", err)
		}
	}

	r.replaceAccess(b)

	if n := r.s.TOTPAttemptRows("prn-drop"); n != 0 {
		t.Fatalf("attempts rows of the person after the restore = %d, want 0", n)
	}

	r.mustOneEntry(backup.ActionDroppedTOTPAttempts, "restore deleted 2 TOTP attempts")
}

// testMFAEndedLock locks a factor that the person enrolled after the backup,
// and restores the backup with server:restore-access: the factor and its lock
// end, no attempts row stays, and exactly one entry gives the count of such
// factors. The test fails when the entry is removed.
func testMFAEndedLock(t *testing.T, newStore MFARestoreFactory) {
	t.Helper()

	r := newMFARig(t, newStore)
	r.person("prn-end")

	b := r.backup()

	r.activeFactor("prn-end", "tot-end")
	r.lockStepUp("prn-end")

	r.replaceAccess(b)

	if _, err := r.s.TOTP(t.Context(), "prn-end"); !errors.Is(err, stepup.ErrNotFound) {
		t.Fatalf("factor after the restore: err = %v, want ErrNotFound", err)
	}

	if n := r.s.TOTPAttemptRows("prn-end"); n != 0 {
		t.Fatalf("attempts rows of the person after the restore = %d, want 0", n)
	}

	e := r.mustOneEntry(backup.ActionEndedTOTPLocks, "restore ended the lock of 1 locked TOTP factor")
	if !strings.Contains(e.Reason, "does not hold the factor") {
		t.Fatalf("reason of the ended lock = %q, want the factor that the restored data does not hold", e.Reason)
	}
}

// testMFARestoredFactorKeepsLock locks a factor that the backup holds: after
// the restore the factor keeps the lock.
func testMFARestoredFactorKeepsLock(t *testing.T, newStore MFARestoreFactory) {
	t.Helper()

	r := newMFARig(t, newStore)
	r.person("prn-keep")
	r.activeFactor("prn-keep", "tot-keep")

	b := r.backup()

	r.lockStepUp("prn-keep")
	r.replaceAccess(b)
	r.mustStepUpLocked("prn-keep")

	if got := r.entriesOf(backup.ActionEndedTOTPLocks); len(got) != 0 {
		t.Fatalf("ended lock entries = %d, want 0: the restored data holds the factor", len(got))
	}
}

// testMFAKeepAccessKeepsFactor resets the factor of the backup, enrolls
// another factor and locks it, and restores the backup with the live access
// tables: the live factor and its locks stay, the factor of the backup does
// not come back, and the restore writes no carry entry. The test fails when
// the table of the factors is not an access table.
func testMFAKeepAccessKeepsFactor(t *testing.T, newStore MFARestoreFactory) {
	t.Helper()

	r := newMFARig(t, newStore)
	r.person("prn-kept")
	r.activeFactor("prn-kept", "tot-old")

	b := r.backup()

	resetErr := r.s.ResetTOTP(
		t.Context(),
		"prn-kept",
		r.entry(audit.OutcomeSuccess),
		r.entry(audit.OutcomeDenied),
	)
	if resetErr != nil {
		t.Fatalf("reset the factor: %v", resetErr)
	}

	r.activeFactor("prn-kept", "tot-new")
	r.lockStepUp("prn-kept")
	r.lockSignIn("prn-kept", "tot-new")

	r.keepAccess(b)

	f, err := r.s.TOTP(t.Context(), "prn-kept")
	if err != nil || f.ID != "tot-new" {
		t.Fatalf("factor after the restore = %+v, %v; want the live factor tot-new", f, err)
	}

	r.mustStepUpLocked("prn-kept")
	r.mustSignInLocked("prn-kept", "tot-new")

	if got := r.entriesOf(backup.ActionCarriedTOTPLocks); len(got) != 0 {
		t.Fatalf("carried lock entries = %d, want 0: the swap kept the live factor", len(got))
	}
}

// testMFALockMatchedByPerson resets the factor of the backup, enrolls another
// factor and locks it, and restores the backup: the lock carries over to the
// restored factor of the same person, and the sign-in with the restored factor
// is refused with ErrLocked. The test fails when the match is made by factor
// ID.
func testMFALockMatchedByPerson(t *testing.T, newStore MFARestoreFactory) {
	t.Helper()

	r := newMFARig(t, newStore)
	r.person("prn-match")
	r.activeFactor("prn-match", "tot-old")

	b := r.backup()

	resetErr := r.s.ResetTOTP(
		t.Context(),
		"prn-match",
		r.entry(audit.OutcomeSuccess),
		r.entry(audit.OutcomeDenied),
	)
	if resetErr != nil {
		t.Fatalf("reset the factor: %v", resetErr)
	}

	r.activeFactor("prn-match", "tot-new")
	r.lockStepUp("prn-match")
	r.lockSignIn("prn-match", "tot-new")

	r.replaceAccess(b)

	f, err := r.s.TOTP(t.Context(), "prn-match")
	if err != nil || f.ID != "tot-old" {
		t.Fatalf("factor after the restore = %+v, %v; want the restored factor tot-old", f, err)
	}

	r.mustStepUpLocked("prn-match")
	r.mustSignInLocked("prn-match", "tot-old")
	r.mustOneEntry(backup.ActionCarriedTOTPLocks, "restore kept the live lock state in 1 restored TOTP factor")
}

// testMFAClearedCodes restores a backup with server:restore-access while the
// person holds recovery codes: the restore writes exactly one entry that names
// the reason and gives the count. The test fails when the entry is removed.
func testMFAClearedCodes(t *testing.T, newStore MFARestoreFactory) {
	t.Helper()

	r := newMFARig(t, newStore)
	r.person("prn-codes")

	b := r.backup()

	ds := codes("b", mfa.RecoveryCodeCount)
	err := r.s.ReplaceRecoveryCodes(
		t.Context(),
		"prn-codes",
		ds,
		r.entry(audit.OutcomeSuccess),
		r.entry(audit.OutcomeDenied),
	)
	if err != nil {
		t.Fatalf("store recovery codes: %v", err)
	}

	r.replaceAccess(b)

	e := r.mustOneEntry(backup.ActionClearedRecoveryCodes,
		fmt.Sprintf("restore removed %d recovery codes: each person must make new codes", mfa.RecoveryCodeCount))
	if !strings.Contains(e.Reason, "recovery codes") {
		t.Fatalf("reason of the cleared codes = %q, want the reason of the removal", e.Reason)
	}
}

// testMFANoCodeEntry restores with server:restore-access while no recovery
// code exists, and swaps a backup that keeps access while codes exist: neither
// writes an entry about recovery codes, and the swap that keeps access keeps
// the codes. The test fails when the entry is written for zero codes or in
// the swap that keeps access.
func testMFANoCodeEntry(t *testing.T, newStore MFARestoreFactory) {
	t.Helper()

	t.Run("replace access with no code", func(t *testing.T) {
		t.Parallel()

		r := newMFARig(t, newStore)
		r.person("prn-none")
		r.replaceAccess(r.backup())

		if got := r.entriesOf(backup.ActionClearedRecoveryCodes); len(got) != 0 {
			t.Fatalf("recovery code entries = %d, want 0", len(got))
		}
	})

	t.Run("keep access with codes", func(t *testing.T) {
		t.Parallel()

		r := newMFARig(t, newStore)
		r.person("prn-kept")

		b := r.backup()

		ds := codes("c", mfa.RecoveryCodeCount)
		err := r.s.ReplaceRecoveryCodes(
			t.Context(),
			"prn-kept",
			ds,
			r.entry(audit.OutcomeSuccess),
			r.entry(audit.OutcomeDenied),
		)
		if err != nil {
			t.Fatalf("store recovery codes: %v", err)
		}

		r.keepAccess(b)

		if got := r.entriesOf(backup.ActionClearedRecoveryCodes); len(got) != 0 {
			t.Fatalf("recovery code entries = %d, want 0", len(got))
		}

		if left, err := r.s.RecoveryCodesLeft(t.Context(), "prn-kept"); err != nil || left != mfa.RecoveryCodeCount {
			t.Fatalf("recovery codes after the swap = %d, %v; want %d", left, err, mfa.RecoveryCodeCount)
		}
	})
}

// testMFACarriedDisable disables a factor after a backup that holds it
// enabled, and restores the backup: the factor stays disabled and one entry
// names it. The test fails when the entry is removed.
func testMFACarriedDisable(t *testing.T, newStore MFARestoreFactory) {
	t.Helper()

	r := newMFARig(t, newStore)
	r.person("prn-off")
	r.activeFactor("prn-off", "tot-off")

	b := r.backup()

	// Each round counts up to the next lock. The next round starts after the
	// lock of the round before ends.
	for round := range mfaDisableRounds {
		at := r.now.Add(time.Duration(round) * (stepup.TOTPLockDuration + time.Minute))

		for i := range mfaLockLimit {
			if _, err := r.begin("prn-off", at); err != nil {
				t.Fatalf("attempt %d of round %d: %v", i, round, err)
			}
		}
	}

	if f, err := r.s.TOTP(t.Context(), "prn-off"); err != nil || !f.Disabled {
		t.Fatalf("factor before the restore = %+v, %v; want disabled", f, err)
	}

	r.replaceAccess(b)

	if f, err := r.s.TOTP(t.Context(), "prn-off"); err != nil || !f.Disabled {
		t.Fatalf("factor after the restore = %+v, %v; want disabled", f, err)
	}

	r.mustOneEntry(
		backup.ActionCarriedTOTPDisable,
		"restore kept the disable of TOTP factor tot-off of principal prn-off",
	)
}

// mfaRefusal is one refused call of the TOTP port, with the sentinel of its
// refusal.
type mfaRefusal struct {
	name string
	want error
	call func(r *mfaRig, e audit.Entry) error
}

// mfaRefusals are the refusals of ConfirmTOTP, EnrollTOTP and ResetTOTP.
func mfaRefusals() []mfaRefusal {
	return []mfaRefusal{
		{
			name: "confirm with no pending factor",
			want: stepup.ErrNotFound,
			call: func(r *mfaRig, e audit.Entry) error {
				_, err := r.s.ConfirmTOTP(
					r.t.Context(),
					stepup.TOTPConfirm{PersonID: "prn-refused", ID: "tot-none", Step: 1, At: r.now, Generation: 0},
					r.entry(audit.OutcomeSuccess),
					e,
				)

				return err
			},
		},
		{
			name: "enroll for a principal that does not exist",
			want: stepup.ErrInvalid,
			call: func(r *mfaRig, e audit.Entry) error {
				var f stepup.TOTP
				f.ID = "tot-refused"
				f.PersonID = "prn-missing"
				f.Sealed = []byte{1, 2, 3}
				f.Pending = true
				f.PendingUntil = r.now.Add(mfaPendingFor)

				return r.s.EnrollTOTP(
					r.t.Context(),
					f,
					r.entry(audit.OutcomeSuccess),
					e,
				)
			},
		},
		{
			name: "reset with a person ID that is not valid",
			want: stepup.ErrInvalid,
			call: func(r *mfaRig, e audit.Entry) error {
				return r.s.ResetTOTP(
					r.t.Context(),
					"prn refused",
					r.entry(audit.OutcomeSuccess),
					e,
				)
			},
		},
	}
}

// testMFARefusalEntries forces the refusal of each call: the call returns
// the refusal and its denial entry exists. Then it forces the refusal again
// with a failed append of the entry: the transaction rolls back the refusal
// and the entry together, so the call returns the error of the append, not
// the refusal, and no entry exists. The test fails when the entry is written
// outside the transaction of the refusal.
func testMFARefusalEntries(t *testing.T, newStore MFARestoreFactory) {
	t.Helper()

	for _, tc := range mfaRefusals() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := newMFARig(t, newStore)
			r.person("prn-refused")

			e := r.entry(audit.OutcomeDenied)
			if err := tc.call(r, e); !errors.Is(err, tc.want) {
				t.Fatalf("refused call: err = %v, want %v", err, tc.want)
			}

			r.mustDenied(e.Object, 1)

			failed := r.entry(audit.OutcomeDenied)
			r.s.FailAppendOf(failed.Object)

			err := tc.call(r, failed)
			if err == nil || errors.Is(err, tc.want) {
				t.Fatalf("refused call with a failed append: err = %v, want the append error and not %v", err, tc.want)
			}

			r.mustDenied(failed.Object, 0)
		})
	}
}

// mustDenied fails the test unless the log holds want denied entries about
// object.
func (r *mfaRig) mustDenied(object string, want int) {
	r.t.Helper()

	got := 0

	entries := r.entriesOf("mfa:restore-case")

	for i := range entries {
		if entries[i].Object == object && entries[i].Outcome == audit.OutcomeDenied {
			got++
		}
	}

	if got != want {
		r.t.Fatalf("denied entries about %s = %d, want %d", object, got, want)
	}
}
