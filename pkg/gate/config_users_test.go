package gate_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
)

func TestConfigUserIDs(t *testing.T) {
	t.Parallel()

	svc, st := newConfigService(t)
	d := goodDefault(gate.NamespaceScope("acme"))
	r := goodRule(d.Scope)
	d.Approvers = gate.Approvers{
		Groups: nil, GroupIDs: nil, Users: []string{"bob", "alice"},
		UserIDs: []string{"forged", "other"}, MachineIDs: nil, HumansOnly: false, UnitOwners: false,
	}
	r.Approvers = d.Approvers
	_, defErr := svc.PutApprovalDefault(t.Context(), d, 0, callerEntry())
	_, ruleErr := svc.PutApprovalRule(t.Context(), r, 0, callerEntry())
	wantStored(t, defErr, ruleErr)

	if st.def == nil || st.rule == nil {
		t.Fatal("missing default or rule")
	}

	for _, a := range []gate.Approvers{st.def.Approvers, st.rule.Approvers} {
		if !slices.Equal(a.Users, d.Approvers.Users) || !slices.Equal(a.UserIDs, []string{"id-bob", "id-alice"}) {
			t.Errorf("saved approvers = %+v, want the directory IDs in subject order", a)
		}
	}

	if d.Approvers.UserIDs[0] != "forged" {
		t.Fatal("save changed the input IDs")
	}
}

func TestConfigMissingUser(t *testing.T) {
	t.Parallel()

	svc, st := newConfigService(t)
	d := goodDefault(gate.NamespaceScope("acme"))
	d.Approvers.Users = []string{"missing"}
	_, err := svc.PutApprovalDefault(t.Context(), d, 0, callerEntry())

	var reason *gate.ApproversError
	if !errors.As(err, &reason) || reason == nil || reason.Reason != gate.ApproversUserMissing ||
		!errors.Is(err, gate.ErrApprovers) || len(st.writes) != 0 {
		t.Fatalf("save missing user = %v, writes = %d, want ErrApprovers and no write", err, len(st.writes))
	}
}

// fakeUsers gives each subject a distinct stable ID except for the failure cases.
type fakeUsers struct{}

func (fakeUsers) ResolveUser(_ context.Context, name string) (gate.UserRef, error) {
	switch name {
	case "missing":
		return gate.UserRef{}, gate.ErrNotFound
	case "read-error":
		return gate.UserRef{}, context.Canceled
	case "bad-id":
		return gate.UserRef{ID: "", Name: name, Person: true}, nil
	case "wrong-subject":
		return gate.UserRef{ID: "id-alice", Name: "alice", Person: true}, nil
	default:
		return gate.UserRef{ID: "id-" + name, Name: name, Person: name != "bot"}, nil
	}
}

func TestConfigUserLookupRefused(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		users gate.UserResolver
		want  error
	}{
		{"alice", nil, gate.ErrUnavailable},
		{"bad-id", fakeUsers{}, gate.ErrUnavailable},
		{"wrong-subject", fakeUsers{}, gate.ErrUnavailable},
		{"read-error", fakeUsers{}, gate.ErrUnavailable},
		{"bot", fakeUsers{}, gate.ErrApprovers},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			st := &recordingStore{Store: nil, writes: nil, rule: nil, def: nil}
			svc, err := gate.NewConfigService(gate.ConfigServiceConfig{
				Store:       st,
				Namespaces:  fakeNamespaces{},
				Approvers:   fakeGroups{},
				Users:       tc.users,
				Engine:      nil,
				LimitGroups: allowReach,
				Managers:    callerManages{},
				Fresh:       nil,
				Now:         configNow,
			})
			if err != nil {
				t.Fatal(err)
			}

			r := goodRule(gate.NamespaceScope("acme"))
			r.Approvers = gate.Approvers{
				Groups:   nil,
				GroupIDs: nil,
				Users:    []string{tc.name},
				UserIDs:  nil, MachineIDs: nil, HumansOnly: false,
				UnitOwners: false,
			}
			r.Count = 1
			r.FreshAuth = gate.FreshAuth{Set: true, Seconds: 0}

			_, err = svc.PutApprovalRule(t.Context(), r, 0, callerEntry())
			if !errors.Is(err, tc.want) || len(st.writes) != 0 {
				t.Fatalf("save = %v, writes = %d, want %v and no write", err, len(st.writes), tc.want)
			}
		})
	}
}

// countingUsers counts each lookup and gives a new ID on each call, so a test
// can see whether the gate asks the directory again for a repeated subject.
// It does not know the subject "missing".
type countingUsers struct {
	mu    sync.Mutex
	calls int
}

func (c *countingUsers) ResolveUser(_ context.Context, name string) (gate.UserRef, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.calls++

	if name == "missing" {
		return gate.UserRef{}, gate.ErrNotFound
	}

	return gate.UserRef{ID: fmt.Sprintf("id-%s-%d", name, c.calls), Name: name, Person: true}, nil
}

