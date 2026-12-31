package jobtest

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/secret"
)

// approveCases returns the cases of the approvals of a job: how the store
// records a verdict with its event and its audit entry.
func approveCases() []suiteCase {
	return []suiteCase{
		{"approval: the first of two keeps the job waiting, the second queues it", testApprovalTwoApprovers},
		{
			"approval: several named gates keep their names and the approvals keep For, and the job opens after the third person",
			testApprovalSeveralGates,
		},
		{"approval: a named machine keeps its marks, and another machine is refused", testMachineApproval},
		{"approval: a failed audit append rolls back a machine verdict", testMachineAuditRollback},
		{"approval: a machine never approves its own job", testMachineStarter},
		{"approval: a disabled machine approves nothing", testDisabledMachineApproval},
		{"approval: unit owners keep the scope of the default after a reload", testApprovalOwnerScope},
		{"approval: named users and approval evidence survive a reload", testApprovalUserIDs},
		{"approval: the window of each gate and the step of an approval survive a reload", testApprovalWindow},
		{"approval: the store opens no gate that the stored approvals do not meet", testApprovedWithoutApprovals},
		{"approval: the store dispatches no phase whose gates wait", testDispatchClosedGates},
		{"approval: a rejection ends the job rejected", testApprovalRejected},
		{
			"approval: the event that records one approval is refused outside awaiting-approval",
			testApprovalRecordedElsewhere,
		},
		{"approval: a write on an older version is ErrConflict and records nothing", testApprovalConflict},
		{"approval: a dispatch refuses an approval bound to another plan", testApprovalOtherPlan},
		{
			"approval: a replan clears the approvals of the reviewed plan and keeps that plan in the attempt history",
			testReplanDropsApprovals,
		},
		{"approval: only the requester can reject a destroy confirmation without a step", testRejectConfirmation},
		{"approval: a destroy confirmation refuses a replacement starter", testReplacedStarter},
		{"approval: a destroy confirmation accepts SSO only for the requester", testDestroyConfirmation},
		{"approval: a confirmation needs a fresh step in the write transaction", testConfirmationStaleStep},
		{"approval: a confirmation of a job with no starter ID is refused", testConfirmationNoStarterID},
		{"approval: a disabled starter cannot confirm or reject", testDisabledStarter},
		{"approval: a destroy needs fresh proof in the write transaction", testDestroyApprovalFresh},
		{"approval: a destroy records fresh proof and permits rejection without it", testDestroyApprovalProofStored},
		{
			"approval: a person may approve a destroy with auth none while the setting is off",
			testDestroyApprovalAuthNonePerson,
		},
		{
			"approval: a service, a workload and an agent may not approve a destroy with auth none",
			testDestroyApprovalAuthNoneNonPerson,
		},
		{"no event changes the edits of a write-back", testEditsNeverChange},
	}
}

// needApprovals is the number of approvals of the gate of the cases.
const needApprovals = 2

// approverPolicy counts every subject, as a dev installation does.
func approverPolicy() gate.ApproverPolicy {
	return gate.ApproverPolicy{Production: false, IsDev: nil}
}

// awaitingApproval stores an apply job whose plan phase made a plan that
// read the current state version, and whose apply phase has one approval gate
// of two approvals that binds the plan. The job waits in awaiting-approval.
func awaitingApproval(t *testing.T, h Harness, f fixture) job.Job {
	t.Helper()

	return awaitingApprovalFor(t, h, f, job.OperationApply)
}

func awaitingApprovalFor(t *testing.T, h Harness, f fixture, op job.Operation) job.Job {
	t.Helper()

	return awaitingApprovalWith(t, h, f, approvalSpec{op: op, key: "", gates: standardApprovalGates()})
}

// awaitingApprovalKeyed is awaitingApprovalFor with the idempotency key key.
func awaitingApprovalKeyed(t *testing.T, h Harness, f fixture, op job.Operation, key string) job.Job {
	t.Helper()

	return awaitingApprovalWith(t, h, f, approvalSpec{op: op, key: key, gates: standardApprovalGates()})
}

// standardApprovalGates returns the gate of the cases: one approval gate of
// two approvals that binds the plan.
func standardApprovalGates() []job.Gate {
	return []job.Gate{{
		Type: job.GateApproval, Name: "", Approvals: needApprovals, Groups: nil, GroupIDs: nil, AllowSelf: false,
		Timeout: 0, BindPlan: true,
		FreshAuth: gate.NoFreshAuth(),
		Users:     nil,
		UserIDs:   nil, MachineIDs: nil, HumansOnly: false,
		UnitOwners: false,
		Scope:      gate.Scope{},
	}}
}

// approvalSpec holds the operation, the idempotency key and the gates of a
// job that waits for approval.
type approvalSpec struct {
	op    job.Operation
	key   string
	gates []job.Gate
}

// awaitingApprovalWith stores a job of spec that waits for approval, with the
// plan of its plan phase.
func awaitingApprovalWith(t *testing.T, h Harness, f fixture, s approvalSpec) job.Job {
	t.Helper()
	return waitingForStarter(t, h, f, s, "")
}

