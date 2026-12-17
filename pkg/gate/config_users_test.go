package gate_test

import (
	"context"
	"errors"
	"slices"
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
		UserIDs: []string{"forged", "other"}, UnitOwners: false,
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
				Store: st, Namespaces: fakeNamespaces{}, Approvers: fakeGroups{},
				Users: tc.users, Engine: nil, Now: configNow,
			})
			if err != nil {
				t.Fatal(err)
			}

			r := goodRule(gate.NamespaceScope("acme"))
			r.Approvers = gate.Approvers{
				Groups:     nil,
				GroupIDs:   nil,
				Users:      []string{tc.name},
				UserIDs:    nil,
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
