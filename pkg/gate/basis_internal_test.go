package gate

import (
	"reflect"
	"testing"

	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
)

// TestBasisOfCoversEachInput checks that each input of a decision changes the
// basis, and that the order of the groups does not.
func TestBasisOfCoversEachInput(t *testing.T) {
	t.Parallel()

	type input struct {
		unit       string
		unitID     string
		principal  string
		groups     []string
		facts      map[string]any
		revision   string
		engine     string
		breakGlass string
	}

	basis := func(in input) string {
		t.Helper()

		var (
			c     Change
			facts Facts
		)

		unit, err := identity.UnitObject("pulumi", "acme", in.unit)
		if err != nil {
			t.Fatal(err)
		}

		c.Subject.PrincipalID, c.Subject.GroupIDs = in.principal, in.groups
		c.BreakGlass = in.breakGlass

		b, err := basisOf(c, &unitEval{
			unit: unit, id: in.unitID, scopes: nil, facts: facts, doc: in.facts, pathSets: nil,
		}, in.revision, in.engine)
		if err != nil {
			t.Fatal(err)
		}

		return b
	}

	base := input{
		unit:       "app/dev",
		unitID:     "unit-1",
		principal:  "p1",
		groups:     []string{"g1", "g2"},
		facts:      map[string]any{"a": "b"},
		revision:   "r1",
		engine:     "e1",
		breakGlass: "",
	}

	reordered := base
	reordered.groups = []string{"g2", "g1"}

	if !sameBasis(basis(base), basis(reordered)) {
		t.Fatal("the order of the groups changed the basis")
	}

	for name, change := range map[string]func(*input){
		"unit":       func(in *input) { in.unit = "app/live" },
		"unit ID":    func(in *input) { in.unitID = "unit-2" },
		"principal":  func(in *input) { in.principal = "p2" },
		"groups":     func(in *input) { in.groups = []string{"g1"} },
		"facts":      func(in *input) { in.facts = map[string]any{"a": "c"} },
		"revision":   func(in *input) { in.revision = "r2" },
		"engine":     func(in *input) { in.engine = "e2" },
		"breakGlass": func(in *input) { in.breakGlass = "bgp-a1b2c3d4e5f6g7h8i9j0" },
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

// TestRevisionOfCoversEachObject checks that each kind of object and the
// collection change the revision, and that the order of the objects does not.
func TestRevisionOfCoversEachObject(t *testing.T) {
	t.Parallel()

	revision := func(coll collection.Name, cfg Config) string {
		t.Helper()

		r, err := RevisionOf(coll, cfg)
		if err != nil {
			t.Fatal(err)
		}

		return r
	}

	var base Config

	empty := revision("prod", base)
	if empty == revision("dev", base) {
		t.Error("another collection did not change the revision")
	}

	seen := map[string]string{empty: "no object"}

	for name, add := range map[string]func(*Config){
		"gate":             func(c *Config) { c.Gates = make([]Gate, 1) },
		"access limit":     func(c *Config) { c.AccessLimits = make([]AccessLimit, 1) },
		"approval rule":    func(c *Config) { c.ApprovalRules = make([]ApprovalRule, 1) },
		"ownership rule":   func(c *Config) { c.OwnershipRules = make([]OwnershipRule, 1) },
		"path set":         func(c *Config) { c.PathSets = make([]PathSet, 1) },
		"approval default": func(c *Config) { c.ApprovalDefaults = make([]ApprovalDefault, 1) },
		"carry-over":       func(c *Config) { c.CarryOver = make([]CarryOverSetting, 1) },
	} {
		cfg := base
		add(&cfg)

		r := revision("prod", cfg)
		if other, ok := seen[r]; ok {
			t.Errorf("a new %s gives the revision of: %s", name, other)
		}

		seen[r] = name
	}

	if n := reflect.TypeFor[Config]().NumField(); n != len(seen)-1 {
		t.Errorf("Config has %d fields and this test covers %d", n, len(seen)-1)
	}

	two := base
	two.PathSets = make([]PathSet, 2)
	two.PathSets[0].ID, two.PathSets[1].ID = "a", "b"

	turned := base
	turned.PathSets = []PathSet{two.PathSets[1], two.PathSets[0]}

	if revision("prod", two) != revision("prod", turned) {
		t.Error("the order of the objects changed the revision")
	}
}