func newCountingService(t *testing.T, users gate.UserResolver) (*gate.ConfigService, *recordingStore) {
	t.Helper()

	st := &recordingStore{Store: nil, writes: nil, rule: nil, def: nil}

	svc, err := gate.NewConfigService(gate.ConfigServiceConfig{
		Store: st, Namespaces: fakeNamespaces{}, Approvers: fakeGroups{},
		Users: users, Engine: nil, LimitGroups: allowReach, Managers: callerManages{}, Fresh: nil, Now: configNow,
	})
	if err != nil {
		t.Fatalf("NewConfigService() = %v", err)
	}

	return svc, st
}

// TestConfigUserNameCheckedBeforeLookup proves that the gate checks each user
// name before any directory lookup, so that a malformed name does not tell
// whether an earlier user exists.
func TestConfigUserNameCheckedBeforeLookup(t *testing.T) {
	t.Parallel()

	users := &countingUsers{mu: sync.Mutex{}, calls: 0}
	svc, st := newCountingService(t, users)
	d := goodDefault(gate.NamespaceScope("acme"))
	d.Approvers.Users = []string{"missing", "alice "}
	_, err := svc.PutApprovalDefault(t.Context(), d, 0, callerEntry())

	var reason *gate.ApproversError
	if !errors.As(err, &reason) || reason == nil || reason.Reason != gate.ApproversUserInvalid {
		t.Errorf("save = %v, want reason %v", err, gate.ApproversUserInvalid)
	}

	if n := users.count(); n != 0 || len(st.writes) != 0 {
		t.Fatalf("resolver calls = %d, writes = %d, want 0 and 0", n, len(st.writes))
	}
}

// TestConfigUserResolvedOnce proves that a repeated subject is resolved once
// for each request, so that it cannot get two IDs.
func TestConfigUserResolvedOnce(t *testing.T) {
	t.Parallel()

	users := &countingUsers{mu: sync.Mutex{}, calls: 0}
	svc, st := newCountingService(t, users)
	d := goodDefault(gate.NamespaceScope("acme"))
	d.Approvers = gate.Approvers{
		Groups: nil, GroupIDs: nil, Users: []string{"a", "a"}, UserIDs: nil,
		MachineIDs: nil, HumansOnly: false, UnitOwners: false,
	}
	d.Count = 1
	_, err := svc.PutApprovalDefault(t.Context(), d, 0, callerEntry())
	wantStored(t, err, nil)

	if st.def == nil {
		t.Fatal("missing default")
	}

	ids := st.def.Approvers.UserIDs
	if len(ids) != 2 || ids[0] == "" || ids[0] != ids[1] {
		t.Errorf("saved IDs = %v, want one ID in both places", ids)
	}

	if n := users.count(); n != 1 {
		t.Errorf("resolver calls = %d, want 1", n)
	}
}

func (fakeUsers) ResolveMachine(_ context.Context, id string) (gate.UserRef, error) {
	switch id {
	case "prn-bot", "prn-bot-2":
		return gate.UserRef{ID: id, Name: "bot", Person: false}, nil
	case "prn-read-error":
		return gate.UserRef{ID: "", Name: "", Person: false}, context.Canceled
	case "prn-other":
		return gate.UserRef{ID: "prn-bot", Name: "bot", Person: false}, nil
	default:
		return gate.UserRef{ID: "", Name: "", Person: false}, fmt.Errorf("%w: machine %q", gate.ErrNotFound, id)
	}
}

func (*countingUsers) ResolveMachine(_ context.Context, id string) (gate.UserRef, error) {
	return gate.UserRef{ID: "", Name: "", Person: false}, fmt.Errorf("%w: machine %q", gate.ErrNotFound, id)
}

func (c *countingUsers) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.calls
}

// TestConfigMachines saves lists of machines in a default and in a rule. A bad
// entry stores nothing.
func TestConfigMachines(t *testing.T) {
	t.Parallel()

	many := make([]string, 101)
	for i := range many {
		many[i] = fmt.Sprintf("prn-%d", i)
	}

	for _, tc := range []struct {
		name  string
		ids   []string
		count int
		fresh gate.FreshAuth
		want  error
	}{
		{"one machine", []string{"prn-bot"}, 1, gate.NoFreshAuth(), nil},
		{"two machines", []string{"prn-bot", "prn-bot-2"}, 2, gate.NoFreshAuth(), nil},
		{"a name", []string{"bot"}, 1, gate.NoFreshAuth(), gate.ErrApprovers},
		{"the ID of no principal", []string{"prn-gone"}, 1, gate.NoFreshAuth(), gate.ErrApprovers},
		{"one good ID and one of no principal", []string{"prn-bot", "prn-gone"}, 1, gate.NoFreshAuth(), gate.ErrApprovers},
		{"the ID of a group", []string{"grp-platform"}, 1, gate.NoFreshAuth(), gate.ErrApprovers},
		{"more approvals than machines", []string{"prn-bot"}, 2, gate.NoFreshAuth(), gate.ErrApprovers},
		{"only a machine with a window", []string{"prn-bot"}, 1, gate.FreshAuth{Set: true, Seconds: 300}, gate.ErrInvalid},
		{"window before lookup", []string{"prn-read-error"}, 1, gate.FreshAuth{Set: true, Seconds: 0}, gate.ErrInvalid},
		{"a failed read", []string{"prn-read-error"}, 1, gate.NoFreshAuth(), gate.ErrUnavailable},
		{"an answer with another ID", []string{"prn-other"}, 1, gate.NoFreshAuth(), gate.ErrUnavailable},
		{"an empty ID", []string{""}, 1, gate.NoFreshAuth(), gate.ErrInvalid},
		{"the same ID twice counts once", []string{"prn-bot", "prn-bot"}, 2, gate.NoFreshAuth(), gate.ErrApprovers},
		{"a hidden character", []string{"prn-bot\u200b"}, 1, gate.NoFreshAuth(), gate.ErrApprovers},
		{"too many", many, 1, gate.NoFreshAuth(), gate.ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			saveMachines(t, tc.ids, tc.count, tc.fresh, tc.want)
		})
	}
}

