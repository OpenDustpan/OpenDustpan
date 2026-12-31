package job_test

import (
	"errors"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// TestWhoCanApprove is the allowlist of the approvers.
func TestWhoCanApprove(t *testing.T) {
	t.Parallel()

	kinds := []identity.Kind{
		"", identity.KindPerson, identity.KindService, identity.KindWorkload, identity.KindAgent, "other",
	}
	credentials := []identity.Credential{
		"", identity.CredentialSession, identity.CredentialAccessToken, identity.CredentialJobToken,
		identity.CredentialTrustToken, identity.CredentialServer, "other",
	}

	for _, kind := range kinds {
		for _, credential := range credentials {
			var p identity.Principal
			p.Kind, p.Credential = kind, credential

			person := kind == identity.KindPerson && credential == identity.CredentialSession
			if got := job.ApprovesAsPerson(p); got != person {
				t.Errorf("ApprovesAsPerson(%q, %q) = %t, want %t", kind, credential, got, person)
			}

			machine := (kind == identity.KindPerson || kind == identity.KindService) &&
				(credential == "" || credential == identity.CredentialAccessToken)
			if got := job.ApprovesAsMachine(p); got != machine {
				t.Errorf("ApprovesAsMachine(%q, %q) = %t, want %t", kind, credential, got, machine)
			}
		}
	}

	var p identity.Principal
	p.Kind, p.Credential, p.TokenID = identity.KindPerson, identity.CredentialSession, "tok-1"

	if job.ApprovesAsPerson(p) || job.ApprovesAsMachine(p) {
		t.Error("a session with a token ID approves, want a refusal")
	}
}

// machineOf returns the actor of a service principal with an access token.
func machineOf(subject string) job.Actor {
	a := actorWithToken(subject, "tok-1")
	a.Principal.Kind = identity.KindService

	return a
}

// namedGate returns the gate name of one approval that names the machine of
// the tests.
func namedGate(name string) job.Gate {
	g := matchGate(name, 1, false)
	g.MachineIDs = []string{machineID}

	return g
}

// machineCase is one approval by a request with a token.
type machineCase struct {
	name    string
	actor   job.Actor
	gates   []job.Gate
	ids     job.PrincipalIDs
	mod     func(*job.Job)
	wantFor []string
	wantErr error
}

func machineCases() []machineCase {
	bot := machineOf("deploy-bot")
	reader := func() job.PrincipalIDs {
		return &fakePrincipalIDs{id: machineID, err: nil, asked: nil}
	}

	humans := namedGate("a")
	humans.HumansOnly = true
	windowed := namedGate("a")
	windowed.FreshAuth = windowOf(windowSeconds)

	users := matchGate("a", 1, false)
	users.Users, users.UserIDs = []string{"deploy-bot"}, []string{machineID}

	groups := matchGate("a", 1, false)
	groups.Groups, groups.GroupIDs = []string{"ops"}, []string{"grp-1"}

	self := namedGate("a")
	self.AllowSelf = true

	damaged := namedGate("a")
	damaged.MachineIDs = []string{machineID, ""}

	jobToken, trustToken, agent := bot, bot, bot
	jobToken.Principal.Credential = identity.CredentialJobToken
	trustToken.Principal.Credential = identity.CredentialTrustToken
	agent.Agent = "dusty"

	row := func(name string, a job.Actor, wantErr error, gates ...job.Gate) machineCase {
		return machineCase{name: name, actor: a, gates: gates, ids: reader(), mod: nil, wantFor: nil, wantErr: wantErr}
	}
	allow := func(name string, a job.Actor, names []string, gates ...job.Gate) machineCase {
		return machineCase{name: name, actor: a, gates: gates, ids: reader(), mod: nil, wantFor: names, wantErr: nil}
	}
	with := func(c machineCase, ids job.PrincipalIDs, mod func(*job.Job)) machineCase {
		c.ids, c.mod = ids, mod

		return c
	}

	return []machineCase{
		allow("a named service principal", bot, []string{"a"}, namedGate("a")),
		allow("a named person with a token", actorWithToken("carol", "tok-1"), []string{"a"}, namedGate("a")),
		allow("only the gate with no window", bot, []string{"b"}, windowed, namedGate("b")),
		allow("only the gate that names it", bot, []string{"b"}, matchGate("a", 1, false), namedGate("b")),
		row("humans only", bot, job.ErrHumansOnly, humans),
		row("personal token, humans only", actorWithToken("carol", "tok-1"), job.ErrHumansOnly, humans),
		allow("only the gate that accepts machines", bot, []string{"b"}, humans, namedGate("b")),
		row("a gate for anyone", bot, job.ErrMachineNotNamed, matchGate("a", 1, false)),
		row("named in users", bot, job.ErrMachineNotNamed, users),
		row(
			"a person named in users, with a token",
			actorWithToken("deploy-bot", "tok-1"),
			job.ErrMachineNotNamed,
			users,
		),
		row("a group is named", bot, job.ErrMachineNotNamed, groups),
		row("the gate has a window", bot, job.ErrMachineWindow, windowed),
		row("an empty ID in the list", bot, identity.ErrDenied, damaged),
		row("the starter, with allowSelf", machineOf("alice"), job.ErrSelfApproval, self),
		row("a job token", jobToken, job.ErrApproverCredential, namedGate("a")),
		row("a trust token", trustToken, job.ErrApproverCredential, namedGate("a")),
		row("an agent", agent, job.ErrAgentDenied, namedGate("a")),
		with(row("made again with a new ID", bot, job.ErrMachineNotNamed, namedGate("a")),
			&fakePrincipalIDs{id: "prn-new", err: nil, asked: nil}, nil),
		with(row("no stored ID", bot, job.ErrMachineNotNamed, namedGate("a")),
			&fakePrincipalIDs{id: "", err: nil, asked: nil}, nil),
		with(row("a failed read of the ID", bot, identity.ErrDenied, namedGate("a")),
			&fakePrincipalIDs{id: machineID, err: errDriver, asked: nil}, nil),
		with(row("no reader of IDs", bot, identity.ErrDenied, namedGate("a")), nil, nil),
		with(row("a second approval", bot, job.ErrAlreadyApproved, namedGate("a"), namedGate("b")), reader(),
			func(j *job.Job) {
				ap := matchApproval("deploy-bot", "a")
				ap.Credential, ap.MachineID = identity.CredentialAccessToken, machineID
				j.Phases[1].Approvals = []job.Approval{ap}
			}),
	}
}

// TestApproveMachine calls the service with each machine directly, as if the
// handler had checked nothing. The setting freshAuthEnabled is off: the window
// of a gate still keeps a machine out.
func TestApproveMachine(t *testing.T) {
	t.Parallel()

	for _, tc := range machineCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkMachineCase(t, &tc)
		})
	}
}

