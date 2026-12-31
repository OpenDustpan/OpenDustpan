package jobstore_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// errPrincipalLookup is the lookup error of lookupErrTx.
var errPrincipalLookup = errors.New("principal lookup failed")

// createTx is a jobstore.Tx for Create. It counts no open job and stores each
// inserted row in the embedded fake, so the write path of Create runs. The
// principals come from the embedded kindTx.
type createTx struct {
	kindTx
}

// CountOpen implements jobstore.Tx: no job is open.
func (createTx) CountOpen(context.Context, namespace.Name, string) (int, error) { return 0, nil }

// UnitNamespace implements jobstore.Tx: every unit is live in the test namespace.
func (createTx) UnitNamespace(context.Context, string) (namespace.Name, bool, error) {
	return testNamespace, true, nil
}

// InsertJob implements jobstore.Tx.
func (createTx) InsertJob(context.Context, jobstore.Row) error { return nil }

// lookupErrTx is a jobstore.Tx whose principal lookup fails.
type lookupErrTx struct {
	createTx
}

// PrincipalKind implements jobstore.Tx: the lookup fails.
func (lookupErrTx) PrincipalKind(context.Context, string, string) (identity.Kind, bool, error) {
	return "", false, errPrincipalLookup
}

// errUnitRead is the read error of unitTx.
var errUnitRead = errors.New("unit read failed")

// unitTx is a jobstore.Tx whose unit read answers ns, found and err, and that
// counts the inserted job rows.
type unitTx struct {
	createTx

	ns       namespace.Name
	found    bool
	err      error
	inserted *int
}

// UnitNamespace implements jobstore.Tx with the answer of the test.
func (u unitTx) UnitNamespace(context.Context, string) (namespace.Name, bool, error) {
	return u.ns, u.found, u.err
}

// InsertJob implements jobstore.Tx: it counts the row.
func (u unitTx) InsertJob(context.Context, jobstore.Row) error {
	*u.inserted++

	return nil
}

// TestCreateRefusesUnitOutsideFence proves that Create refuses, with
// job.ErrInvalid, job.ErrUnitOutsideFence and no row, a job whose unit ID names a unit of another
// namespace or no live unit, and a job whose unit read fails (fail closed).
func TestCreateRefusesUnitOutsideFence(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		ns      namespace.Name
		found   bool
		err     error
		wantErr error
	}{
		{name: "live unit of the fence namespace accepted", ns: testNamespace, found: true, err: nil, wantErr: nil},
		{name: "unit of another namespace refused", ns: "beta", found: true, err: nil, wantErr: job.ErrInvalid},
		{name: "unknown unit ID refused", ns: "", found: false, err: nil, wantErr: job.ErrInvalid},
		{name: "failed unit read refused", ns: "", found: false, err: errUnitRead, wantErr: job.ErrInvalid},
		// The read answers the fence namespace and found, so only the check of
		// the read error can refuse the job.
		{
			name: "failed unit read with a found unit refused",
			ns:   testNamespace, found: true, err: errUnitRead, wantErr: job.ErrInvalid,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			now := time.UnixMilli(testClockMs).UTC()
			base := settingTx{fakeTx: newFakeTx(now), settings: map[string]string{}, err: nil}
			inserted := 0
			tx := unitTx{
				createTx: createTx{kindTx{settingTx: base, principals: map[string]identity.Kind{}}},
				ns:       tc.ns, found: tc.found, err: tc.err, inserted: &inserted,
			}

			s := jobstore.New(changingRunner{tx: tx, beforeWrite: func() {}}, idempotency.JobStartRetention())

			_, _, err := s.Create(t.Context(), testJob(testUnit(t), now), nil, testFence(), nil)
			checkUnitRefusal(t, err, tc.wantErr, tc.err)

			if wantRows := map[bool]int{true: 1, false: 0}[tc.wantErr == nil]; inserted != wantRows {
				t.Errorf("inserted rows = %d, want %d", inserted, wantRows)
			}
		})
	}
}

// checkUnitRefusal fails t unless err is wantErr. A refusal must also be
// job.ErrUnitOutsideFence, so that the denial names the unit, and must hold
// neither the cause of a failed read nor its text: a caller must not reach the
// driver error with errors.Is or errors.As, and must not read its text.
func checkUnitRefusal(t *testing.T, err, wantErr, cause error) {
	t.Helper()

	if !errors.Is(err, wantErr) || (wantErr == nil) != (err == nil) {
		t.Fatalf("create = %v, want %v", err, wantErr)
	}

	if wantErr != nil && !errors.Is(err, job.ErrUnitOutsideFence) {
		t.Errorf("create = %v, want job.ErrUnitOutsideFence too", err)
	}

	if errors.Is(err, job.ErrCheckUnavailable) != (cause != nil) {
		t.Errorf("create = %v, want unavailable only for a failed read", err)
	}

	if cause == nil {
		return
	}

	wantText := "the unit of the job could not be checked: " + job.ErrInvalid.Error() + ": " + job.ErrUnitOutsideFence.Error()
	if err.Error() != wantText {
		t.Errorf("unit read refusal = %q, want %q", err, wantText)
	}

	if strings.Contains(err.Error(), cause.Error()) {
		t.Errorf("create = %v, want no text of the cause %v", err, cause)
	}

	if errors.Is(err, cause) {
		t.Errorf("create = %v, want the cause %v out of the error chain", err, cause)
	}

	if _, ok := errors.AsType[*driverError](err); ok {
		t.Errorf("create = %v, want no driver error in the error chain", err)
	}
}

