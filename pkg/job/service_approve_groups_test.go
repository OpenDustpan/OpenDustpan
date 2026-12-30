package job_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

var errGroupsDown = errors.New("principal store is down")

// fakeGroups is a job.GroupReader. members maps a subject to the IDs of its
// groups. Like the real reader, it compares IDs and never names.
type fakeGroups struct {
	members map[string][]string
	// suspended and removed map a subject to the IDs of the groups in which
	// the membership is not active. Like the real reader, the fake ignores them.
	suspended map[string][]string
	removed   map[string][]string
	err       error
	asked     [][]string
}

func (f *fakeGroups) MemberOfAny(_ context.Context, subject string, groupIDs []string) (bool, error) {
	f.asked = append(f.asked, slices.Clone(groupIDs))

	if f.err != nil {
		return false, f.err
	}

	active := func(id string) bool {
		return slices.Contains(f.members[subject], id) &&
			!slices.Contains(f.suspended[subject], id) &&
			!slices.Contains(f.removed[subject], id)
	}

	return slices.ContainsFunc(groupIDs, active), nil
}

// groupGate returns a mod that gives the apply gate the groups names with the
// IDs ids.
func groupGate(names, ids []string) func(*job.Job) {
	return func(j *job.Job) {
		j.Phases[1].Gates[0].Groups, j.Phases[1].Gates[0].GroupIDs = names, ids
	}
}

// groupCase is one approval of a gate that names groups.
type groupCase struct {
	name    string
	names   []string
	ids     []string
	members map[string][]string
	// err is the failure of the reader, and nilPort removes the reader.
	err     error
	nilPort bool
	verdict job.Verdict
	// want is the error of the approval, or nil when it must succeed. asked is
	// the number of calls that the reader must get.
	want  error
	asked int
}

// groupCases are the approvals of carol on a gate of two approvals.
func groupCases() []groupCase {
	platform := []string{"platform"}
	oneID := []string{"grp-1"}
	member := map[string][]string{"carol": {"grp-1"}}

	return []groupCase{
		{"a member of the group", platform, oneID, member, nil, false, job.VerdictApprove, nil, 1},
		{
			"a non-member with job:approve", platform, oneID,
			map[string][]string{},
			nil, false, job.VerdictApprove,
			identity.ErrDenied, 1,
		},
		{
			"a member of another group", platform, oneID,
			map[string][]string{"carol": {"grp-2"}},
			nil, false,
			job.VerdictApprove, identity.ErrDenied, 1,
		},
		{
			"a member of a group with the same name and another ID", platform, oneID,
			map[string][]string{"carol": {"grp-9"}},
			nil, false, job.VerdictApprove, identity.ErrDenied, 1,
		},
		{
			"a group renamed after the gate was made",
			[]string{"old-name"},
			oneID, member, nil, false,
			job.VerdictApprove, nil, 1,
		},
		{
			"a member who left the group after the gate was made", platform, oneID,
			map[string][]string{"carol": {}},
			nil,
			false, job.VerdictApprove, identity.ErrDenied, 1,
		},
		{
			"a failure of the reader",
			platform,
			oneID,
			member,
			errGroupsDown,
			false,
			job.VerdictApprove,
			errGroupsDown,
			1,
		},
		{"no reader", platform, oneID, nil, nil, true, job.VerdictApprove, identity.ErrDenied, 0},
		{"names with no IDs", platform, nil, member, nil, false, job.VerdictApprove, identity.ErrDenied, 0},
		{
			"an empty group ID", platform,
			[]string{""},
			map[string][]string{"carol": {""}},
			nil, false, job.VerdictApprove, identity.ErrDenied, 0,
		},
		{
			"fewer IDs than names",
			[]string{"platform", "sre"},
			oneID, member, nil, false, job.VerdictApprove,
			identity.ErrDenied, 0,
		},
		{"a gate with no groups and no reader", nil, nil, nil, nil, true, job.VerdictApprove, nil, 0},
		{
			"a rejection by a non-member", platform, oneID,
			map[string][]string{},
			nil, false, job.VerdictReject,
			identity.ErrDenied, 0,
		},
	}
}

func TestApproveChecksTheGroupsOfTheGate(t *testing.T) {
	t.Parallel()

	for _, tc := range groupCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkGroupCase(t, &tc)
		})
	}
}