func checkMachineCase(t *testing.T, tc *machineCase) {
	t.Helper()

	r := newRig(t, func(cfg *job.ServiceConfig, r *rig) {
		cfg.Approvers, cfg.FreshGuard, cfg.Principals = openPolicy(), freshOff(t), tc.ids

		for _, action := range []identity.Action{job.ActionJobRead, job.ActionJobApprove} {
			r.authz.allow[string(action)+" "+r.unit.String()] = true
		}
	})
	r.seed(func(j *job.Job) {
		j.Phases[1].Gates = slices.Clone(tc.gates)
		if tc.mod != nil {
			tc.mod(j)
		}
	})

	_, err := r.svc.Approve(t.Context(), tc.actor, approveID, job.VerdictApprove, r.binding(), "")
	if tc.wantErr != nil {
		if !errors.Is(err, tc.wantErr) || len(r.store.applies) != 0 {
			t.Fatalf("Approve = %v with %d changes, want %v and no write", err, len(r.store.applies), tc.wantErr)
		}

		return
	}

	if err != nil || len(r.store.applies) != 1 {
		t.Fatalf("Approve = %v with %d changes, want one change", err, len(r.store.applies))
	}

	ap := r.store.applies[0].Approval
	if !slices.Equal(ap.For, tc.wantFor) || !ap.Machine() || ap.MachineID != machineID {
		t.Errorf("approval = %+v, want a machine approval of %v", ap, tc.wantFor)
	}

	checkMachineEntry(t, r)
}

// checkMachineEntry checks the marks of a machine in the audit entry.
func checkMachineEntry(t *testing.T, r *rig) {
	t.Helper()

	got := map[string]string{}
	for _, c := range r.store.applyEntries[0][0].Changes {
		got[c.Key] = c.New
	}

	if got["machine"] != "true" || got["credential"] != string(identity.CredentialAccessToken) ||
		got["machineId"] != machineID || got["tokenCreatedByStarter"] != "unknown" {
		t.Errorf("changes of the entry = %v, want the marks of a machine", got)
	}
}