// driverError stands for the error type of a database driver.
type driverError struct{ msg string }

func (e *driverError) Error() string { return e.msg }

// TestCreateUnitReadFailureHidesDriverError proves that the refusal of a failed
// unit read is job.ErrInvalid and job.ErrUnitOutsideFence, holds no text of
// the driver error, and is not errors.Is or errors.As that error.
func TestCreateUnitReadFailureHidesDriverError(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(testClockMs).UTC()
	base := settingTx{fakeTx: newFakeTx(now), settings: map[string]string{}, err: nil}
	cause := &driverError{msg: "driver: no such column: namespace_gone"}
	inserted := 0
	tx := unitTx{
		createTx: createTx{kindTx{settingTx: base, principals: map[string]identity.Kind{}}},
		ns:       "", found: false, err: cause, inserted: &inserted,
	}

	s := jobstore.New(changingRunner{tx: tx, beforeWrite: func() {}}, idempotency.JobStartRetention())

	_, _, err := s.Create(t.Context(), testJob(testUnit(t), now), nil, testFence(), nil)
	checkUnitRefusal(t, err, job.ErrInvalid, cause)

	if inserted != 0 {
		t.Errorf("inserted rows = %d, want 0", inserted)
	}
}

// TestCreateNoneAuthKinds proves that Create refuses an approval of a destroy
// with the authentication none unless the approver is a person. The setting is
// off, so the kind is the only rule that can refuse. Create accepts the none
// authentication for another operation, because the gate opens on such a job
// when the setting is off, and Apply and the reconcile gate decide what the
// approval is worth.
func TestCreateNoneAuthKinds(t *testing.T) {
	t.Parallel()

	const subject = "ada"

	tests := []struct {
		name      string
		kind      identity.Kind
		hasRow    bool
		lookupErr bool
		op        job.Operation
		auth      job.ConfirmAuth
		wantErr   error
	}{
		{
			name: "person with none on a destroy accepted", kind: identity.KindPerson, hasRow: true,
			lookupErr: false, op: job.OperationDestroy, auth: job.ConfirmAuthNone, wantErr: nil,
		},
		{
			// Apply refuses none outside a destroy; Create accepts it so that the setting-off scenario stays reachable.
			name: "person with none on an apply accepted", kind: identity.KindPerson, hasRow: true,
			lookupErr: false, op: job.OperationApply, auth: job.ConfirmAuthNone, wantErr: nil,
		},
		{
			name: "person with fresh MFA on an apply accepted", kind: identity.KindPerson, hasRow: true,
			lookupErr: false, op: job.OperationApply, auth: job.ConfirmAuthMFA, wantErr: nil,
		},
		{
			name: "service with none on a destroy refused", kind: identity.KindService, hasRow: true,
			lookupErr: false, op: job.OperationDestroy, auth: job.ConfirmAuthNone, wantErr: job.ErrAuthStale,
		},
		{
			name: "workload with none on a destroy refused", kind: identity.KindWorkload, hasRow: true,
			lookupErr: false, op: job.OperationDestroy, auth: job.ConfirmAuthNone, wantErr: job.ErrAuthStale,
		},
		{
			name: "agent with none on a destroy refused", kind: identity.KindAgent, hasRow: true,
			lookupErr: false, op: job.OperationDestroy, auth: job.ConfirmAuthNone, wantErr: job.ErrAuthStale,
		},
		{
			name: "principal not found with none on a destroy refused", kind: "", hasRow: false,
			lookupErr: false, op: job.OperationDestroy, auth: job.ConfirmAuthNone, wantErr: job.ErrAuthStale,
		},
		{
			name: "lookup error with none on a destroy refused", kind: identity.KindPerson, hasRow: true,
			lookupErr: true, op: job.OperationDestroy, auth: job.ConfirmAuthNone, wantErr: job.ErrAuthStale,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			now := time.UnixMilli(testClockMs).UTC()

			j := testJob(testUnit(t), now)
			j.State = job.StateAwaitingApproval
			j.Spec.Operation = tc.op
			j.Phases[0].Approvals = []job.Approval{{
				Gate: "", For: nil, Subject: subject, Agent: "", Verdict: job.VerdictApprove, Comment: "", Plan: nil,
				At: now, Auth: tc.auth, AuthAt: time.Time{}, Credential: identity.CredentialSession, MachineID: "",
			}}
			if tc.auth == job.ConfirmAuthMFA {
				j.Phases[0].Approvals[0].AuthAt = now
			}

			principals := map[string]identity.Kind{}
			if tc.hasRow {
				principals[subject] = tc.kind
			}

			base := settingTx{
				fakeTx:   newFakeTx(now),
				settings: map[string]string{"freshAuthEnabled": "false"},
				err:      nil,
			}
			ct := createTx{kindTx{settingTx: base, principals: principals}}

			var tx jobstore.Tx = ct
			if tc.lookupErr {
				tx = lookupErrTx{ct}
			}

			s := jobstore.New(changingRunner{tx: tx, beforeWrite: func() {}}, idempotency.JobStartRetention())

			_, _, err := s.Create(t.Context(), j, nil, testFence(), nil)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("create the job with the approval = %v, want %v", err, tc.wantErr)
			}
		})
	}
}