func waitingForStarter(t *testing.T, h Harness, f fixture, s approvalSpec, starterID string) job.Job {
	t.Helper()

	// A harness without a state writer has no state version to bind.
	version := ""
	if h.WriteState != nil {
		version = writeState(t, h, f, false)
	}

	made := time.Now()

	j := newJob(f.unit, s.op, s.key)
	j.StartedByID = starterID
	j.Current = 1
	j.Phases[0].StateVersion = version
	j.Phases[0].Plan = &job.PlanRef{
		ID: "pln-" + string(j.ID), ItemKey: secret.NewItemKeyID(), StateVersion: version,
		Parts: []job.PlanPart{
			{Kind: job.OutputPlanDisplay, Size: planSize, SHA256: "d1", Secret: false, StoredSize: 0, StoredMD5: ""},
			{Kind: job.OutputPlanApply, Size: planSize, SHA256: "a1", Secret: true, StoredSize: 0, StoredMD5: ""},
		},
		CreatedAt: made, ExpiresAt: history.ExpiresAt(made, history.DefaultRetention), RedactedAt: time.Time{},
	}

	allowed := decisionFor(j, gate.ResultAllow)
	j.Phases[1].Decision = &allowed

	j.Phases[1].Gates = s.gates

	stored := create(t, h, f, j, nil)

	return apply(t, h, f, change(&stored, job.EventNeedApproval))
}

func testDestroyApprovalFresh(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	if err := h.Domain.CreatePrincipal(t.Context(), "al", identity.KindPerson); err != nil {
		t.Fatal(err)
	}
	j := waitingForStarter(
		t,
		h,
		f,
		approvalSpec{op: job.OperationDestroy, key: "", gates: standardApprovalGates()},
		starterIDOf(t, h),
	)
	tests := []struct {
		name string
		edit func(*job.Approval)
	}{
		{"missing person", func(ap *job.Approval) { ap.Subject = "missing" }},
		{"no proof", func(ap *job.Approval) { ap.Auth, ap.AuthAt = "", time.Time{} }},
		{"proof after verdict", func(ap *job.Approval) { ap.At = ap.At.Add(-time.Minute) }},
		{"verdict after write", func(ap *job.Approval) { ap.At = ap.At.Add(time.Hour) }},
		{"false confirmation", func(ap *job.Approval) {
			ap.Gate = job.GateConfirmation
			ap.Subject = j.StartedBy
			ap.Auth = job.ConfirmAuthSSO
			ap.For = nil
		}},
		{"stale proof", func(ap *job.Approval) { ap.AuthAt = ap.At.Add(-time.Hour) }},
		{"future proof", func(ap *job.Approval) { ap.AuthAt = ap.At.Add(time.Hour) }},
		{"unknown proof", func(ap *job.Approval) { ap.Auth = "unknown" }},
		{"unknown verdict with MFA proof", func(ap *job.Approval) { ap.Verdict = "unknown" }},
		{"SSO proof", func(ap *job.Approval) { ap.Auth = job.ConfirmAuthSSO }},
		{"agent proof", func(ap *job.Approval) { ap.Agent = "agent" }},
		{"expired before write", func(ap *job.Approval) {
			ap.At = ap.At.Add(-time.Hour)
			ap.AuthAt = ap.At
		}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			c := verdict(&j, "cy", job.VerdictApprove, job.EventApprovalRecorded)
			c.Approval.Auth, c.Approval.AuthAt = job.ConfirmAuthMFA, c.Approval.At
			tc.edit(c.Approval)

			_, err := h.Jobs.Apply(t.Context(), c, f.fence, nil)
			if !errors.Is(err, job.ErrAuthStale) {
				t.Fatalf("Apply = %v, want ErrAuthStale", err)
			}

			got, err := h.Jobs.Get(t.Context(), j.ID)
			if err != nil || got.Version != j.Version || len(got.Phases[1].Approvals) != 0 {
				t.Fatal("the refused approval changed the job")
			}
		})
	}
}

func testDestroyApprovalProofStored(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := awaitingApprovalFor(t, h, f, job.OperationDestroy)
	c := verdict(&j, "cy", job.VerdictApprove, job.EventApprovalRecorded)
	c.Approval.Auth, c.Approval.AuthAt = job.ConfirmAuthMFA, c.Approval.At.Add(-time.Minute)
	stored := apply(t, h, f, c)
	ap := stored.Phases[1].Approvals[0]
	if ap.Auth != job.ConfirmAuthMFA || !ap.AuthAt.Equal(c.Approval.AuthAt) {
		t.Fatal("the store did not retain the approval proof")
	}

	rejected := apply(t, h, f, verdict(&stored, "di", job.VerdictReject, job.EventRejected))
	if rejected.State != job.StateRejected {
		t.Fatalf("state = %s, want rejected", rejected.State)
	}
}

// testDestroyApprovalAuthNonePerson checks that a person approves a destroy
// with the authentication none, because the setting is off and the store
// reads the kind of the approver from its principal row.
func testDestroyApprovalAuthNonePerson(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := awaitingApprovalFor(t, h, f, job.OperationDestroy)
	c := verdict(&j, "cy", job.VerdictApprove, job.EventApprovalRecorded)
	c.Approval.Auth, c.Approval.AuthAt = job.ConfirmAuthNone, time.Time{}
	stored := apply(t, h, f, c)
	if len(stored.Phases[1].Approvals) != 1 || stored.Phases[1].Approvals[0].Auth != job.ConfirmAuthNone {
		t.Fatal("the store did not retain the approval of the person")
	}
}

// testDestroyApprovalAuthNoneNonPerson checks that a principal that is not a
// person cannot approve a destroy with the authentication none. The store
// reads the kind of the approver from its principal row, so each kind gets
// its own row.
func testDestroyApprovalAuthNoneNonPerson(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := awaitingApprovalFor(t, h, f, job.OperationDestroy)
	tests := []struct {
		name string
		kind identity.Kind
	}{
		{"service", identity.KindService},
		{"workload", identity.KindWorkload},
		{"agent", identity.KindAgent},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			subject := "approver-" + tc.name
			if err := h.Domain.CreatePrincipal(t.Context(), subject, tc.kind); err != nil {
				t.Fatalf("create the approver: %v", err)
			}

			c := verdict(&j, subject, job.VerdictApprove, job.EventApprovalRecorded)
			c.Approval.Auth, c.Approval.AuthAt = job.ConfirmAuthNone, time.Time{}

			_, err := h.Jobs.Apply(t.Context(), c, f.fence, nil)
			if !errors.Is(err, job.ErrAuthStale) {
				t.Fatalf("Apply = %v, want ErrAuthStale", err)
			}

			got, err := h.Jobs.Get(t.Context(), j.ID)
			if err != nil || got.Version != j.Version || len(got.Phases[1].Approvals) != 0 {
				t.Fatal("the refused approval changed the job")
			}
		})
	}
}