// checkGroupCase runs the approval of tc and fails t when the answer, the
// writes or the calls of the reader are not what tc says.
func checkGroupCase(t *testing.T, tc *groupCase) {
	t.Helper()

	reader := &fakeGroups{members: tc.members, suspended: nil, removed: nil, err: tc.err, asked: nil}

	var port job.GroupReader = reader
	if tc.nilPort {
		port = nil
	}

	r := approveRigWithGroups(t, openPolicy(), port)
	r.seed(groupGate(tc.names, tc.ids))

	_, err := r.svc.Approve(t.Context(), actorOf("carol"), approveID, tc.verdict, r.binding(), "")
	if !errors.Is(err, tc.want) {
		t.Fatalf("Approve = %v, want %v", err, tc.want)
	}

	wantChanges := 1

	if tc.want != nil {
		wantChanges = 0

		// The handler audits only a *DeniedError, so each refusal has that type.
		if _, ok := errors.AsType[*job.DeniedError](err); !ok {
			t.Errorf("Approve = %v, want a *DeniedError that the handler audits", err)
		}
	}

	if len(r.store.applies) != wantChanges {
		t.Errorf("changes = %d, want %d", len(r.store.applies), wantChanges)
	}

	if len(reader.asked) != tc.asked {
		t.Fatalf("reader calls = %d, want %d", len(reader.asked), tc.asked)
	}

	if tc.asked > 0 && !slices.Equal(reader.asked[0], tc.ids) {
		t.Errorf("reader asked for %v, want the IDs %v of the gate", reader.asked[0], tc.ids)
	}
}

// TestApproveRefusesAnInactiveMemberOfTheGroup proves that a member whose
// membership is suspended or removed cannot approve, and that an active member
// of the same group can. The reader owns the rule of what is active, so the
// fake keeps the state of each membership and the approval must follow its
// answer.
func TestApproveRefusesAnInactiveMemberOfTheGroup(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		suspended map[string][]string
		removed   map[string][]string
		want      error
	}{
		{"an active member", nil, nil, nil},
		{"a suspended member", map[string][]string{"carol": {"grp-1"}}, nil, identity.ErrDenied},
		{"a removed member", nil, map[string][]string{"carol": {"grp-1"}}, identity.ErrDenied},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			members := map[string][]string{"carol": {"grp-1"}}
			ids := []string{"grp-1"}
			names := []string{"platform"}

			reader := &fakeGroups{
				members: members, suspended: tc.suspended, removed: tc.removed, err: nil, asked: nil,
			}

			r := approveRigWithGroups(t, openPolicy(), reader)
			r.seed(groupGate(names, ids))

			_, err := r.svc.Approve(t.Context(), actorOf("carol"), approveID, job.VerdictApprove, r.binding(), "")
			if !errors.Is(err, tc.want) {
				t.Fatalf("Approve = %v, want %v", err, tc.want)
			}

			wantChanges := 1
			if tc.want != nil {
				wantChanges = 0

				if _, ok := errors.AsType[*job.DeniedError](err); !ok {
					t.Errorf("Approve = %v, want a *DeniedError that the handler audits", err)
				}
			}

			if len(r.store.applies) != wantChanges {
				t.Errorf("changes = %d, want %d", len(r.store.applies), wantChanges)
			}
		})
	}
}

// platformGate and dbGate are gates of one approval that name a group.
func platformGate() job.Gate {
	return job.Gate{
		Type: job.GateApproval, Name: "platform", Approvals: 1, Groups: []string{"platform"},
		GroupIDs: []string{"grp-a"}, AllowSelf: false, Timeout: 0, BindPlan: true,
		Users:   nil,
		UserIDs: nil, MachineIDs: nil, HumansOnly: false,
		UnitOwners: false,
		Scope:      gate.Scope{},
		FreshAuth:  gate.NoFreshAuth(),
	}
}

func dbaGate() job.Gate {
	return job.Gate{
		Type: job.GateApproval, Name: "dba", Approvals: 1, Groups: []string{"dba"},
		GroupIDs: []string{"grp-b"}, AllowSelf: false, Timeout: 0, BindPlan: true,
		Users:   nil,
		UserIDs: nil, MachineIDs: nil, HumansOnly: false,
		UnitOwners: false,
		Scope:      gate.Scope{},
		FreshAuth:  gate.NoFreshAuth(),
	}
}

