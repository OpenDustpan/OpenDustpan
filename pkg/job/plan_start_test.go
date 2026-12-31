package job_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

const warnRecord gate.RecordID = "gdr-abcdefghijklmnopqrst"

// planStartStore is a job store that keeps the start of a person.
type planStartStore struct {
	*svcStore

	starts  []job.PlanStart
	entries []audit.Entry
	err     error
}

func (*planStartStore) DecidePlan(
	context.Context, *job.Job, job.PlanDecision, namespace.Fence, audit.Entry,
) error {
	return errDriver
}

func (*planStartStore) HoldPlan(context.Context, *job.Job, job.PlanHolder, namespace.Fence, audit.Entry) error {
	return errDriver
}

func (s *planStartStore) StartPlan(
	_ context.Context, _ *job.Job, start job.PlanStart, _ namespace.Fence, e audit.Entry,
) error {
	if s.err != nil {
		return s.err
	}

	s.starts, s.entries = append(s.starts, start), append(s.entries, e)

	return nil
}

// warnRig returns a service with a queued job whose plan got the result.
func warnRig(t *testing.T, ids *fakePrincipalIDs, mod func(*job.Job)) (*rig, *planStartStore) {
	t.Helper()

	store := &planStartStore{svcStore: nil, starts: nil, entries: nil, err: nil}
	r := newRig(t, func(cfg *job.ServiceConfig, r *rig) {
		store.svcStore = r.store
		cfg.Store, cfg.Principals, cfg.Approvers = store, ids, openPolicy()

		for _, action := range []identity.Action{job.ActionJobRead, job.ActionUnitRunApply} {
			r.authz.allow[string(action)+" "+r.unit.String()] = true
		}
	})

	r.seed(func(j *job.Job) {
		waitAfterWarn(r, j)

		if mod != nil {
			mod(j)
		}
	})

	return r, store
}

// waitAfterWarn makes j a queued job whose stored plan got a warn.
func waitAfterWarn(r *rig, j *job.Job) {
	j.State, j.Wait = job.StateQueued, job.WaitPlanGates
	j.Phases[1].Decision = &job.PlanDecision{
		Record: warnRecord, Result: gate.ResultWarn, Plan: j.Phases[0].Plan.Binding(), At: r.now, Start: nil,
	}
}

func personID() *fakePrincipalIDs { return &fakePrincipalIDs{id: "prn-carol", err: nil, asked: nil} }

// TestStartAfterWarn proves that the start names the person, the stable ID and
// the decision, and that the audit entry names the decision too.
func TestStartAfterWarn(t *testing.T) {
	t.Parallel()

	r, store := warnRig(t, personID(), nil)

	if _, err := r.svc.StartAfterWarn(t.Context(), actorOf("carol"), approveID, warnRecord); err != nil {
		t.Fatalf("StartAfterWarn = %v", err)
	}

	want := job.PlanStart{Decision: warnRecord, Subject: "carol", PrincipalID: "prn-carol", At: time.Time{}}
	if len(store.starts) != 1 || store.starts[0] != want {
		t.Fatalf("starts = %+v, want %+v", store.starts, want)
	}

	e := store.entries[0]
	if e.Subject != "carol" || e.Action != string(job.ActionUnitRunApply) || e.Object != r.unit.String() ||
		e.Outcome != audit.OutcomeSuccess || e.JobID != string(approveID) || e.Reason == "" ||
		len(e.Changes) != 3 || e.Changes[1].New != string(warnRecord) {
		t.Fatalf("entry = %+v", e)
	}
}