// verdict returns the change that records the verdict v of subject on j, with
// the event ev. It binds to the plan of the phase before, as Approve does.
func verdict(j *job.Job, subject string, v job.Verdict, ev job.Event) job.Change {
	c := change(j, ev)
	c.Approval = &job.Approval{
		Gate:    job.GateApproval,
		For:     []string{""},
		Subject: subject,
		Agent:   "",
		Verdict: v,
		Comment: "ok",
		Plan:    nil,
		// The database can run on a different clock. Leave a second
		// between the verdict and the write in the proof tests.
		At: time.Now().
			UTC().
			Add(-time.Second),
		Auth:       "",
		AuthAt:     time.Time{},
		Credential: identity.CredentialSession,
		MachineID:  "",
	}

	if v == job.VerdictApprove {
		b := j.Phases[j.Current-1].Plan.Binding()
		c.Approval.Plan = &b
	}

	if ev == job.EventRejected {
		c.Reason = "rejected by " + subject
	}

	return c
}

func testApprovalTwoApprovers(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := awaitingApproval(t, h, f)

	first := apply(t, h, f, verdict(&j, "cy", job.VerdictApprove, job.EventApprovalRecorded))
	checkApprovals(t, "first approval", &first, approvalsWant{
		state: job.StateAwaitingApproval, count: 1, status: job.GateWaiting,
	})

	if first.Version != j.Version+1 {
		t.Fatalf("version after the first approval = %d, want %d", first.Version, j.Version+1)
	}

	second := apply(t, h, f, verdict(&first, "di", job.VerdictApprove, job.EventApproved))
	checkApprovals(t, "second approver", &second, approvalsWant{
		state: job.StateQueued, count: needApprovals, status: job.GateOpen,
	})

	want := j.Phases[0].Plan.Binding()

	got := second.Phases[1].Approvals[1]
	if got.Subject != "di" || got.Comment != "ok" || got.Plan == nil || *got.Plan != want {
		t.Fatalf("stored approval = %+v, want the verdict of di with the plan binding", got)
	}
}

// approvalsWant is what a case expects of a job after a verdict: its state, the
// number of recorded approvals of the apply phase, and the status of its gates.
type approvalsWant struct {
	state  job.State
	count  int
	status job.GateStatus
}

// checkApprovals fails t when j is not as want says.
func checkApprovals(t *testing.T, name string, j *job.Job, want approvalsWant) {
	t.Helper()

	phase := &j.Phases[1]
	if j.State != want.state || len(phase.Approvals) != want.count {
		t.Fatalf("%s = %s, %d approvals; want %s, %d", name, j.State, len(phase.Approvals), want.state, want.count)
	}

	if s := job.GatesStatus(phase.Gates, phase.Approvals, j.StartedBy, approverPolicy(), true); s != want.status {
		t.Fatalf("status after the %s = %s, want %s", name, s, want.status)
	}
}

// The numbers of people in testApprovalSeveralGates.
const (
	onePerson   = 1
	threePeople = 3
)

// severalGates returns the two named gates of the apply phase of the cases: a
// gate of two approvals and a gate of one.
func severalGates() []job.Gate {
	return []job.Gate{
		{
			Type:      job.GateApproval,
			Name:      "default/namespace/acme",
			Approvals: needApprovals,
			Groups:    []string{"platform"},
			GroupIDs:  []string{"grp-a"},
			AllowSelf: false,
			Timeout:   0,
			BindPlan:  true,
			FreshAuth: gate.NoFreshAuth(),
			Users:     nil,
			UserIDs:   nil, MachineIDs: nil, HumansOnly: false,
			UnitOwners: false,
			Scope:      gate.Scope{},
		},
		{
			Type: job.GateApproval, Name: "default", Approvals: 1, Groups: nil, GroupIDs: nil, AllowSelf: false,
			Timeout: 0, BindPlan: true,
			FreshAuth: gate.NoFreshAuth(),
			Users:     nil,
			UserIDs:   nil, MachineIDs: nil, HumansOnly: false,
			UnitOwners: false,
			Scope:      gate.Scope{},
		},
	}
}

// verdictFor is verdict with the names of the gates that the approval fills.
func verdictFor(j *job.Job, subject string, ev job.Event, names ...string) job.Change {
	c := verdict(j, subject, job.VerdictApprove, ev)
	c.Approval.For = names

	return c
}

// serviceID makes a service principal and returns its stable ID.
func serviceID(t *testing.T, h Harness, subject string) string {
	t.Helper()

	if err := h.Domain.CreatePrincipal(t.Context(), subject, identity.KindService); err != nil {
		t.Fatalf("create %s: %v", subject, err)
	}

	id, err := h.Domain.IDOf(t.Context(), subject)
	if err != nil {
		t.Fatalf("ID of %s: %v", subject, err)
	}

	return id
}