// twoGroupGates seeds the apply phase with the gates platform (group grp-a) and
// dba (group grp-b), one approval each.
func twoGroupGates(j *job.Job) {
	j.Phases[1].Gates = []job.Gate{platformGate(), dbaGate()}
}

// groupAndOpenGates seeds the apply phase with the gate platform and a gate
// named open that names no group.
func groupAndOpenGates(j *job.Job) {
	open := job.Gate{
		Type: job.GateApproval, Name: "open", Approvals: 1, Groups: nil, GroupIDs: nil,
		AllowSelf: false, Timeout: 0, BindPlan: true,
		Users:   nil,
		UserIDs: nil, MachineIDs: nil, HumansOnly: false,
		UnitOwners: false,
		Scope:      gate.Scope{},
		FreshAuth:  gate.NoFreshAuth(),
	}

	j.Phases[1].Gates = []job.Gate{platformGate(), open}
}

// severalCase is one approval on a phase with several gates.
type severalCase struct {
	name      string
	gates     func(*job.Job)
	subject   string
	members   map[string][]string
	suspended map[string][]string
	err       error
	nilPort   bool
	want      error
	wantFor   []string
	asked     int
}

func newSeveralCase(name string, gates func(*job.Job), subject string, members map[string][]string) severalCase {
	return severalCase{
		name: name, gates: gates, subject: subject, members: members, suspended: nil, err: nil, nilPort: false,
		want: nil, wantFor: nil, asked: 0,
	}
}

func (c severalCase) expect(want error, wantFor []string, asked int) severalCase {
	c.want, c.wantFor, c.asked = want, wantFor, asked

	return c
}

func severalCases() []severalCase {
	carol := func(ids ...string) map[string][]string { return map[string][]string{"carol": ids} }

	suspended := newSeveralCase("an inactive member is refused", twoGroupGates, "carol", carol("grp-a")).
		expect(identity.ErrDenied, nil, 2)
	suspended.suspended = carol("grp-a")

	broken := newSeveralCase("a failure of the reader is refused", twoGroupGates, "carol", carol("grp-a")).
		expect(errGroupsDown, nil, 1)
	broken.err = errGroupsDown

	noReader := newSeveralCase("no reader is refused", twoGroupGates, "carol", nil).expect(identity.ErrDenied, nil, 0)
	noReader.nilPort = true

	return []severalCase{
		newSeveralCase("a member of group platform fills platform only", twoGroupGates, "carol", carol("grp-a")).
			expect(nil, []string{"platform"}, 2),
		newSeveralCase("a member of both groups holds both gates", twoGroupGates, "carol", carol("grp-a", "grp-b")).
			expect(nil, []string{"platform", "dba"}, 2),
		newSeveralCase("a member of neither group is refused", twoGroupGates, "carol", carol("grp-z")).
			expect(identity.ErrDenied, nil, 2),
		suspended,
		broken,
		noReader,
		newSeveralCase("a gate with no groups holds a person in no group", groupAndOpenGates, "carol", carol("grp-z")).
			expect(nil, []string{"open"}, 1),
		newSeveralCase("the starter is refused when no gate allows it", twoGroupGates, "alice",
			map[string][]string{"alice": {"grp-a", "grp-b"}}).expect(job.ErrSelfApproval, nil, 0),
	}
}

// TestApproveSeveralGates proves that an approval records the gates that hold
// the approver in For, and refuses an approver that no gate holds.
func TestApproveSeveralGates(t *testing.T) {
	t.Parallel()

	for _, tc := range severalCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkSeveralCase(t, &tc)
		})
	}
}

func checkSeveralCase(t *testing.T, tc *severalCase) {
	t.Helper()

	reader := &fakeGroups{members: tc.members, suspended: tc.suspended, removed: nil, err: tc.err, asked: nil}

	var port job.GroupReader = reader
	if tc.nilPort {
		port = nil
	}

	r := approveRigWithGroups(t, openPolicy(), port)
	r.seed(tc.gates)

	_, err := r.svc.Approve(t.Context(), actorOf(tc.subject), approveID, job.VerdictApprove, r.binding(), "")
	if !errors.Is(err, tc.want) {
		t.Fatalf("Approve = %v, want %v", err, tc.want)
	}

	if len(reader.asked) != tc.asked {
		t.Errorf("reader calls = %d, want %d", len(reader.asked), tc.asked)
	}

	if tc.want != nil {
		checkSeveralRefusal(t, r, tc, err)

		return
	}

	if len(r.store.applies) != 1 {
		t.Fatalf("changes = %d, want 1", len(r.store.applies))
	}

	if got := r.store.applies[0].Approval.For; !slices.Equal(got, tc.wantFor) {
		t.Fatalf("For = %v, want %v", got, tc.wantFor)
	}
}