// TestStartAfterWarnRefuses holds the hostile cases: each guard refuses alone and
// nothing reaches the store.
func TestStartAfterWarnRefuses(t *testing.T) {
	t.Parallel()

	as := func(edit func(*job.Actor)) job.Actor {
		a := actorOf("carol")
		edit(&a)

		return a
	}
	carol := actorOf("carol")
	result := func(res gate.Result) func(*job.Job) {
		return func(j *job.Job) { j.Phases[1].Decision.Result = res }
	}

	for name, tc := range map[string]struct {
		actor  job.Actor
		record gate.RecordID
		ids    *fakePrincipalIDs
		mod    func(*job.Job)
		want   error
	}{
		"service": {
			as(func(a *job.Actor) { a.Principal.Kind = identity.KindService }), warnRecord, personID(), nil,
			job.ErrPersonNeeded,
		},
		"agent principal": {
			as(func(a *job.Actor) { a.Principal.Kind = identity.KindAgent }), warnRecord, personID(), nil,
			job.ErrPersonNeeded,
		},
		"agent for a person": {
			as(func(a *job.Actor) { a.Agent = "claude-code" }), warnRecord, personID(), nil, job.ErrPersonNeeded,
		},
		"job token": {
			as(func(a *job.Actor) { a.Principal.Credential = identity.CredentialJobToken }), warnRecord, personID(),
			nil, job.ErrPersonNeeded,
		},
		"job ID with no credential": {
			as(func(a *job.Actor) { a.Principal.JobID, a.Principal.Credential = "job-1", "" }), warnRecord, personID(),
			nil, job.ErrPersonNeeded,
		},
		"job ID with a session": {
			as(func(a *job.Actor) {
				a.Principal.JobID, a.Principal.Credential = "job-1", identity.CredentialSession
			}), warnRecord, personID(), nil, job.ErrPersonNeeded,
		},
		"job ID with an access token": {
			as(func(a *job.Actor) {
				a.Principal.JobID, a.Principal.Credential = "job-1", identity.CredentialAccessToken
			}), warnRecord, personID(), nil, job.ErrPersonNeeded,
		},
		"CI token": {
			as(func(a *job.Actor) { a.Principal.Credential = identity.CredentialTrustToken }), warnRecord,
			personID(), nil, job.ErrPersonNeeded,
		},
		"credential of the server": {
			as(func(a *job.Actor) { a.Principal.Credential = identity.CredentialServer }), warnRecord, personID(),
			nil, job.ErrPersonNeeded,
		},
		"empty kind": {
			as(func(a *job.Actor) { a.Principal.Kind = "" }), warnRecord, personID(), nil, job.ErrPersonNeeded,
		},
		"unknown kind": {
			as(func(a *job.Actor) { a.Principal.Kind = "robot" }), warnRecord, personID(), nil, job.ErrPersonNeeded,
		},
		"disabled person":   {carol, warnRecord, &fakePrincipalIDs{id: "", err: nil, asked: nil}, nil, job.ErrPersonNeeded},
		"principal store":   {carol, warnRecord, &fakePrincipalIDs{id: "", err: errDriver, asked: nil}, nil, errDriver},
		"hostile record":    {carol, "gdr-<script>", personID(), nil, job.ErrInvalid},
		"no record":         {carol, "", personID(), nil, job.ErrInvalid},
		"another decision":  {carol, "gdr-zzzzzzzzzzzzzzzzzzzz", personID(), nil, job.ErrPlanChanged},
		"allow":             {carol, warnRecord, personID(), result(gate.ResultAllow), job.ErrTransition},
		"deny":              {carol, warnRecord, personID(), result(gate.ResultDeny), job.ErrTransition},
		"error":             {carol, warnRecord, personID(), result(gate.ResultError), job.ErrTransition},
		"open approvals":    {carol, warnRecord, personID(), result(gate.ResultAwaitingApproval), job.ErrTransition},
		"no decision":       {carol, warnRecord, personID(), func(j *job.Job) { j.Phases[1].Decision = nil }, job.ErrTransition},
		"decision for plan": {carol, warnRecord, personID(), func(j *job.Job) { j.Phases[1].Decision.Plan.Plan = "pln-2" }, job.ErrTransition},
		"running":           {carol, warnRecord, personID(), func(j *job.Job) { j.State = job.StateRunning }, job.ErrTransition},
		"ended":             {carol, warnRecord, personID(), func(j *job.Job) { j.State = job.StateCanceled }, job.ErrFinished},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r, store := warnRig(t, tc.ids, tc.mod)

			_, err := r.svc.StartAfterWarn(t.Context(), tc.actor, approveID, tc.record)
			if !errors.Is(err, tc.want) || len(store.starts) != 0 {
				t.Fatalf("StartAfterWarn = %v with %d starts, want %v", err, len(store.starts), tc.want)
			}
		})
	}
}

