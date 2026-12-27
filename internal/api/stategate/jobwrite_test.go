package stategate_test

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// jobGuard returns a guard that answers each question with err.
func jobGuard(err error) *fakeGuard {
	return &fakeGuard{mu: sync.Mutex{}, decision: decision(gate.ResultAllow, ""), err: err, got: nil}
}

// TestAdmitUnderLock checks the admission of a write under a held lock. A
// principal with a job meets the guard, and each refusal and each error of the
// guard refuses the write with one audit entry. A principal with no job meets
// no guard, so an Admitter with no guard lets it pass.
func TestAdmitUnderLock(t *testing.T) {
	t.Parallel()

	denied := fmt.Errorf("%w: plan phase", identity.ErrDenied)
	job := principal(identity.CredentialJobToken, "job-1")

	cases := []struct {
		name    string
		p       identity.Principal
		guard   *fakeGuard
		code    string
		asked   int
		allowed bool
	}{
		{"a job that the guard allows", job, jobGuard(nil), "", 1, true},
		{"a job that the guard refuses", job, jobGuard(denied), errcode.GateDenied, 1, false},
		{
			"a job token with no job ID", principal(identity.CredentialJobToken, ""),
			jobGuard(denied), errcode.GateDenied, 1, false,
		},
		{
			"a job ID on an access token", principal(identity.CredentialAccessToken, "job-1"),
			jobGuard(denied), errcode.GateDenied, 1, false,
		},
		{"a person", principal(identity.CredentialAccessToken, ""), jobGuard(denied), "", 0, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			rec := &recorder{mu: sync.Mutex{}, reasons: nil}
			out := newAdmitter(t, tc.guard).AdmitUnderLock(t.Context(), write(t, gate.OperationApply, tc.p), rec.record)

			if got := len(tc.guard.asked()); got != tc.asked {
				t.Fatalf("the guard got %d questions, want %d", got, tc.asked)
			}

			if !tc.allowed {
				checkRefused(t, out, rec, tc.code)

				return
			}

			if !out.Allowed || len(rec.entries()) != 0 {
				t.Fatalf("outcome = %+v with entries %q, want allowed with none", out, rec.entries())
			}
		})
	}
}

// TestAdmitUnderLockFailsClosed sends the write of a job to an admission that
// cannot decide: no guard, no recorder, an error that the guard does not
// explain, and a guard that is off with no reason. Each one refuses.
func TestAdmitUnderLockFailsClosed(t *testing.T) {
	t.Parallel()

	job := principal(identity.CredentialJobToken, "job-1")

	for _, tc := range []struct {
		name     string
		admit    *stategate.Admitter
		recorded bool
	}{
		{"nil Admitter", nil, true},
		{"zero Admitter", &stategate.Admitter{}, true},
		{"no recorder", newAdmitter(t, jobGuard(nil)), false},
		{"an unknown error", newAdmitter(t, jobGuard(errNewSentinel)), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			rec := &recorder{mu: sync.Mutex{}, reasons: nil}

			var record stategate.Recorder
			if tc.recorded {
				record = rec.record
			}

			out := tc.admit.AdmitUnderLock(t.Context(), write(t, gate.OperationApply, job), record)
			if out.Allowed || (out.Refusal == nil && out.Unavailable == nil) {
				t.Fatalf("outcome = %+v, want a refusal", out)
			}
		})
	}

	var none gate.StateWrite

	if err := (&stategate.OffGuard{}).GuardJobWrite(t.Context(), none); err == nil {
		t.Fatal("an off guard with no reason lets a job write")
	}

	if err := stategate.Off("no store").GuardJobWrite(t.Context(), none); err != nil {
		t.Fatalf("an off guard with a reason refuses: %v", err)
	}
}

// TestAdmitUnderLockWithALostStore sends the write of a job while the store does
// not answer the check of the job model. The write is not allowed, the answer
// keeps the outage, and one entry names it.
func TestAdmitUnderLockWithALostStore(t *testing.T) {
	t.Parallel()

	job := principal(identity.CredentialJobToken, "job-1")
	lost := fmt.Errorf("read the job: %w", namespace.ErrUnavailable)
	rec := &recorder{mu: sync.Mutex{}, reasons: nil}

	out := newAdmitter(t, jobGuard(lost)).AdmitUnderLock(t.Context(), write(t, gate.OperationApply, job), rec.record)
	if out.Allowed || out.Refusal != nil || !errors.Is(out.Unavailable, namespace.ErrUnavailable) {
		t.Fatalf("outcome = %+v, want not allowed, with namespace.ErrUnavailable", out)
	}

	if got := rec.entries(); !slices.Equal(got, []string{stategate.StoreLostReason}) {
		t.Fatalf("entries = %q, want %q", got, stategate.StoreLostReason)
	}
}

// TestJobModelUnderLock sends the writes of a job token under its lock through
// the admission and the real gate service.
func TestJobModelUnderLock(t *testing.T) {
	t.Parallel()

	web, other := jobUnit(t, "opentofu", "web"), jobUnit(t, "opentofu", "other")
	pulumiWeb := jobUnit(t, "pulumi", "web")

	for _, tc := range []struct {
		name    string
		passed  bool
		unit    identity.Object
		refused bool
	}{
		{"a plan phase", false, web, true},
		{"an apply phase", true, web, false},
		{"an apply phase and another workspace", true, other, true},
		{"an apply phase and the unit of another tool", true, pulumiWeb, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			guard := newJobGate(t, jobClaims{jobs: map[string]gate.JobClaim{jobID: {
				Job: jobID, Phase: "p", PassedApply: tc.passed, Units: []identity.Object{withTestID(web)},
				Ref: "", RefProtected: false, EventSource: "",
			}}})
			w := jobWrite(tc.unit, gate.OperationApply, principal(identity.CredentialJobToken, jobID))
			rec := &recorder{mu: sync.Mutex{}, reasons: nil}

			out := newAdmitter(t, guard).AdmitUnderLock(t.Context(), w, rec.record)
			if !tc.refused {
				if !out.Allowed || len(rec.entries()) != 0 {
					t.Fatalf("outcome = %+v, want allowed", out)
				}

				return
			}

			checkRefused(t, out, rec, errcode.GateDenied)

			if !errors.Is(out.Refusal, identity.ErrDenied) {
				t.Fatalf("refusal = %v, want identity.ErrDenied", out.Refusal)
			}
		})
	}
}