// checkSeveralRefusal fails t when a refusal wrote a change, when a denial is
// not a *DeniedError that the handler audits, or when a refusal of a person in
// no group does not name the requirements.
func checkSeveralRefusal(t *testing.T, r *rig, tc *severalCase, err error) {
	t.Helper()

	if len(r.store.applies) != 0 {
		t.Fatalf("changes = %d, want none after a refusal", len(r.store.applies))
	}

	if !errors.Is(tc.want, identity.ErrDenied) && !errors.Is(tc.want, errGroupsDown) {
		return
	}

	denied, ok := errors.AsType[*job.DeniedError](err)
	if !ok {
		t.Fatalf("Approve = %v, want a *DeniedError that the handler audits", err)
	}

	if errors.Is(tc.want, identity.ErrDenied) && tc.members != nil && tc.err == nil &&
		!strings.Contains(denied.Error(), "platform") {
		t.Errorf("refusal = %q, want the names of the requirements", denied.Error())
	}
}

// TestApproveSeveralGatesRepeat proves that a second approval by one person is
// refused with ErrAlreadyApproved, also when the person holds two gates.
func TestApproveSeveralGatesRepeat(t *testing.T) {
	t.Parallel()

	reader := &fakeGroups{
		members: map[string][]string{"carol": {"grp-a", "grp-b"}}, suspended: nil, removed: nil, err: nil, asked: nil,
	}

	r := approveRigWithGroups(t, openPolicy(), reader)
	r.seed(func(j *job.Job) {
		twoGroupGates(j)
		j.Phases[1].Approvals = []job.Approval{approvedBy("carol")}
		j.Phases[1].Approvals[0].For = []string{"platform", "dba"}
	})

	_, err := r.svc.Approve(t.Context(), actorOf("carol"), approveID, job.VerdictApprove, r.binding(), "")
	if !errors.Is(err, job.ErrAlreadyApproved) {
		t.Fatalf("Approve = %v, want ErrAlreadyApproved", err)
	}

	if len(r.store.applies) != 0 {
		t.Fatalf("changes = %d, want none", len(r.store.applies))
	}
}

// TestApproveSeveralGatesOnePersonFillsOneSlot proves that the event stays
// approval-recorded after the one person who holds both gates approves, and
// becomes approved only with a second person.
func TestApproveSeveralGatesOnePersonFillsOneSlot(t *testing.T) {
	t.Parallel()

	reader := &fakeGroups{
		members:   map[string][]string{"carol": {"grp-a", "grp-b"}, "dave": {"grp-b"}},
		suspended: nil, removed: nil, err: nil, asked: nil,
	}

	r := approveRigWithGroups(t, openPolicy(), reader)
	r.seed(twoGroupGates)

	_, err := r.svc.Approve(t.Context(), actorOf("carol"), approveID, job.VerdictApprove, r.binding(), "")
	if err != nil {
		t.Fatalf("Approve by carol: %v", err)
	}

	if got := r.store.applies[0].Event; got != job.EventApprovalRecorded {
		t.Fatalf("event after one person who holds two gates = %s, want %s", got, job.EventApprovalRecorded)
	}

	requirements := ""

	for _, c := range r.store.applyEntries[0][0].Changes {
		if c.Key == "requirements" {
			requirements = c.New
		}
	}

	if requirements != "platform,dba" {
		t.Errorf("audit change requirements = %q, want platform,dba", requirements)
	}

	r2 := approveRigWithGroups(t, openPolicy(), reader)
	r2.seed(func(j *job.Job) {
		twoGroupGates(j)
		first := approvedBy("carol")
		first.For = []string{"platform", "dba"}
		j.Phases[1].Approvals = []job.Approval{first}
	})

	_, err = r2.svc.Approve(t.Context(), actorOf("dave"), approveID, job.VerdictApprove, r2.binding(), "")
	if err != nil {
		t.Fatalf("Approve by dave: %v", err)
	}

	if got := r2.store.applies[0].Event; got != job.EventApproved {
		t.Fatalf("event after carol and dave = %s, want %s", got, job.EventApproved)
	}
}