// saveMachines saves a default and a rule that name ids, and checks that both
// answer want and store the IDs only for nil.
func saveMachines(t *testing.T, ids []string, count int, fresh gate.FreshAuth, want error) {
	t.Helper()

	svc, st := newConfigService(t)
	d := goodDefault(gate.NamespaceScope("acme"))
	d.Count, d.FreshAuth = count, fresh
	d.Approvers = gate.Approvers{
		Groups: nil, GroupIDs: nil, Users: nil, UserIDs: nil, MachineIDs: ids, HumansOnly: false, UnitOwners: false,
	}
	r := goodRule(d.Scope)
	r.Count, r.FreshAuth, r.Approvers = d.Count, d.FreshAuth, d.Approvers

	_, defErr := svc.PutApprovalDefault(t.Context(), d, 0, callerEntry())
	_, ruleErr := svc.PutApprovalRule(t.Context(), r, 0, callerEntry())

	if !errors.Is(defErr, want) || !errors.Is(ruleErr, want) {
		t.Fatalf("save = %v and %v, want %v", defErr, ruleErr, want)
	}

	if want != nil {
		if len(st.writes) != 0 {
			t.Fatalf("writes = %d, want none", len(st.writes))
		}

		return
	}

	if !slices.Equal(st.def.Approvers.MachineIDs, ids) ||
		!slices.Equal(st.rule.Approvers.MachineIDs, ids) {
		t.Fatalf("stored = %+v and %+v, want the machine IDs", st.def.Approvers, st.rule.Approvers)
	}
}

// TestHumansOnlyCount checks that a named machine is valid but cannot
// increase the number of people available for a humans-only rule.
func TestHumansOnlyCount(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		machine string
		count   int
		want    error
	}{
		{"one person", "prn-bot", 1, nil},
		{"machine cannot fill a second slot", "prn-bot", 2, gate.ErrApprovers},
		{"machine ID still needs validation", "prn-gone", 1, gate.ErrApprovers},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			svc, st := newConfigService(t)
			d := goodDefault(gate.NamespaceScope("acme"))
			d.Count, d.FreshAuth = tc.count, gate.NoFreshAuth()
			d.Approvers = gate.Approvers{
				Groups: nil, GroupIDs: nil, Users: []string{"alice"}, UserIDs: nil,
				MachineIDs: []string{tc.machine}, HumansOnly: true, UnitOwners: false,
			}
			r := goodRule(d.Scope)
			r.Count, r.FreshAuth, r.Approvers = d.Count, d.FreshAuth, d.Approvers

			_, defErr := svc.PutApprovalDefault(t.Context(), d, 0, callerEntry())
			_, ruleErr := svc.PutApprovalRule(t.Context(), r, 0, callerEntry())
			if !errors.Is(defErr, tc.want) || !errors.Is(ruleErr, tc.want) {
				t.Fatalf("save = %v and %v, want %v", defErr, ruleErr, tc.want)
			}
			if tc.want == nil {
				checkStoredHumansOnly(t, st, tc.machine)

				return
			}
			if len(st.writes) != 0 {
				t.Fatalf("writes = %d, want none", len(st.writes))
			}
		})
	}
}

// checkStoredHumansOnly verifies that both settings keep the named machine
// even though it cannot contribute an approval.
func checkStoredHumansOnly(t *testing.T, st *recordingStore, machine string) {
	t.Helper()

	if len(st.writes) != 2 || st.def == nil || st.rule == nil {
		t.Fatal("want one stored default and one stored rule")
	}

	for _, got := range []*gate.Approvers{&st.def.Approvers, &st.rule.Approvers} {
		if !got.HumansOnly || !slices.Equal(got.MachineIDs, []string{machine}) {
			t.Fatalf("stored approvers = %+v, want humans only and machine ID %q", got, machine)
		}
	}
}