// TestApprovePersonOnMachinesOnly proves that a gate that names machines only
// does not mean "any holder of the approve action".
func TestApprovePersonOnMachinesOnly(t *testing.T) {
	t.Parallel()

	r := newRig(t, func(cfg *job.ServiceConfig, r *rig) {
		cfg.Approvers, cfg.FreshGuard = openPolicy(), freshOff(t)
		cfg.Principals = &fakePrincipalIDs{id: "prn-carol", err: nil, asked: nil}

		for _, action := range []identity.Action{job.ActionJobRead, job.ActionJobApprove} {
			r.authz.allow[string(action)+" "+r.unit.String()] = true
		}
	})
	r.seed(func(j *job.Job) { j.Phases[1].Gates = []job.Gate{namedGate("a")} })

	_, err := r.svc.Approve(t.Context(), actorOf("carol"), approveID, job.VerdictApprove, r.binding(), "")
	if !errors.Is(err, job.ErrNoRequirement) || len(r.store.applies) != 0 {
		t.Fatalf("Approve = %v with %d changes, want ErrNoRequirement and no write", err, len(r.store.applies))
	}
}

// TestApproveStoreRefusalIsADenial proves that a refusal of the approver by the
// store, for example after the principal was disabled, is a denial of the
// approve action.
func TestApproveStoreRefusalIsADenial(t *testing.T) {
	t.Parallel()

	r := approveRig(t, openPolicy())
	r.seed(func(j *job.Job) { j.Phases[1].Gates = []job.Gate{matchGate("a", 1, false)} })
	r.store.applyErr = job.ErrApproverCredential

	_, err := r.svc.Approve(t.Context(), actorOf("carol"), approveID, job.VerdictApprove, r.binding(), "")

	if len(r.store.applies) != 1 {
		t.Fatalf("store received %d changes, want one attempted approval", len(r.store.applies))
	}

	denied, ok := errors.AsType[*job.DeniedError](err)
	if !ok || denied.Action != job.ActionJobApprove || !errors.Is(err, identity.ErrDenied) ||
		!errors.Is(err, job.ErrApproverCredential) {
		t.Fatalf("Approve = %v, want a denial of job:approve", err)
	}
}

// TestRejectByAnUnnamedMachine shows that a machine with job:approve
// and job:cancel can reject a job even when no gate names it.
func TestRejectByAnUnnamedMachine(t *testing.T) {
	t.Parallel()

	r := approveRig(t, openPolicy())
	r.authz.allow[string(job.ActionJobCancel)+" "+r.unit.String()] = true
	r.seed(func(j *job.Job) { j.Phases[1].Gates = []job.Gate{matchGate("a", 1, false)} })

	_, err := r.svc.Approve(t.Context(), machineOf("deploy-bot"), approveID, job.VerdictReject, job.PlanBinding{
		Plan: "", DisplaySHA256: "", ApplySHA256: "", StateVersion: "",
	}, "")
	if err != nil || len(r.store.applies) != 1 || r.store.applies[0].Event != job.EventRejected {
		t.Fatalf("reject = %v with %d changes, want one rejection", err, len(r.store.applies))
	}
}

// TestMachineWithFreshEvidence checks a damaged backup. Even a valid MFA
// timestamp cannot make an access token eligible for a windowed gate.
func TestMachineWithFreshEvidence(t *testing.T) {
	t.Parallel()

	g := namedGate("a")
	g.FreshAuth = windowOf(windowSeconds)
	ap := matchApproval("bot", "a")
	ap.Credential, ap.MachineID = identity.CredentialAccessToken, machineID
	step := confirmation("bot", 0)
	ap.At, ap.Auth, ap.AuthAt = step.At, step.Auth, step.AuthAt
	if !g.AcceptsStep(ap.Auth, ap.AuthAt, ap.At) {
		t.Fatal("the test must supply a step inside the window")
	}

	policy := gate.ApproverPolicy{Production: false, IsDev: nil}
	if got := job.GatesStatus([]job.Gate{g}, []job.Approval{ap}, "al", policy, true); got != job.GateWaiting {
		t.Fatalf("GatesStatus = %s, want a machine to leave the gate waiting", got)
	}
}

