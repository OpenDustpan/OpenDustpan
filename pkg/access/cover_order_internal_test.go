package access

import (
	"errors"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
)

// orderReach returns a reach with each pair put in the order of pairs.
func orderReach(pairs []HeldAction) Reach {
	var r Reach
	for i := range pairs {
		reachAdd(&r, pairs[i].Object, pairs[i].Action, reachCause{grantID: "grt-order", actAs: nil})
	}

	return r
}

func orderUnit(t *testing.T, name, id string) identity.Object {
	t.Helper()

	obj, err := identity.UnitObject("opentofu", "acme", name)
	if err != nil {
		t.Fatal(err)
	}

	return obj.WithUnitID(id)
}

// TestHeldActionsOrder sends hostile reaches to the capture step of the cover
// proof. Each want is in action order, then object name order, then stable
// key order. The map of a reach has no order, so each case runs many times.
func TestHeldActionsOrder(t *testing.T) {
	t.Parallel()

	read, outputs := identity.ActionUnitRead, identity.ActionUnitReadOutputs
	col := identity.CollectionObject("acme", "blue").WithCollectionID("col-blue")
	web := orderUnit(t, "web", "ws-web")
	// A same-name replacement: a new workspace with the name of a deleted one.
	oldWeb, newWeb := orderUnit(t, "web", "ws-1old"), orderUnit(t, "web", "ws-2new")
	// A rename: the same stable ID under two names is one key in a reach.
	renamed := orderUnit(t, "web-renamed", "ws-web")
	colA := identity.CollectionObject("acme", "same").WithCollectionID("col-a")
	colB := identity.CollectionObject("acme", "same").WithCollectionID("col-b")

	tests := []struct {
		name string
		in   []HeldAction
		want []HeldAction
	}{
		{
			name: "action before object",
			in:   []HeldAction{{outputs, col}, {read, web}, {outputs, web}, {read, col}},
			want: []HeldAction{{read, col}, {read, web}, {outputs, col}, {outputs, web}},
		},
		{
			name: "same-name unit replacement",
			in:   []HeldAction{{read, newWeb}, {outputs, oldWeb}, {read, oldWeb}},
			want: []HeldAction{{read, oldWeb}, {read, newWeb}, {outputs, oldWeb}},
		},
		{
			name: "same-name collection replacement",
			in:   []HeldAction{{read, colB}, {read, colA}},
			want: []HeldAction{{read, colA}, {read, colB}},
		},
		{
			name: "rename keeps one pair for each action",
			in:   []HeldAction{{read, renamed}, {read, web}},
			want: []HeldAction{{read, renamed}},
		},
		{
			name: "empty reach",
			in:   nil,
			want: []HeldAction{},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			for range 50 {
				got := orderReach(tc.in).heldActions()
				if !slices.Equal(got, tc.want) {
					t.Fatalf("heldActions = %v, want %v", got, tc.want)
				}
			}
		})
	}
}

// TestHeldActionsSkipsNilEntry checks that a nil entry gives no pair.
func TestHeldActionsSkipsNilEntry(t *testing.T) {
	t.Parallel()

	r := orderReach([]HeldAction{{identity.ActionUnitRead, identity.NamespaceObject("acme")}})
	r.entries["nil"] = nil

	want := []HeldAction{{identity.ActionUnitRead, identity.NamespaceObject("acme")}}
	if got := r.heldActions(); !slices.Equal(got, want) {
		t.Fatalf("heldActions = %v, want %v", got, want)
	}
}

// TestCoverProofRefusalOrder checks that a refusal gives no proof and keeps
// the order of the missing actions: action, then object name.
func TestCoverProofRefusalOrder(t *testing.T) {
	t.Parallel()

	read, outputs := identity.ActionUnitRead, identity.ActionUnitReadOutputs
	alpha, beta := identity.NamespaceObject("alpha"), identity.NamespaceObject("beta")
	target := orderReach([]HeldAction{{outputs, alpha}, {read, beta}, {read, alpha}})
	want := []HeldAction{{read, alpha}, {read, beta}, {outputs, alpha}}

	for range 50 {
		proof, missing, err := newCoverProof(t.Context(), orderReach(nil), targetOf(target))
		if err != nil || proof != nil || !slices.Equal(missing, want) {
			t.Fatalf("newCoverProof = %v, %v, %v, want no proof and %v", proof, missing, err, want)
		}

		if err := requireCoverProof(proof); !errors.Is(err, ErrEscalation) {
			t.Fatalf("requireCoverProof(nil) = %v, want ErrEscalation", err)
		}
	}
}

// TestCoverProofCaptureOrder checks that a proof stores the sorted pairs and
// gives a copy.
func TestCoverProofCaptureOrder(t *testing.T) {
	t.Parallel()

	read, outputs := identity.ActionUnitRead, identity.ActionUnitReadOutputs
	alpha, beta := identity.NamespaceObject("alpha"), identity.NamespaceObject("beta")
	holder := orderReach([]HeldAction{{read, alpha}, {read, beta}, {outputs, alpha}, {outputs, beta}})
	target := orderReach([]HeldAction{{outputs, alpha}, {read, beta}, {read, alpha}})
	want := []HeldAction{{read, alpha}, {read, beta}, {outputs, alpha}}

	proof, missing, err := newCoverProof(t.Context(), holder, targetOf(target))
	if err != nil || proof == nil || len(missing) != 0 {
		t.Fatalf("newCoverProof = %v, %v, %v, want a proof", proof, missing, err)
	}

	got := proof.ApprovedReach()
	if !slices.Equal(got, want) {
		t.Fatalf("approved reach = %v, want %v", got, want)
	}

	got[0] = HeldAction{identity.ActionPrincipalManageTokens, identity.ServerObject()}
	if again := proof.ApprovedReach(); !slices.Equal(again, want) {
		t.Fatalf("approved reach after a change of the copy = %v, want %v", again, want)
	}
}
