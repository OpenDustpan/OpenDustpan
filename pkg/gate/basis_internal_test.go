package gate

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
)

// TestBasisOfCoversEachInput checks that each input of a decision changes the
// basis, and that the order of the groups does not.
func TestBasisOfCoversEachInput(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("pulumi", "acme", "app/dev")
	if err != nil {
		t.Fatal(err)
	}

	type input struct {
		principal string
		groups    []string
		facts     map[string]any
		revision  string
		engine    string
	}

	basis := func(in input) string {
		var (
			c     Change
			facts Facts
		)

		c.Subject.PrincipalID, c.Subject.GroupIDs = in.principal, in.groups

		b, err := basisOf(c, &unitEval{
			unit: unit, scopes: nil, facts: facts, doc: in.facts, pathSets: nil,
		}, in.revision, in.engine)
		if err != nil {
			t.Fatal(err)
		}

		return b
	}

	base := input{
		principal: "p1", groups: []string{"g1", "g2"}, facts: map[string]any{"a": "b"}, revision: "r1", engine: "e1",
	}

	reordered := base
	reordered.groups = []string{"g2", "g1"}

	if !sameBasis(basis(base), basis(reordered)) {
		t.Fatal("the order of the groups changed the basis")
	}

	for name, change := range map[string]func(*input){
		"principal": func(in *input) { in.principal = "p2" },
		"groups":    func(in *input) { in.groups = []string{"g1"} },
		"facts":     func(in *input) { in.facts = map[string]any{"a": "c"} },
		"revision":  func(in *input) { in.revision = "r2" },
		"engine":    func(in *input) { in.engine = "e2" },
	} {
		other := base
		change(&other)

		if sameBasis(basis(base), basis(other)) {
			t.Errorf("a change of the %s did not change the basis", name)
		}
	}

	if sameBasis("", "") {
		t.Error("two empty values match")
	}
}
