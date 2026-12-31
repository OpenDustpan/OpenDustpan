package jobstore_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// windowGate returns the gate name of one approval with the window f.
func windowGate(name string, f gate.FreshAuth) job.Gate {
	return job.Gate{
		Type:       job.GateApproval,
		Name:       name,
		Approvals:  1,
		Groups:     nil,
		GroupIDs:   nil,
		Users:      nil,
		UserIDs:    nil,
		MachineIDs: nil, HumansOnly: false,
		UnitOwners: false,
		Scope:      gate.Scope{},
		AllowSelf:  false,
		FreshAuth:  f,
		Timeout:    0,
		BindPlan:   false,
	}
}

// windowRow is one approval that a caller sends directly to the store.
type windowRow struct {
	name    string
	setting string
	kind    identity.Kind
	edit    func(*job.Approval)
	wantErr error
}

func windowRows(now time.Time) []windowRow {
	const on, off, person = "true", "false", identity.KindPerson

	stale := job.ErrStepWindow
	keep := func(*job.Approval) {}
	step := func(auth job.ConfirmAuth, at time.Time) func(*job.Approval) {
		return func(ap *job.Approval) { ap.Auth, ap.AuthAt = auth, at }
	}

	return []windowRow{
		{"MFA step in the window", on, person, keep, nil},
		{"SSO step in the window", on, person, step(job.ConfirmAuthSSO, now), nil},
		{"step at the limit", on, person, step(job.ConfirmAuthMFA, now.Add(-5*time.Minute)), nil},
		{"step over the limit", on, person, step(job.ConfirmAuthMFA, now.Add(-5*time.Minute-time.Millisecond)), stale},
		{"approval time before the write", on, person, func(ap *job.Approval) {
			ap.At = now.Add(-6 * time.Minute)
			ap.AuthAt = ap.At
		}, stale},
		{"no step", on, person, step("", time.Time{}), stale},
		{"kind none", on, person, step(job.ConfirmAuthNone, time.Time{}), job.ErrAuthStale},
		{"unknown kind", on, person, step("password", now), stale},
		{"future step", on, person, step(job.ConfirmAuthMFA, now.Add(time.Minute)), stale},
		{"agent", on, person, func(ap *job.Approval) { ap.Agent = "bot" }, stale},
		{"service principal", on, identity.KindService, keep, job.ErrApproverCredential},
		{"workload", on, identity.KindWorkload, keep, job.ErrApproverCredential},
		{"agent principal", on, identity.KindAgent, keep, job.ErrApproverCredential},
		{"no principal row", on, "", keep, job.ErrApproverCredential},
		{"stale step that names the open gate only", on, person, func(ap *job.Approval) {
			ap.For = []string{"open"}
			ap.Auth, ap.AuthAt = "", time.Time{}
		}, nil},
		{"stale step that names both gates", on, person, func(ap *job.Approval) {
			ap.For = []string{"open", "window"}
			ap.Auth, ap.AuthAt = "", time.Time{}
		}, stale},
		{"approval after the database clock", on, person, func(ap *job.Approval) {
			ap.At = now.Add(time.Second)
		}, stale},
		{"step after the approval", on, person, func(ap *job.Approval) {
			ap.At, ap.AuthAt = now.Add(-10*time.Second), now.Add(-5*time.Second)
		}, stale},
		{"setting off and no step", off, person, step("", time.Time{}), nil},
	}
}

// TestApplyChecksTheWindow sends each approval directly to the store, as a
// caller that skips the handler and the service does.
func TestApplyChecksTheWindow(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(testClockMs).UTC()

	for _, tc := range windowRows(now) {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			j := testJob(testUnit(t), now)
			j.State = job.StateAwaitingApproval
			j.Phases[0].Gates = []job.Gate{
				windowGate("window", gate.FreshAuth{Set: true, Seconds: 300}),
				windowGate("open", gate.NoFreshAuth()),
			}

			fake := newFakeTx(now)
			fake.put(t, &j)

			principals := map[string]identity.Kind{}
			if tc.kind != "" {
				principals["bo"] = tc.kind
			}

			base := settingTx{fakeTx: fake, settings: map[string]string{"freshAuthEnabled": tc.setting}, err: nil}
			tx := kindTx{
				settingTx:  base,
				principals: principals,
			}
			s := jobstore.New(changingRunner{tx: tx, beforeWrite: func() {}}, idempotency.JobStartRetention())
			s.SetFreshResolver(testResolver())

			c := changeOf(j.ID, j.Version, job.EventApprovalRecorded)
			c.Approval = &job.Approval{
				Gate:       job.GateApproval,
				For:        []string{"window"},
				Subject:    "bo",
				Agent:      "",
				Verdict:    job.VerdictApprove,
				Comment:    "",
				Plan:       nil,
				At:         now,
				Auth:       job.ConfirmAuthMFA,
				AuthAt:     now,
				Credential: identity.CredentialSession,
				MachineID:  "",
			}
			tc.edit(c.Approval)

			_, err := s.Apply(t.Context(), c, testFence(), nil)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Apply = %v, want %v", err, tc.wantErr)
			}

			got := readJob(t, s, j.ID)
			if stored := len(got.Phases[0].Approvals); (tc.wantErr == nil) != (stored == 1) {
				t.Fatalf("stored approvals = %d after %v", stored, err)
			}
		})
	}
}

// errPastGates is the error of the first read of a dispatch after the count of
// the gates.
var errPastGates = errors.New("the count of the gates passed")

