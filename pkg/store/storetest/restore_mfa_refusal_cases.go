package storetest

import (
	"context"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/identity"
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

	// The entry names the cause of the refusal: the error text that the
	// restore record keeps.
	if reason := failures[0].Reason; reason != row.Error || !strings.Contains(reason, backup.ErrCorrupt.Error()) {
		t.Fatalf("reason of the failure entry of restore %s = %q, want %q", id, reason, row.Error)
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
