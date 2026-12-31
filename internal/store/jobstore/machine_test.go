package jobstore_test

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// TestApplyChecksTheMachine sends each approval of a machine directly to the
// store, as a caller that skips the handler and the service does. The gate
// "named" names prn-machine, "window" names it and has a window, and "open"
// names nobody.
func TestApplyChecksTheMachine(t *testing.T) {
	t.Parallel()

	const id = "prn-machine"

	now := time.UnixMilli(testClockMs).UTC()
	keep := func(*job.Job, *job.Approval) {}
	names := func(list ...string) func(*job.Job, *job.Approval) {
		return func(_ *job.Job, ap *job.Approval) { ap.For = list }
	}

	for _, tc := range []struct {
		name string
		kind identity.Kind
		edit func(*job.Job, *job.Approval)
		ok   bool
	}{
		{"service principal", identity.KindService, keep, true},
		{"person with a token", identity.KindPerson, keep, true},
		{"destroy with the setting off", identity.KindService, func(j *job.Job, ap *job.Approval) {
			j.Spec.Operation, ap.Auth = job.OperationDestroy, job.ConfirmAuthNone
		}, true},
		{"workload", identity.KindWorkload, keep, false},
		{"agent principal", identity.KindAgent, keep, false},
		{"no principal row", "", keep, false},
		{"gate that names nobody", identity.KindService, names("open"), false},
		{"humans only", identity.KindService, func(j *job.Job, _ *job.Approval) {
			j.Phases[0].Gates[0].HumansOnly = true
		}, false},
		{"gate with a window", identity.KindService, names("window"), false},
		{"one gate that does not accept it", identity.KindService, names("named", "open"), false},
		{"unknown gate", identity.KindService, names("other"), false},
		{"no gate", identity.KindService, names(), false},
		{"another ID", identity.KindService, func(_ *job.Job, ap *job.Approval) { ap.MachineID = "prn-other" }, false},
		{"no ID", identity.KindService, func(_ *job.Job, ap *job.Approval) { ap.MachineID = "" }, false},
		{"job token", identity.KindService, func(_ *job.Job, ap *job.Approval) {
			ap.Credential = identity.CredentialJobToken
		}, false},
		{"no credential", identity.KindService, func(_ *job.Job, ap *job.Approval) { ap.Credential = "" }, false},
		{"session of a service principal", identity.KindService, func(_ *job.Job, ap *job.Approval) {
			ap.Credential, ap.MachineID = identity.CredentialSession, ""
		}, false},
		{"session with a machine ID", identity.KindPerson, func(_ *job.Job, ap *job.Approval) {
			ap.Credential = identity.CredentialSession
		}, false},
		{"a person, and machines only", identity.KindPerson, func(_ *job.Job, ap *job.Approval) {
			ap.Credential, ap.MachineID = identity.CredentialSession, ""
		}, false},
		{"agent", identity.KindService, func(_ *job.Job, ap *job.Approval) { ap.Agent = "bot" }, false},
		{"the starter", identity.KindService, func(j *job.Job, _ *job.Approval) { j.StartedBy = "bo" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			named := windowGate("named", gate.NoFreshAuth())
			named.MachineIDs, named.AllowSelf = []string{id}, true
			window := windowGate("window", gate.FreshAuth{Set: true, Seconds: 300})
			window.MachineIDs = []string{id}

			j := testJob(testUnit(t), now)
			j.State = job.StateAwaitingApproval
			j.Phases[0].Gates = []job.Gate{named, window, windowGate("open", gate.NoFreshAuth())}

			c := changeOf(j.ID, j.Version, job.EventApprovalRecorded)
			c.Approval = &job.Approval{
				Gate: job.GateApproval, For: []string{"named"}, Subject: "bo", Agent: "", Verdict: job.VerdictApprove,
				Comment: "", Plan: nil, At: now, Auth: "", AuthAt: time.Time{},
				Credential: identity.CredentialAccessToken, MachineID: id,
			}
			tc.edit(&j, c.Approval)

			var want error
			if !tc.ok {
				want = job.ErrApproverCredential
			}

			applyMachine(t, &j, &c, tc.kind, want)
		})
	}
}