// testMachineApproval checks that the approval of a named machine keeps its
// marks in the store, and that the store refuses a machine that no gate accepts,
// a replaced principal and a disabled one, with no help from the service.
func testMachineApproval(t *testing.T, h Harness) {
	t.Helper()

	const bot, other = "deploy-bot", "other-bot"

	f := setUp(t, h)
	ids := map[string]string{bot: serviceID(t, h, bot), other: serviceID(t, h, other)}

	gates := severalGates()
	gates[0].Approvals = 1
	gates[0].MachineIDs = []string{ids[bot]}
	only := gates[1]
	only.Name, only.MachineIDs = "default/collection/acme/prod", []string{ids[bot]}
	gates = append(gates, only)
	j := awaitingApprovalWith(t, h, f, approvalSpec{op: job.OperationApply, key: "", gates: gates})

	if got := j.Phases[1].Gates; !slices.Equal(got[0].MachineIDs, []string{ids[bot]}) || len(got[1].MachineIDs) != 0 {
		t.Fatalf("stored machine IDs = %v and %v, want one and none", got[0].MachineIDs, got[1].MachineIDs)
	}

	machine := func(subject, id string, names ...string) job.Change {
		c := verdictFor(&j, subject, job.EventApprovalRecorded, names...)
		c.Approval.Credential, c.Approval.MachineID = identity.CredentialAccessToken, id

		return c
	}

	refuse := machineRefusalCheck(t, h, f, &j)

	refuse("not named", machine(other, ids[other], gates[0].Name))
	refuse("the ID of another machine", machine(other, ids[bot], gates[0].Name))
	refuse("a gate that names nobody", machine(bot, ids[bot], gates[1].Name))
	refuse("a person on a gate that names machines only",
		verdictFor(&j, "bo", job.EventApprovalRecorded, only.Name))
	refuse("no stored principal", machine("missing", ids[bot], gates[0].Name))

	apply(t, h, f, machine(bot, ids[bot], gates[0].Name))

	got, err := h.Jobs.Get(t.Context(), j.ID)
	if err != nil {
		t.Fatalf("read the machine approval: %v", err)
	}
	if len(got.Phases) < 2 || len(got.Phases[1].Approvals) != 1 {
		t.Fatal("want one stored approval on the apply phase")
	}

	ap := got.Phases[1].Approvals[0]
	if !ap.Machine() || ap.MachineID != ids[bot] || ap.Subject != bot {
		t.Fatalf("stored approval = %+v, want the marks of the machine", ap)
	}
}

// testMachineAuditRollback checks the stored job after the audit append
// fails inside the transaction that recorded a named machine's approval.
func testMachineAuditRollback(t *testing.T, h Harness) {
	t.Helper()

	if h.FailAudit == nil {
		t.Skip("the harness cannot make the audit append fail")
	}

	const bot = "deploy-bot"

	f := setUp(t, h)
	id := serviceID(t, h, bot)
	gates := severalGates()
	gates[0].Approvals = 1
	gates[0].MachineIDs = []string{id}
	j := awaitingApprovalWith(t, h, f, approvalSpec{op: job.OperationApply, key: "", gates: gates})

	c := verdictFor(&j, bot, job.EventApprovalRecorded, gates[0].Name)
	c.Approval.Credential, c.Approval.MachineID = identity.CredentialAccessToken, id

	before, err := h.Domain.AuditEntries(t.Context(), f.fence.Namespace)
	if err != nil {
		t.Fatalf("audit before approval: %v", err)
	}

	h.FailAudit(t)

	_, err = h.Jobs.Apply(t.Context(), c, f.fence, []audit.Entry{entry(f.unit, job.ActionJobApprove)})
	if err == nil || !strings.Contains(err.Error(), "forced audit failure") {
		t.Fatalf("Apply = %v, want the injected audit failure", err)
	}

	got, err := h.Jobs.Get(t.Context(), j.ID)
	if err != nil {
		t.Fatalf("read job after failed approval: %v", err)
	}

	if got.Version != j.Version || got.Current != j.Current || got.State != j.State {
		t.Fatalf("job = version %d, phase %d, state %s, want %d, %d, %s",
			got.Version, got.Current, got.State, j.Version, j.Current, j.State)
	}

	if n := len(got.Phases[got.Current].Approvals); n != 0 {
		t.Fatalf("stored approvals after failed audit = %d, want none", n)
	}

	after, err := h.Domain.AuditEntries(t.Context(), f.fence.Namespace)
	if err != nil || len(after) != len(before) {
		t.Fatalf("audit entries after failed approval = %d, %v, want %d", len(after), err, len(before))
	}
}

// testMachineStarter checks the store directly. AllowSelf never admits the
// machine that started the job. A named person with a token is a machine too.
func testMachineStarter(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	starter := serviceID(t, h, "al")
	person, err := h.Domain.IDOf(t.Context(), "cy")
	if err != nil || person == "" {
		t.Fatalf("ID of cy = %q, %v", person, err)
	}

	gates := severalGates()
	gates[0].MachineIDs, gates[0].AllowSelf = []string{starter, person}, true
	gates[1].MachineIDs = []string{person}
	gates[1].FreshAuth = gate.FreshAuth{Set: true, Seconds: caseWindowSeconds}
	j := waitingForStarter(t, h, f, approvalSpec{op: job.OperationApply, key: "", gates: gates}, starter)

	machine := func(subject, id string, names ...string) job.Change {
		c := verdictFor(&j, subject, job.EventApprovalRecorded, names...)
		c.Approval.Credential, c.Approval.MachineID = identity.CredentialAccessToken, id

		return c
	}

	agent := machine("cy", person, gates[0].Name)
	agent.Approval.Agent = "bot"
	session := machine("cy", person, gates[0].Name)
	session.Approval.Credential = identity.CredentialSession

	refuse := machineRefusalCheck(t, h, f, &j)

	refuse("job starter", machine(j.StartedBy, starter, gates[0].Name))
	refuse("empty ID", machine("cy", "", gates[0].Name))
	refuse("stored window", machine("cy", person, gates[0].Name, gates[1].Name))
	refuse("agent", agent)
	refuse("session with a machine ID", session)

	got := apply(t, h, f, machine("cy", person, gates[0].Name))
	if approvals := got.Phases[1].Approvals; len(approvals) != 1 || approvals[0].MachineID != person {
		t.Fatalf("approvals = %+v, want only the named person's token", approvals)
	}
}

