package gate

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// TestStateWriteFactsChecksTheChangeAgain sends a state change that is not
// valid straight to the facts builder, as if the check at the boundary of the
// evaluation had not run. The builder is a defense-in-depth layer and stands
// alone: it refuses the change and builds no fact from it.
func TestStateWriteFactsChecksTheChangeAgain(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("opentofu", "acme", "web")
	if err != nil {
		t.Fatal(err)
	}

	other, err := identity.UnitObject("opentofu", "acme", "db")
	if err != nil {
		t.Fatal(err)
	}

	change := func(current string, removed []string) *StateChange {
		return &StateChange{Current: current, Resources: 1, Removed: removed, Unavailable: "", encryptedVersion: ""}
	}

	tests := []struct {
		name  string
		op    OperationKind
		units []identity.Object
		state *StateChange
		want  error
	}{
		{
			"a lock with a state change", OperationLock,
			[]identity.Object{unit},
			change("sv-1", nil), ErrInvalid,
		},
		{
			"a force-write with a state change", OperationForceWrite,
			[]identity.Object{unit},
			change("sv-1", nil), ErrInvalid,
		},
		{
			"a delete with a state change", OperationDelete,
			[]identity.Object{unit},
			change("sv-1", nil), ErrInvalid,
		},
		{
			"an import with a control character in the current version", OperationStateImport,
			[]identity.Object{unit},
			change("sv-1\x1b", nil), ErrInvalid,
		},
		{
			"an import of two units", OperationStateImport,
			[]identity.Object{unit, other},
			change("", nil), ErrInvalid,
		},
		{
			"an unlocked write with a control character in the current version", OperationUnlockedWrite,
			[]identity.Object{unit},
			change("sv-1\x1b", nil), ErrInvalid,
		},
		{
			"an unlocked write with an address with a newline", OperationUnlockedWrite,
			[]identity.Object{unit},
			change("", []string{"a\nb"}), ErrInvalid,
		},
		{
			"an unlocked write of two units", OperationUnlockedWrite,
			[]identity.Object{unit, other},
			change("", nil), ErrInvalid,
		},
		{
			"no current version", OperationRollback,
			[]identity.Object{unit},
			change("", nil), ErrInvalid,
		},
		{
			"an address with a newline", OperationRollback,
			[]identity.Object{unit},
			change("sv-1", []string{"a\nb"}), ErrInvalid,
		},
		{
			"too many addresses", OperationRollback,
			[]identity.Object{unit},
			change("sv-1", make([]string, MaxRemovedAddresses+1)), ErrLimit,
		},
		{
			"an address above its limit", OperationRollback,
			[]identity.Object{unit},
			change("sv-1", []string{strings.Repeat("a", MaxAddressBytes+1)}), ErrLimit,
		},
		{
			"two units", OperationRollback,
			[]identity.Object{unit, other},
			change("sv-1", nil), ErrInvalid,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			c := Change{
				Point:     PointStateWrite,
				Namespace: "acme",
				Ref:       ChangeRef{Kind: ChangeStateWrite, ID: ""},
				Subject: Subject{
					ID:                "alice",
					PrincipalID:       "",
					GroupIDs:          nil,
					Kind:              PrincipalPerson,
					Credential:        CredentialAccessToken,
					AuthAt:            time.Time{},
					BreakGlassAccount: false, Housekeeping: false,
					Job: nil,
				},
				Source:     SourceFacts{Kind: SourceCLI, Ref: "", Protected: false, Commit: "", UpstreamUnit: ""},
				Author:     "alice",
				Operation:  tc.op,
				Units:      tc.units,
				Holders:    nil,
				PlanLock:   false,
				BreakGlass: "",
				Caller:     nil,
				Fence:      namespace.Fence{Namespace: "acme", FailoverVersion: 1},
				State:      tc.state,
				PathSets:   nil,
			}

			f, doc, err := stateWriteFacts(c, unit, "", nil)
			if !errors.Is(err, tc.want) {
				t.Fatalf("stateWriteFacts() err = %v, want %v", err, tc.want)
			}

			if f.State.Available || doc != nil {
				t.Fatalf("stateWriteFacts() built facts %+v and a document from a change that is not valid", f.State)
			}
		})
	}
}

// TestStateWriteFactsOfAFirstState proves that an unlocked write and an import
// fill the state facts from their change, also as the first state of their unit,
// with no current version.
func TestStateWriteFactsOfAFirstState(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("opentofu", "acme", "web")
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		op      OperationKind
		current string
	}{
		{OperationUnlockedWrite, ""},
		{OperationUnlockedWrite, "sv-1"},
		{OperationStateImport, ""},
		{OperationStateImport, "sv-1"},
	} {
		c := Change{
			Point:     PointStateWrite,
			Namespace: "acme",
			Ref:       ChangeRef{Kind: ChangeStateWrite, ID: ""},
			Subject: Subject{
				ID: "alice", PrincipalID: "", GroupIDs: nil, Kind: PrincipalPerson, Credential: CredentialAccessToken,
				AuthAt: time.Time{}, BreakGlassAccount: false, Housekeeping: false, Job: nil,
			},
			Source:     SourceFacts{Kind: SourceCLI, Ref: "", Protected: false, Commit: "", UpstreamUnit: ""},
			Author:     "alice",
			Operation:  tc.op,
			Units:      []identity.Object{unit},
			Holders:    nil,
			PlanLock:   false,
			BreakGlass: "",
			Caller:     nil,
			Fence:      namespace.Fence{Namespace: "acme", FailoverVersion: 1},
			State: &StateChange{
				Current: tc.current, Resources: 2, Removed: []string{"t.b", "t.a", "t.b"}, Unavailable: "",
				encryptedVersion: "",
			},
			PathSets: nil,
		}

		f, _, err := stateWriteFacts(c, unit, "", nil)
		if err != nil {
			t.Fatalf("stateWriteFacts(%s, current %q) = %v", tc.op, tc.current, err)
		}

		if !f.State.Available || f.State.Resources != 2 || strings.Join(f.State.Removed, ",") != "t.a,t.b" {
			t.Fatalf("state facts = %+v, want available, 2 resources, t.a and t.b removed", f.State)
		}
	}
}