// TestGatesStatusMachine counts stored approvals that no earlier layer checked,
// as after the restore of a backup.
func TestGatesStatusMachine(t *testing.T) {
	t.Parallel()

	machine := func(subject, id string) job.Approval {
		ap := matchApproval(subject, "a")
		ap.Credential, ap.MachineID = identity.CredentialAccessToken, id

		return ap
	}
	edit := func(ap job.Approval, f func(*job.Approval)) job.Approval {
		f(&ap)

		return ap
	}

	humans := namedGate("a")
	humans.HumansOnly = true
	windowed := namedGate("a")
	windowed.FreshAuth = windowOf(windowSeconds)
	zero := namedGate("a")
	zero.FreshAuth = windowOf(0)
	self := namedGate("a")
	self.AllowSelf = true
	two := namedGate("a")
	two.Approvals, two.MachineIDs = 2, []string{machineID, "prn-other"}

	blank := namedGate("a")
	blank.MachineIDs = []string{""}

	mixed := namedGate("a")
	mixed.Users, mixed.UserIDs = []string{"bo"}, []string{"prn-bo"}

	mixed.HumansOnly = true

	owners, grouped, damaged := namedGate("a"), namedGate("a"), namedGate("a")
	owners.UnitOwners = true
	grouped.Groups, grouped.GroupIDs = []string{"ops"}, []string{"grp-ops"}
	damaged.UserIDs = []string{"prn-bo"}

	bot := machine("bot", machineID)
	unknown := matchApproval("bo", "a")
	unknown.Credential = identity.CredentialTrustToken

	for _, tc := range []struct {
		name  string
		g     job.Gate
		aps   []job.Approval
		fresh bool
		want  job.GateStatus
	}{
		{"named", namedGate("a"), []job.Approval{bot}, true, job.GateOpen},
		{"not named", matchGate("a", 1, false), []job.Approval{bot}, true, job.GateWaiting},
		{"another ID", namedGate("a"), []job.Approval{machine("bot", "prn-other")}, true, job.GateWaiting},
		{"no ID", namedGate("a"), []job.Approval{machine("bot", "")}, true, job.GateWaiting},
		{"no ID, and the gate holds an empty one", blank, []job.Approval{machine("bot", "")}, true, job.GateWaiting},
		{"a trust token with no ID", matchGate("a", 1, false), []job.Approval{unknown}, true, job.GateWaiting},
		{"humans only", humans, []job.Approval{bot}, true, job.GateWaiting},
		{"humans only, setting off", mixed, []job.Approval{bot}, false, job.GateWaiting},
		{"humans only, no user", humans, []job.Approval{matchApproval("bo", "a")}, false, job.GateWaiting},
		{"a window", windowed, []job.Approval{bot}, true, job.GateWaiting},
		{"a window, setting off", windowed, []job.Approval{bot}, false, job.GateWaiting},
		{"a window of 0, setting off", zero, []job.Approval{bot}, false, job.GateWaiting},
		{"the starter, with allowSelf", self, []job.Approval{machine("al", machineID)}, true, job.GateWaiting},
		{"two machines", two, []job.Approval{bot, machine("bot-2", "prn-other")}, true, job.GateOpen},
		{"one machine twice", two, []job.Approval{bot, bot}, true, job.GateWaiting},
		{"no credential", namedGate("a"), []job.Approval{edit(bot, func(ap *job.Approval) {
			ap.Credential = ""
		})}, true, job.GateWaiting},
		{"a job token", namedGate("a"), []job.Approval{edit(bot, func(ap *job.Approval) {
			ap.Credential = identity.CredentialJobToken
		})}, true, job.GateWaiting},
		{"a session with a machine ID", namedGate("a"), []job.Approval{edit(bot, func(ap *job.Approval) {
			ap.Credential = identity.CredentialSession
		})}, true, job.GateWaiting},
		{"a person, and machines only", namedGate("a"), []job.Approval{matchApproval("bo", "a")}, true, job.GateWaiting},
		{"a person, and a user too", mixed, []job.Approval{matchApproval("bo", "a")}, true, job.GateOpen},
		{"a person, and the unit owners too", owners, []job.Approval{matchApproval("bo", "a")}, true, job.GateOpen},
		{"a person, and a group too", grouped, []job.Approval{matchApproval("bo", "a")}, true, job.GateOpen},
		{"a person, and an ID with no user", damaged, []job.Approval{matchApproval("bo", "a")}, true, job.GateWaiting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			policy := gate.ApproverPolicy{Production: false, IsDev: nil}
			if got := job.GatesStatus([]job.Gate{tc.g}, tc.aps, "al", policy, tc.fresh); got != tc.want {
				t.Fatalf("GatesStatus = %s, want %s", got, tc.want)
			}
		})
	}
}