// testDisabledMachineApproval checks that a disabled machine approves nothing.
func testDisabledMachineApproval(t *testing.T, h Harness) {
	t.Helper()

	const bot = "deploy-bot"

	f := setUp(t, h)
	if err := h.Domain.CreatePrincipal(t.Context(), bot, identity.KindService); err != nil {
		t.Fatalf("create principal: %v", err)
	}

	id, err := h.Domain.IDOf(t.Context(), bot)
	if err != nil {
		t.Fatalf("ID = %v", err)
	}

	gates := standardApprovalGates()
	gates[0].MachineIDs = []string{id}
	j := awaitingApprovalWith(t, h, f, approvalSpec{op: job.OperationApply, key: "", gates: gates})

	if err := h.Domain.DisablePrincipal(t.Context(), bot); err != nil {
		t.Fatalf("disable principal: %v", err)
	}

	c := verdictFor(&j, bot, job.EventApprovalRecorded, gates[0].Name)
	c.Approval.Credential, c.Approval.MachineID = identity.CredentialAccessToken, id

	refuse := machineRefusalCheck(t, h, f, &j)
	refuse("disabled machine", c)
}

// machineRefusalCheck reads the job again after each refusal. A failed
// approval must neither consume a version nor leave a vote for another gate.
func machineRefusalCheck(t *testing.T, h Harness, f fixture, j *job.Job) func(string, job.Change) {
	t.Helper()

	return func(name string, c job.Change) {
		t.Helper()

		_, err := h.Jobs.Apply(t.Context(), c, f.fence, nil)
		if !errors.Is(err, job.ErrApproverCredential) {
			t.Fatalf("%s: Apply = %v, want ErrApproverCredential", name, err)
		}

		got, err := h.Jobs.Get(t.Context(), j.ID)
		if err != nil {
			t.Fatalf("%s: read job after refusal: %v", name, err)
		}

		if got.Version != j.Version || got.Current != j.Current || len(got.Phases[j.Current].Approvals) != 0 {
			t.Fatalf("%s: job = version %d, phase %d; want version %d, phase %d and no approvals",
				name, got.Version, got.Current, j.Version, j.Current)
		}
	}
}