// errSettingRead is the error of a failed read of the setting.
var errSettingRead = errors.New("the setting could not be read")

// gatesTx fails the first read that a dispatch does after it counts the gates.
type gatesTx struct{ settingTx }

func (gatesTx) CoveringLocks(context.Context, namespace.Name, string) ([]manuallock.Lock, error) {
	return nil, errPastGates
}

// TestStoreCountsTheGatesWithTheSetting passes a gate with a window in each way
// that the store has, with a stored approval that no earlier layer checked. The
// approval counts only when its step meets the window or the setting is off.
func TestStoreCountsTheGatesWithTheSetting(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(testClockMs).UTC()

	for _, tc := range []struct {
		name    string
		setting string
		age     time.Duration
		open    bool
	}{
		{"on, a step in the window", "true", time.Minute, true},
		{"on, a stale step", "true", 10 * time.Minute, false},
		{"off, a stale step", "false", 10 * time.Minute, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			j := testJob(testUnit(t), now)
			j.Phases[0].Gates = []job.Gate{windowGate("window", gate.FreshAuth{Set: true, Seconds: 300})}
			j.Phases[0].Approvals = []job.Approval{{
				Gate: job.GateApproval, For: []string{"window"}, Subject: "bo", Agent: "",
				Verdict: job.VerdictApprove, Comment: "", Plan: nil, At: now, Auth: job.ConfirmAuthMFA,
				AuthAt: now.Add(-tc.age), Credential: identity.CredentialSession, MachineID: "",
			}}

			wantApproved, wantDispatch := error(nil), errPastGates
			if !tc.open {
				wantApproved, wantDispatch = job.ErrTransition, job.ErrTransition
			}

			passGates(t, &j, tc.setting, wantApproved, wantDispatch)
		})
	}
}

// passGates approves, dispatches and creates j, each in a store of its own.
func passGates(t *testing.T, j *job.Job, setting string, wantApproved, wantDispatch error) {
	t.Helper()

	start := &durable.StartRequest{Key: "k", Kind: job.KindVerify, Version: 1, Input: nil}

	j.State = job.StateAwaitingApproval
	c := changeOf(j.ID, j.Version, job.EventApproved)

	_, err := gatesStore(t, setting, j).Apply(t.Context(), c, testFence(), nil)
	if !errors.Is(err, wantApproved) {
		t.Errorf("Apply(approved) = %v, want %v", err, wantApproved)
	}

	j.State = job.StateQueued
	c = changeOf(j.ID, j.Version, job.EventDispatch)
	c.Dispatch = start

	_, err = gatesStore(t, setting, j).Apply(t.Context(), c, testFence(), nil)
	if !errors.Is(err, wantDispatch) {
		t.Errorf("Apply(dispatch) = %v, want %v", err, wantDispatch)
	}

	_, _, err = gatesStore(t, setting, nil).Create(t.Context(), *j, start, testFence(), nil)
	if !errors.Is(err, wantDispatch) {
		t.Errorf("Create with a dispatch = %v, want %v", err, wantDispatch)
	}
}

// gatesStore returns a store with this value of freshAuthEnabled and the job
// stored, or no job for nil.
func gatesStore(t *testing.T, setting string, stored *job.Job) *jobstore.Store {
	t.Helper()

	fake := newFakeTx(time.UnixMilli(testClockMs).UTC())
	if stored != nil {
		fake.put(t, stored)
	}

	base := settingTx{fakeTx: fake, settings: map[string]string{"freshAuthEnabled": setting}, err: nil}
	runner := changingRunner{tx: gatesTx{settingTx: base}, beforeWrite: func() {}}
	s := jobstore.New(runner, idempotency.JobStartRetention())
	s.SetFreshResolver(testResolver())

	return s
}

// TestStoreRefusesGatesWhenTheSettingFails proves that a failed read of the
// setting refuses each way to pass a gate, also for an approval with a step in
// the window.
func TestStoreRefusesGatesWhenTheSettingFails(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(testClockMs).UTC()

	j := testJob(testUnit(t), now)
	j.Phases[0].Gates = []job.Gate{windowGate("window", gate.FreshAuth{Set: true, Seconds: 300})}
	j.Phases[0].Approvals = []job.Approval{{
		Gate: job.GateApproval, For: []string{"window"}, Subject: "bo", Agent: "",
		Verdict: job.VerdictApprove, Comment: "", Plan: nil, At: now, Auth: job.ConfirmAuthMFA, AuthAt: now,
		Credential: identity.CredentialSession, MachineID: "",
	}}

	fake := newFakeTx(now)
	runner := changingRunner{
		tx:          gatesTx{settingTx: settingTx{fakeTx: fake, settings: nil, err: errSettingRead}},
		beforeWrite: func() {},
	}
	s := jobstore.New(runner, idempotency.JobStartRetention())
	s.SetFreshResolver(testResolver())

	start := &durable.StartRequest{Key: "k", Kind: job.KindVerify, Version: 1, Input: nil}

	if _, _, err := s.Create(t.Context(), j, start, testFence(), nil); !errors.Is(err, errSettingRead) {
		t.Errorf("Create with a dispatch = %v, want the error of the read", err)
	}

	fake.put(t, &j)

	c := changeOf(j.ID, j.Version, job.EventDispatch)
	c.Dispatch = start

	if _, err := s.Apply(t.Context(), c, testFence(), nil); !errors.Is(err, errSettingRead) {
		t.Errorf("Apply(dispatch) = %v, want the error of the read", err)
	}
}