// TestApproveSeveralGatesStarterFillsOnlyGatesThatAllowIt proves that the
// starter, who holds the groups of two gates, can fill only the gate that
// allows the starter, and gets ErrSelfApproval when it holds only the gate that
// does not.
func TestApproveSeveralGatesStarterFillsOnlyGatesThatAllowIt(t *testing.T) {
	t.Parallel()

	allowPlatform := func(j *job.Job) {
		twoGroupGates(j)
		j.Phases[1].Gates[0].AllowSelf = true
	}

	tests := []struct {
		name    string
		members map[string][]string
		want    error
		wantFor []string
	}{
		{"the starter holds both gates", map[string][]string{"alice": {"grp-a", "grp-b"}}, nil, []string{"platform"}},
		{
			"the starter holds only the gate that refuses it",
			map[string][]string{"alice": {"grp-b"}},
			job.ErrSelfApproval,
			nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			reader := &fakeGroups{members: tc.members, suspended: nil, removed: nil, err: nil, asked: nil}
			r := approveRigWithGroups(t, openPolicy(), reader)
			r.seed(allowPlatform)

			_, err := r.svc.Approve(t.Context(), actorOf("alice"), approveID, job.VerdictApprove, r.binding(), "")
			if !errors.Is(err, tc.want) {
				t.Fatalf("Approve = %v, want %v", err, tc.want)
			}

			if tc.want != nil {
				if len(r.store.applies) != 0 {
					t.Fatalf("changes = %d, want none", len(r.store.applies))
				}

				return
			}

			if got := r.store.applies[0].Approval.For; !slices.Equal(got, tc.wantFor) {
				t.Fatalf("For = %v, want %v", got, tc.wantFor)
			}
		})
	}
}

type fakePrincipalIDs struct {
	id    string
	err   error
	asked []string
}

func (f *fakePrincipalIDs) IDOf(_ context.Context, subject string) (string, error) {
	f.asked = append(f.asked, subject)

	return f.id, f.err
}

func TestApproveNamedUsers(t *testing.T) {
	t.Parallel()

	saved := []string{"prn-1"}
	carol := []string{"carol"}

	for _, tc := range []struct {
		name       string
		users, ids []string
		current    string
		readErr    error
		nilPort    bool
		want       error
	}{
		{"removed and made again", carol, saved, "prn-2", nil, false, job.ErrNoRequirement},
		{"renamed", []string{"old-name"}, saved, "prn-1", nil, false, nil},
		{"missing or disabled", carol, saved, "", nil, false, job.ErrNoRequirement},
		{"read error", carol, saved, "prn-1", errGroupsDown, false, errGroupsDown},
		{"nil port", carol, saved, "", nil, true, identity.ErrDenied},
		{"missing IDs", carol, nil, "prn-1", nil, false, identity.ErrDenied},
		{"IDs only", nil, saved, "prn-1", nil, false, identity.ErrDenied},
		{"empty ID", []string{"carol", "bo"}, []string{"prn-1", ""}, "prn-1", nil, false, identity.ErrDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var reader job.PrincipalIDs
			if !tc.nilPort {
				reader = &fakePrincipalIDs{id: tc.current, err: tc.readErr, asked: nil}
			}

			r := approveRigWithReaders(t, openPolicy(), nil, reader)
			r.seed(func(j *job.Job) {
				g := &j.Phases[1].Gates[0]
				g.Users, g.UserIDs = tc.users, tc.ids
			})

			_, err := r.svc.Approve(t.Context(), actorOf("carol"), approveID, job.VerdictApprove, r.binding(), "")
			if !errors.Is(err, tc.want) {
				t.Fatalf("Approve = %v, want %v", err, tc.want)
			}

			checkNamedUserResult(t, r, err, tc.want)
		})
	}
}

func checkNamedUserResult(t *testing.T, r *rig, err, want error) {
	t.Helper()

	if want == nil {
		if len(r.store.applies) != 1 {
			t.Fatalf("changes = %d, want 1", len(r.store.applies))
		}

		return
	}

	_, denied := errors.AsType[*job.DeniedError](err)
	if !denied || !errors.Is(err, identity.ErrDenied) || len(r.store.applies) != 0 {
		t.Fatalf("Approve = %v, changes = %d, want an audited denial and no write", err, len(r.store.applies))
	}
}