func testApprovalSeveralGates(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := awaitingApprovalWith(t, h, f, approvalSpec{op: job.OperationApply, key: "", gates: severalGates()})

	if got := j.Phases[1].Gates; len(got) != 2 || got[0].Name != "default/namespace/acme" || got[1].Name != "default" ||
		got[0].Approvals != 2 || got[1].Approvals != 1 {
		t.Fatalf("stored gates = %+v, want the two named gates in order", got)
	}

	const ns, def = "default/namespace/acme", "default"

	first := apply(t, h, f, verdictFor(&j, "cy", job.EventApprovalRecorded, ns, def))
	checkApprovals(t, "first approval", &first, approvalsWant{
		state: job.StateAwaitingApproval, count: onePerson, status: job.GateWaiting,
	})

	second := apply(t, h, f, verdictFor(&first, "di", job.EventApprovalRecorded, ns))
	checkApprovals(t, "second approval", &second, approvalsWant{
		state: job.StateAwaitingApproval, count: needApprovals, status: job.GateWaiting,
	})

	third := apply(t, h, f, verdictFor(&second, "ed", job.EventApproved, def))
	checkApprovals(t, "third approval", &third, approvalsWant{
		state: job.StateQueued, count: threePeople, status: job.GateOpen,
	})

	got, err := h.Jobs.Get(t.Context(), j.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	for i, want := range [][]string{{ns, def}, {ns}, {def}} {
		if !slices.Equal(got.Phases[1].Approvals[i].For, want) {
			t.Errorf("approval %d For = %v, want %v", i, got.Phases[1].Approvals[i].For, want)
		}
	}
}

func testApprovalOwnerScope(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	chain, err := gate.UnitChain(f.unit, "")
	if err != nil {
		t.Fatalf("unit scope: %v", err)
	}
	scope := chain[len(chain)-1]
	gates := severalGates()
	gates[1].Name = string(gate.ScopedDefaultRequirement(scope))
	gates[1].UnitOwners, gates[1].Scope = true, scope
	j := awaitingApprovalWith(t, h, f, approvalSpec{op: job.OperationApply, key: "", gates: gates})
	apply(t, h, f, verdictFor(&j, "cy", job.EventApprovalRecorded, gates[1].Name))

	got, err := h.Jobs.Get(t.Context(), j.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	stored := got.Phases[1].Gates
	if len(stored) != len(gates) || !stored[1].UnitOwners || stored[1].Scope != scope || stored[0].UnitOwners {
		t.Fatalf(
			"stored gates = %+v, want the second gate to keep scope %s and unit ID %s",
			stored,
			scope,
			scope.UnitID(),
		)
	}
}

func testApprovalUserIDs(t *testing.T, h Harness) {
	t.Helper()

	const mutated = "changed"

	f := setUp(t, h)
	gates := severalGates()
	gates[1].Users = []string{"cy", "ed"}
	gates[1].UserIDs = []string{"prn-cy", "prn-ed"}
	j := awaitingApprovalWith(t, h, f, approvalSpec{op: job.OperationApply, key: "", gates: gates})
	gates[1].UserIDs[0] = mutated

	c := verdictFor(&j, "cy", job.EventApprovalRecorded, gates[1].Name)
	stored := apply(t, h, f, c)
	if c.Approval == nil || c.Approval.Plan == nil {
		t.Fatal("missing verdict or plan")
	}
	wantPlan := *c.Approval.Plan
	c.Approval.For[0] = mutated
	c.Approval.Plan.Plan = mutated

	check := func(j *job.Job) {
		t.Helper()

		phase := &j.Phases[1]
		g := &phase.Gates[1]
		if !slices.Equal(g.Users, []string{"cy", "ed"}) || !slices.Equal(g.UserIDs, []string{"prn-cy", "prn-ed"}) {
			t.Fatalf("stored gate = %+v, want the two users with their original IDs", g)
		}
		if len(phase.Approvals) != 1 || !slices.Equal(phase.Approvals[0].For, []string{gates[1].Name}) {
			t.Fatalf("stored approvals = %+v, want one for default", phase.Approvals)
		}
		if plan := phase.Approvals[0].Plan; plan == nil || *plan != wantPlan {
			t.Fatalf("approval plan = %+v, want the original binding %+v", plan, wantPlan)
		}
	}
	check(&stored)

	stored.Phases[1].Gates[1].Users[0] = mutated
	stored.Phases[1].Gates[1].UserIDs[1] = mutated
	stored.Phases[1].Approvals[0].For[0] = mutated

	got, err := h.Jobs.Get(t.Context(), j.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	check(&got)
}

// caseWindowSeconds is the fresh authentication window of testApprovalWindow.
const caseWindowSeconds = 300

// testApprovalWindow checks that each gate keeps its own window, and that an
// approval keeps the step that met it.
func testApprovalWindow(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	gates := severalGates()
	gates[1].FreshAuth = gate.FreshAuth{Set: true, Seconds: caseWindowSeconds}
	j := awaitingApprovalWith(t, h, f, approvalSpec{op: job.OperationApply, key: "", gates: gates})

	c := verdictFor(&j, "cy", job.EventApprovalRecorded, gates[1].Name)
	c.Approval.Auth, c.Approval.AuthAt = job.ConfirmAuthSSO, c.Approval.At.Add(-time.Minute)
	apply(t, h, f, c)

	got, err := h.Jobs.Get(t.Context(), j.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	stored := got.Phases[1]
	if len(stored.Gates) != len(gates) || stored.Gates[0].FreshAuth.Set ||
		stored.Gates[1].FreshAuth != gates[1].FreshAuth {
		t.Fatalf("stored gates = %+v, want the window on the second gate only", stored.Gates)
	}

	if len(stored.Approvals) != 1 || stored.Approvals[0].Auth != job.ConfirmAuthSSO ||
		!stored.Approvals[0].AuthAt.Equal(c.Approval.AuthAt) {
		t.Fatalf("stored approvals = %+v, want the step of the approval", stored.Approvals)
	}
}

func testApprovalRejected(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := awaitingApproval(t, h, f)

	got := apply(t, h, f, verdict(&j, "cy", job.VerdictReject, job.EventRejected))
	if got.State != job.StateRejected || got.Reason == "" || len(got.Phases[1].Approvals) != 1 ||
		got.Phases[1].Approvals[0].Verdict != job.VerdictReject {
		t.Fatalf("rejection = %s, reason %q, approvals %+v; want rejected with the verdict", got.State, got.Reason,
			got.Phases[1].Approvals)
	}
}

func testApprovalRecordedElsewhere(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	queued := create(t, h, f, newJob(f.unit, job.OperationApply, ""), nil)

	c := change(&queued, job.EventApprovalRecorded)
	c.Approval = &job.Approval{
		Gate:    job.GateApproval,
		For:     []string{""},
		Subject: "cy",
		Agent:   "",
		Verdict: job.VerdictApprove,
		Comment: "",
		Plan:    nil,
		At:      time.Now().UTC(),
		Auth:    "",
		AuthAt:  time.Time{}, Credential: identity.CredentialSession, MachineID: "",
	}

	_, err := h.Jobs.Apply(t.Context(), c, f.fence, nil)
	if !errors.Is(err, job.ErrTransition) {
		t.Fatalf("Apply(approval-recorded) on a queued job = %v, want ErrTransition", err)
	}

	got, err := h.Jobs.Get(t.Context(), queued.ID)
	if err != nil || got.Version != queued.Version || len(got.Phases[0].Approvals) != 0 {
		t.Fatalf("job after the refusal = version %d, %d approvals, %v; want nothing changed", got.Version,
			len(got.Phases[0].Approvals), err)
	}
}

func testApprovalConflict(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := awaitingApproval(t, h, f)

	apply(t, h, f, verdict(&j, "cy", job.VerdictApprove, job.EventApprovalRecorded))

	// A second approver read the job before the first approval was stored.
	_, err := h.Jobs.Apply(t.Context(), verdict(&j, "di", job.VerdictApprove, job.EventApproved), f.fence, nil)
	if !errors.Is(err, job.ErrConflict) {
		t.Fatalf("Apply on the older version = %v, want ErrConflict", err)
	}

	got, err := h.Jobs.Get(t.Context(), j.ID)
	if err != nil || got.State != job.StateAwaitingApproval || len(got.Phases[1].Approvals) != 1 {
		t.Fatalf("job after the conflict = %s, %d approvals, %v; want awaiting-approval, 1", got.State,
			len(got.Phases[1].Approvals), err)
	}
}

func testApprovalOtherPlan(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := awaitingApproval(t, h, f)

	// Both approvers saw another plan than the stored one.
	for i, subject := range []string{"cy", "di"} {
		ev := job.EventApprovalRecorded
		if i == 1 {
			ev = job.EventApproved
		}

		c := verdict(&j, subject, job.VerdictApprove, ev)
		c.Approval.Plan.ApplySHA256 = "other"
		j = apply(t, h, f, c)
	}

	if j.State != job.StateQueued {
		t.Fatalf("state = %s, want queued", j.State)
	}

	c := dispatch(&j)
	c.PlanNotBefore = time.Now().Add(-job.DefaultMaxPlanAge)

	_, err := h.Jobs.Apply(t.Context(), c, f.fence, nil)
	if !errors.Is(err, job.ErrPlanChanged) {
		t.Fatalf("dispatch with approvals of another plan = %v, want ErrPlanChanged", err)
	}
}

// testReplanDropsApprovals proves that the approvals of the reviewed plan do not
// apply to the next plan attempt, and that the earlier attempt names the plan that
// was reviewed.
func testReplanDropsApprovals(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := awaitingApproval(t, h, f)

	for i, subject := range []string{"cy", "di"} {
		ev := job.EventApprovalRecorded
		if i == 1 {
			ev = job.EventApproved
		}

		j = apply(t, h, f, verdict(&j, subject, job.VerdictApprove, ev))
	}

	if j.State != job.StateQueued || len(j.Phases[1].Approvals) != needApprovals ||
		len(j.Phases[0].Earlier) != 0 || j.Phases[0].Earlier != nil {
		t.Fatalf("job after the approvals = %s, %d approvals, %d earlier attempts; want queued with both approvals",
			j.State, len(j.Phases[1].Approvals), len(j.Phases[0].Earlier))
	}

	plan := j.Phases[0].Plan.Binding()
	back := apply(t, h, f, change(&j, job.EventReplan))

	if len(back.Phases[1].Approvals) != 0 || back.Phases[1].Decision != nil {
		t.Fatalf("apply phase after the replan = %+v, want no approvals and no decision", back.Phases[1])
	}

	if len(back.Phases[0].Earlier) != 1 || back.Phases[0].Earlier[0].Plan != plan.Plan {
		t.Fatalf("earlier attempts after the replan = %+v, want the reviewed plan %q", back.Phases[0].Earlier,
			plan.Plan)
	}
}

func testDestroyConfirmation(t *testing.T, h Harness) {
	t.Helper()
	f := setUp(t, h)
	if err := h.Domain.CreatePrincipal(t.Context(), "al", identity.KindPerson); err != nil {
		t.Fatal(err)
	}
	if err := h.Domain.CreatePrincipal(t.Context(), "other", identity.KindPerson); err != nil {
		t.Fatal(err)
	}
	j := waitingForStarter(
		t,
		h,
		f,
		approvalSpec{
			op:    job.OperationDestroy,
			key:   "",
			gates: []job.Gate{job.ConfirmationGate(true)},
		},
		starterIDOf(t, h),
	)
	c := verdict(&j, "other", job.VerdictApprove, job.EventApproved)
	c.Approval.Gate, c.Approval.For = job.GateConfirmation, nil
	c.Approval.Auth, c.Approval.AuthAt = job.ConfirmAuthSSO, c.Approval.At.Add(-time.Minute)
	if _, err := h.Jobs.Apply(t.Context(), c, f.fence, nil); !errors.Is(err, job.ErrAuthStale) {
		t.Fatalf("other requester: %v", err)
	}
	c.Approval.Subject = j.StartedBy
	stored := apply(t, h, f, c)
	if got := stored.Phases[1].Approvals; len(got) != 1 || got[0].Auth != job.ConfirmAuthSSO ||
		got[0].Subject != j.StartedBy {
		t.Fatal("missing requester confirmation")
	}
}

func starterIDOf(t *testing.T, h Harness) string {
	t.Helper()
	id, err := h.Domain.IDOf(t.Context(), "al")
	if err != nil || id == "" {
		t.Fatal("missing starter ID")
	}
	return id
}

func testReplacedStarter(t *testing.T, h Harness) {
	t.Helper()
	f := setUp(t, h)
	if err := h.Domain.CreatePrincipal(t.Context(), "al", identity.KindPerson); err != nil {
		t.Fatal(err)
	}
	j := waitingForStarter(
		t,
		h,
		f,
		approvalSpec{op: job.OperationDestroy, key: "", gates: []job.Gate{job.ConfirmationGate(true)}},
		"prn-previous",
	)
	c := verdict(&j, j.StartedBy, job.VerdictApprove, job.EventApproved)
	c.Approval.Gate, c.Approval.For = job.GateConfirmation, nil
	c.Approval.Auth, c.Approval.AuthAt = job.ConfirmAuthSSO, c.Approval.At.Add(-time.Minute)
	if _, err := h.Jobs.Apply(t.Context(), c, f.fence, nil); !errors.Is(err, job.ErrAuthStale) {
		t.Fatalf("replacement starter: %v", err)
	}
	c = verdict(&j, j.StartedBy, job.VerdictReject, job.EventRejected)
	c.Approval.Gate, c.Approval.For = job.GateConfirmation, nil
	if _, err := h.Jobs.Apply(t.Context(), c, f.fence, nil); !errors.Is(err, job.ErrNotRequester) {
		t.Fatalf("rejection by replacement starter: %v", err)
	}
	got, err := h.Jobs.Get(t.Context(), j.ID)
	if err != nil || got.Version != j.Version || len(got.Phases[1].Approvals) != 0 {
		t.Fatal("refusal changed the job")
	}
}

func testRejectConfirmation(t *testing.T, h Harness) {
	t.Helper()
	f := setUp(t, h)
	if err := h.Domain.CreatePrincipal(t.Context(), "al", identity.KindPerson); err != nil {
		t.Fatal(err)
	}
	j := waitingForStarter(
		t,
		h,
		f,
		approvalSpec{op: job.OperationDestroy, key: "", gates: []job.Gate{job.ConfirmationGate(true)}},
		starterIDOf(t, h),
	)
	c := verdict(&j, j.StartedBy, job.VerdictReject, job.EventRejected)
	c.Approval.Gate, c.Approval.For = job.GateConfirmation, nil
	got := apply(t, h, f, c)
	if got.State != job.StateRejected || len(got.Phases[1].Approvals) != 1 {
		t.Fatal("missing requester rejection")
	}
}

// confirmationOf returns the confirmation verdict v of subject on j, with an
// SSO step of a minute before the verdict for an approval.
func confirmationOf(j *job.Job, subject string, v job.Verdict) job.Change {
	ev := job.EventApproved
	if v == job.VerdictReject {
		ev = job.EventRejected
	}

	c := verdict(j, subject, v, ev)
	c.Approval.Gate, c.Approval.For = job.GateConfirmation, nil
	if v == job.VerdictApprove {
		c.Approval.Auth, c.Approval.AuthAt = job.ConfirmAuthSSO, c.Approval.At.Add(-time.Minute)
	}

	return c
}

// checkConfirmationRefused applies c and wants the error want and no change
// of the job of c.
func checkConfirmationRefused(t *testing.T, h Harness, f fixture, c job.Change, want error) {
	t.Helper()

	if _, err := h.Jobs.Apply(t.Context(), c, f.fence, nil); !errors.Is(err, want) {
		t.Fatalf("Apply(%s) = %v, want %v", c.Approval.Verdict, err, want)
	}

	got, err := h.Jobs.Get(t.Context(), c.Job)
	if err != nil || got.Version != c.Version || len(got.Phases[1].Approvals) != 0 {
		t.Fatal("refusal changed the job")
	}
}

// confirmationJob returns a destroy of al that waits for the confirmation
// of al, with the starter ID starterID.
func confirmationJob(t *testing.T, h Harness, f fixture, starterID func() string) job.Job {
	t.Helper()

	if err := h.Domain.CreatePrincipal(t.Context(), "al", identity.KindPerson); err != nil {
		t.Fatal(err)
	}

	return waitingForStarter(
		t,
		h,
		f,
		approvalSpec{op: job.OperationDestroy, key: "", gates: []job.Gate{job.ConfirmationGate(true)}},
		starterID(),
	)
}

func testConfirmationStaleStep(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := confirmationJob(t, h, f, func() string { return starterIDOf(t, h) })

	for _, at := range []time.Duration{-job.ConfirmFreshness - time.Minute, time.Minute} {
		c := confirmationOf(&j, j.StartedBy, job.VerdictApprove)
		c.Approval.AuthAt = c.Approval.At.Add(at)
		checkConfirmationRefused(t, h, f, c, job.ErrAuthStale)
	}
}

func testConfirmationNoStarterID(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := confirmationJob(t, h, f, func() string { return "" })

	checkConfirmationRefused(t, h, f, confirmationOf(&j, j.StartedBy, job.VerdictApprove), job.ErrAuthStale)
	checkConfirmationRefused(t, h, f, confirmationOf(&j, j.StartedBy, job.VerdictReject), job.ErrNotRequester)
}

func testDisabledStarter(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := confirmationJob(t, h, f, func() string { return starterIDOf(t, h) })

	if err := h.Domain.DisablePrincipal(t.Context(), j.StartedBy); err != nil {
		t.Fatal(err)
	}

	checkConfirmationRefused(t, h, f, confirmationOf(&j, j.StartedBy, job.VerdictApprove), job.ErrAuthStale)
	checkConfirmationRefused(t, h, f, confirmationOf(&j, j.StartedBy, job.VerdictReject), job.ErrNotRequester)
}

// testApprovedWithoutApprovals sends the event that opens a phase with no
// approval and with too few, as if the caller had counted nothing.
func testApprovedWithoutApprovals(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := awaitingApproval(t, h, f)

	open := verdict(&j, "cy", job.VerdictApprove, job.EventApproved)
	if _, err := h.Jobs.Apply(t.Context(), open, f.fence, nil); !errors.Is(err, job.ErrTransition) {
		t.Fatalf("one approval of two = %v, want ErrTransition", err)
	}

	open.Approval = nil
	if _, err := h.Jobs.Apply(t.Context(), open, f.fence, nil); !errors.Is(err, job.ErrTransition) {
		t.Fatalf("no approval = %v, want ErrTransition", err)
	}

	got, err := h.Jobs.Get(t.Context(), j.ID)
	if err != nil || got.Version != j.Version || len(got.Phases[1].Approvals) != 0 {
		t.Fatalf("the refused events changed the job: %+v, %v", got, err)
	}
}

// testDispatchClosedGates dispatches a queued phase whose gates wait, as if the
// caller had counted nothing.
func testDispatchClosedGates(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	waiting := newJob(f.unit, job.OperationRefresh, "")
	waiting.Phases[0].Gates = []job.Gate{windowDefault(shortWindow)}
	j := create(t, h, f, waiting, nil)

	if _, err := h.Jobs.Apply(t.Context(), dispatch(&j), f.fence, nil); !errors.Is(err, job.ErrTransition) {
		t.Fatalf("dispatch behind a waiting gate = %v, want ErrTransition", err)
	}

	assertState(t, h, j.ID, job.StateQueued)

	direct := newJob(f.unit, job.OperationRefresh, "direct")
	direct.Phases[0].Gates = []job.Gate{windowDefault(shortWindow)}

	_, _, err := h.Jobs.Create(t.Context(), *direct, dispatchOf(direct), f.fence, nil)
	if !errors.Is(err, job.ErrTransition) {
		t.Fatalf("create and dispatch behind a waiting gate = %v, want ErrTransition", err)
	}

	if _, err := h.Jobs.Get(t.Context(), direct.ID); !errors.Is(err, job.ErrNotFound) {
		t.Fatalf("read the refused job = %v, want ErrNotFound", err)
	}
}