// applyMachine applies c to the stored job j, with an approver of this kind, and
// checks that the store answers want and records the approval only for nil.
func applyMachine(t *testing.T, j *job.Job, c *job.Change, kind identity.Kind, want error) {
	t.Helper()

	fake := newFakeTx(c.Approval.At)
	fake.put(t, j)

	principals := map[string]identity.Kind{}
	if kind != "" {
		principals["bo"] = kind
	}

	base := settingTx{fakeTx: fake, settings: map[string]string{"freshAuthEnabled": "false"}, err: nil}
	s := jobstore.New(changingRunner{
		tx: kindTx{settingTx: base, principals: principals}, beforeWrite: func() {},
	}, idempotency.JobStartRetention())
	s.SetFreshResolver(testResolver())

	_, err := s.Apply(t.Context(), *c, testFence(), nil)
	if !errors.Is(err, want) {
		t.Fatalf("Apply = %v, want %v", err, want)
	}

	got := readJob(t, s, j.ID)
	if stored := len(got.Phases[0].Approvals); (want == nil) != (stored == 1) {
		t.Fatalf("stored approvals = %d after %v", stored, err)
	}

	if want == nil &&
		(got.Phases[0].Approvals[0].MachineID != c.Approval.MachineID || !got.Phases[0].Approvals[0].Machine()) {
		t.Fatalf("stored approval = %+v, want the marks of the machine", got.Phases[0].Approvals[0])
	}
}

// TestWindowProofRefusesOthers sends an approval to the check of the window
// alone, as if the check of the approver were missing.
func TestWindowProofRefusesOthers(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(testClockMs).UTC()

	for _, kind := range []identity.Kind{identity.KindService, identity.KindWorkload, identity.KindAgent, "", identity.KindPerson} {
		j := testJob(testUnit(t), now)
		j.Phases[0].Gates = []job.Gate{windowGate("window", gate.FreshAuth{Set: true, Seconds: 300})}

		ap := &job.Approval{
			Gate: job.GateApproval, For: []string{"window"}, Subject: "bo", Agent: "", Verdict: job.VerdictApprove,
			Comment: "", Plan: nil, At: now, Auth: job.ConfirmAuthMFA, AuthAt: now,
			Credential: identity.CredentialSession, MachineID: "",
		}

		err := jobstore.CheckWindowProofStepOn(&j, ap, now, kind, kind != "")
		if (kind == identity.KindPerson) != (err == nil) || err != nil && !errors.Is(err, job.ErrStepWindow) {
			t.Errorf("window proof of the kind %q = %v", kind, err)
		}
	}
}

// TestNoneAuthRefusesOthers sends an approval of a destroy with no fresh step
// to that check alone, as if the check of the proof were missing.
func TestNoneAuthRefusesOthers(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(testClockMs).UTC()

	for _, kind := range []identity.Kind{identity.KindService, identity.KindWorkload, identity.KindAgent, "", identity.KindPerson} {
		j := testJob(testUnit(t), now)
		j.Spec.Operation = job.OperationDestroy
		j.Phases[0].Gates = []job.Gate{windowGate("open", gate.NoFreshAuth())}

		ap := &job.Approval{
			Gate: job.GateApproval, For: []string{"open"}, Subject: "bo", Agent: "", Verdict: job.VerdictApprove,
			Comment: "", Plan: nil, At: now, Auth: job.ConfirmAuthNone, AuthAt: time.Time{},
			Credential: identity.CredentialSession, MachineID: "",
		}

		err := jobstore.CheckNoneAuthOf(&j, ap, now, kind)
		if (kind == identity.KindPerson) != (err == nil) || err != nil && !errors.Is(err, job.ErrAuthStale) {
			t.Errorf("the authentication none of the kind %q = %v", kind, err)
		}
	}
}