func TestApproveNamedUsersAndGroups(t *testing.T) {
	t.Parallel()

	ids := &fakePrincipalIDs{id: "prn-1", err: nil, asked: nil}
	groups := &fakeGroups{
		members:   map[string][]string{"carol": {"grp-b"}},
		suspended: nil, removed: nil, err: nil, asked: nil,
	}
	r := approveRigWithReaders(t, openPolicy(), groups, ids)
	r.seed(func(j *job.Job) {
		users, members, other := platformGate(), dbaGate(), platformGate()
		users.Users, users.UserIDs = []string{"carol"}, []string{"prn-1"}
		members.Users, members.UserIDs = []string{"bo"}, []string{"prn-2"}
		other.Name, other.Users, other.UserIDs = "other", []string{"bo"}, []string{"prn-2"}
		j.Phases[1].Gates = []job.Gate{users, members, other}
	})

	_, err := r.svc.Approve(t.Context(), actorOf("carol"), approveID, job.VerdictApprove, r.binding(), "")
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(ids.asked, []string{"carol"}) {
		t.Fatalf("ID reads = %v, want only carol once", ids.asked)
	}

	if got := r.store.applies[0].Approval.For; !slices.Equal(got, []string{"platform", "dba"}) {
		t.Fatalf("For = %v, want platform and dba", got)
	}
}

type ownerReader struct {
	list   []job.UnitOwner
	err    error
	scopes []gate.Scope
	units  []identity.Object
}

func (r *ownerReader) UnitOwners(_ context.Context, unit identity.Object, scope gate.Scope) ([]job.UnitOwner, error) {
	r.scopes = append(r.scopes, scope)
	r.units = append(r.units, unit)

	return r.list, r.err
}

type ownerGroups struct {
	err   error
	asked []string
}

func (g *ownerGroups) GroupIDOf(_ context.Context, name string) (string, error) {
	g.asked = append(g.asked, name)

	return "grp-a", g.err
}

func ownerRig(t *testing.T, owners job.UnitOwnerReader, names job.GroupNames) *rig {
	t.Helper()

	return newRig(t, func(cfg *job.ServiceConfig, r *rig) {
		cfg.Approvers = openPolicy()
		cfg.Owners, cfg.GroupNames = owners, names
		cfg.Principals = &fakePrincipalIDs{id: "prn-1", err: nil, asked: nil}
		cfg.Groups = &fakeGroups{
			members:   map[string][]string{"carol": {"grp-a"}},
			suspended: nil,
			removed:   nil,
			err:       nil,
			asked:     nil,
		}

		for _, action := range []identity.Action{job.ActionJobRead, job.ActionJobApprove} {
			r.authz.allow[string(action)+" "+r.unit.String()] = true
		}
	})
}

func ownerGate(scope gate.Scope) job.Gate {
	g := twoApprovals()
	g.Name = string(gate.ScopedDefaultRequirement(scope))
	g.UnitOwners, g.Scope = true, scope

	return g
}

func TestApproveUnitOwners(t *testing.T) {
	t.Parallel()

	ns := gate.NamespaceScope("acme")
	person := job.UnitOwner{PrincipalID: "prn-1", GroupName: ""}
	other := job.UnitOwner{PrincipalID: "prn-2", GroupName: ""}
	group := job.UnitOwner{PrincipalID: "", GroupName: "platform"}
	bad := job.UnitOwner{PrincipalID: "", GroupName: ""}
	both := job.UnitOwner{PrincipalID: "prn-1", GroupName: "platform"}
	read := func(list ...job.UnitOwner) job.UnitOwnerReader {
		return &ownerReader{list: list, err: nil, scopes: nil, units: nil}
	}

	for _, tc := range []struct {
		name   string
		scope  gate.Scope
		owners job.UnitOwnerReader
		names  job.GroupNames
		want   error
	}{
		{"principal owner", ns, read(person), nil, nil},
		{"another principal owns the unit", ns, read(other), nil, job.ErrNoRequirement},
		{"group owner", ns, read(group), &ownerGroups{err: nil, asked: nil}, nil},
		{"text owner filtered by the reader", ns, read(), nil, job.ErrNoRequirement},
		{"no owners", ns, read(), nil, job.ErrNoRequirement},
		{"no owner reader", ns, nil, nil, identity.ErrDenied},
		{"no group resolver", ns, read(group), nil, identity.ErrDenied},
		{"missing group", ns, read(group), &ownerGroups{err: job.ErrNotFound, asked: nil}, job.ErrNoRequirement},
		{"group lookup fails", ns, read(person, group), &ownerGroups{err: errGroupsDown, asked: nil}, errGroupsDown},
		{"context read fails", ns, &ownerReader{list: nil, err: errGroupsDown, scopes: nil, units: nil}, nil, errGroupsDown},
		{"zero scope", gate.Scope{}, read(person), nil, identity.ErrDenied},
		{"invalid owner after a match", ns, read(person, bad), &ownerGroups{err: nil, asked: nil}, identity.ErrDenied},
		{"owner with principal and group", ns, read(both), &ownerGroups{err: nil, asked: nil}, identity.ErrDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := ownerRig(t, tc.owners, tc.names)
			r.seed(func(j *job.Job) { j.Phases[1].Gates = []job.Gate{ownerGate(tc.scope)} })
			_, err := r.svc.Approve(t.Context(), actorOf("carol"), approveID, job.VerdictApprove, r.binding(), "")
			if !errors.Is(err, tc.want) {
				t.Fatalf("Approve = %v, want %v", err, tc.want)
			}

			checkNamedUserResult(t, r, err, tc.want)
		})
	}
}