// TestStartAfterWarnChecksTheActions proves that the caller needs job:read, else
// the job does not exist for them, and the start action of the job.
func TestStartAfterWarnChecksTheActions(t *testing.T) {
	t.Parallel()

	for action, want := range map[identity.Action]error{
		job.ActionJobRead: job.ErrNotFound, job.ActionUnitRunApply: identity.ErrDenied,
	} {
		r, store := warnRig(t, personID(), nil)
		r.authz.allow[string(action)+" "+r.unit.String()] = false

		_, err := r.svc.StartAfterWarn(t.Context(), actorOf("carol"), approveID, warnRecord)
		if !errors.Is(err, want) || len(store.starts) != 0 {
			t.Errorf("without %s: %v with %d starts, want %v", action, err, len(store.starts), want)
		}
	}
}

// TestStartAfterWarnDevSubject proves that a dev subject starts nothing on a
// production installation, and that a server with no policy counts nobody.
func TestStartAfterWarnDevSubject(t *testing.T) {
	t.Parallel()

	for name, policy := range map[string]*gate.ApproverPolicy{
		"production": {Production: true, IsDev: func(s string) bool { return s == "carol" }}, "no policy": nil,
	} {
		store := &planStartStore{svcStore: nil, starts: nil, entries: nil, err: nil}
		r := newRig(t, func(cfg *job.ServiceConfig, r *rig) {
			store.svcStore = r.store
			cfg.Store, cfg.Principals, cfg.Approvers = store, personID(), policy

			for _, action := range []identity.Action{job.ActionJobRead, job.ActionUnitRunApply} {
				r.authz.allow[string(action)+" "+r.unit.String()] = true
			}
		})
		r.seed(func(j *job.Job) { waitAfterWarn(r, j) })

		_, err := r.svc.StartAfterWarn(t.Context(), actorOf("carol"), approveID, warnRecord)
		if !errors.Is(err, job.ErrPersonNeeded) || len(store.starts) != 0 {
			t.Errorf("%s: StartAfterWarn = %v with %d starts, want ErrPersonNeeded", name, err, len(store.starts))
		}
	}
}

// TestStartAfterWarnStoreFault proves that a fault of the store reaches the caller,
// and that a store with no plan decisions starts nothing.
func TestStartAfterWarnStoreFault(t *testing.T) {
	t.Parallel()

	r, store := warnRig(t, personID(), nil)
	store.err = errDriver

	_, err := r.svc.StartAfterWarn(t.Context(), actorOf("carol"), approveID, warnRecord)
	if !errors.Is(err, errDriver) {
		t.Fatalf("StartAfterWarn = %v, want the store fault", err)
	}
}

// TestPlanStartOfARestoredRow proves that a stored start that does not answer the
// decision starts no apply.
func TestPlanStartOfARestoredRow(t *testing.T) {
	t.Parallel()

	good := job.PlanStart{Decision: warnRecord, Subject: "carol", PrincipalID: "prn-carol", At: time.Unix(1, 0)}

	for name, tc := range map[string]struct {
		edit   func(*job.PlanStart)
		result gate.Result
		starts bool
	}{
		"complete":         {func(*job.PlanStart) {}, gate.ResultWarn, true},
		"another decision": {func(s *job.PlanStart) { s.Decision = "gdr-zzzzzzzzzzzzzzzzzzzz" }, gate.ResultWarn, false},
		"no person":        {func(s *job.PlanStart) { s.Subject = "" }, gate.ResultWarn, false},
		"no ID":            {func(s *job.PlanStart) { s.PrincipalID = "" }, gate.ResultWarn, false},
		"no time":          {func(s *job.PlanStart) { s.At = time.Time{} }, gate.ResultWarn, false},
		"after a deny":     {func(*job.PlanStart) {}, gate.ResultDeny, false},
		"after an error":   {func(*job.PlanStart) {}, gate.ResultError, false},
		"open approvals":   {func(*job.PlanStart) {}, gate.ResultAwaitingApproval, false},
	} {
		r, _ := warnRig(t, personID(), func(j *job.Job) {
			start := good
			tc.edit(&start)
			j.Phases[1].Decision.Result, j.Phases[1].Decision.Start = tc.result, &start
		})

		j, err := r.store.Get(t.Context(), approveID)
		if err != nil {
			t.Fatal(err)
		}

		if err := j.Phases[1].Decision.Validate(); (err == nil) != tc.starts {
			t.Errorf("%s: Validate = %v, want valid %v", name, err, tc.starts)
		}

		if err := job.CheckPlanDecision(&j); (err == nil) != tc.starts {
			t.Errorf("%s: CheckPlanDecision = %v, want a start %v", name, err, tc.starts)
		}
	}
}