func TestApproveReadsEachOwnerScope(t *testing.T) {
	t.Parallel()

	group := job.UnitOwner{PrincipalID: "", GroupName: "platform"}
	owners := &ownerReader{list: []job.UnitOwner{group}, err: nil, scopes: nil, units: nil}
	names := &ownerGroups{err: nil, asked: nil}
	r := ownerRig(t, owners, names)
	ns, col := gate.NamespaceScope("acme"), gate.CollectionScope("acme", "prod")
	r.seed(func(j *job.Job) { j.Phases[1].Gates = []job.Gate{ownerGate(ns), ownerGate(col)} })

	_, err := r.svc.Approve(t.Context(), actorOf("carol"), approveID, job.VerdictApprove, r.binding(), "")
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(owners.scopes, []gate.Scope{ns, col}) ||
		!slices.Equal(owners.units, []identity.Object{r.unit, r.unit}) {
		t.Fatalf("read owners of %v at %v, want the job unit at both scopes", owners.units, owners.scopes)
	}

	if !slices.Equal(names.asked, []string{"platform"}) {
		t.Fatalf("group lookups = %v, want platform once", names.asked)
	}

	if got := r.store.applies[0].Approval.For; !slices.Equal(got, []string{ownerGate(ns).Name, ownerGate(col).Name}) {
		t.Fatalf("For = %v, want both requirements", got)
	}
}

func TestApproveOwnersChangeAfterApproval(t *testing.T) {
	t.Parallel()

	person := job.UnitOwner{PrincipalID: "prn-1", GroupName: ""}
	owners := &ownerReader{list: []job.UnitOwner{person}, err: nil, scopes: nil, units: nil}
	r := ownerRig(t, owners, &ownerGroups{err: nil, asked: nil})
	g := ownerGate(gate.NamespaceScope("acme"))
	r.seed(func(j *job.Job) { j.Phases[1].Gates = []job.Gate{g} })

	_, err := r.svc.Approve(t.Context(), actorOf("dave"), approveID, job.VerdictApprove, r.binding(), "")
	if err != nil {
		t.Fatal(err)
	}

	first := r.store.applies[0].Approval
	if !slices.Equal(first.For, []string{g.Name}) {
		t.Fatalf("For = %v, want %s", first.For, g.Name)
	}

	// The fake store records changes separately. Seed the second read
	// with the recorded approval after the owner changes.
	owners.list = []job.UnitOwner{{PrincipalID: "", GroupName: "platform"}}
	r.seed(func(j *job.Job) {
		j.Phases[1].Gates = []job.Gate{g}
		j.Phases[1].Approvals = []job.Approval{*first}
	})

	_, err = r.svc.Approve(t.Context(), actorOf("carol"), approveID, job.VerdictApprove, r.binding(), "")
	if err != nil {
		t.Fatal(err)
	}

	if len(owners.scopes) != 2 || r.store.applies[1].Event != job.EventApproved {
		t.Fatalf(
			"reads = %d, event = %s, want one read per approval and both approvals counted",
			len(owners.scopes),
			r.store.applies[1].Event,
		)
	}
}
