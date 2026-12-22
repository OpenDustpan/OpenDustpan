package cedargo

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/cedar-policy/cedar-go/types"
	"github.com/cedar-policy/cedar-go/x/exp/schema"
	"github.com/cedar-policy/cedar-go/x/exp/schema/resolved"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/gate/gatetest"
)

// groupRule names the rule that depends on the schemas: the group check of a
// gate or a limit finds each group in the text of the policy, because a
// policy can name a group only with a group literal.
const groupRule = "the group check of a gate or a limit (GateGroupDirections, LimitGroupDirections) " +
	"finds a group only as a group literal in the policy text. A schema attribute that " +
	"reaches a group lets a policy name a group that the check does not see"

// resolvedSchema parses and resolves the Cedar schema text.
func resolvedSchema(t *testing.T, text string) *resolved.Schema {
	t.Helper()

	var parsed schema.Schema

	if err := parsed.UnmarshalCedar([]byte(text)); err != nil {
		t.Fatalf("parse schema: %v\n%s", err, text)
	}

	r, err := parsed.Resolve()
	if err != nil {
		t.Fatalf("resolve schema: %v\n%s", err, text)
	}

	return r
}

// groupReaches returns one finding for each place in s where a policy can
// reach a group through an attribute: an attribute or a tag of an entity
// type, or a field of the context of an action, whose type is a group, a set
// of groups, or an entity type with a group among its ancestors. A context
// field of any entity type is a finding too: no context field is an entity.
func groupReaches(s *resolved.Schema) []string {
	var found []string

	reaches := func(et types.EntityType) bool { return reachesGroup(s, et, map[types.EntityType]bool{}) }
	anyEntity := func(types.EntityType) bool { return true }

	for _, name := range slices.Sorted(mapKeys(s.Entities)) {
		e := s.Entities[name]
		for _, f := range typeReaches(e.Shape, reaches) {
			found = append(found, fmt.Sprintf("entity %s attribute %s", name, f))
		}

		if e.Tags != nil {
			for _, f := range typeReaches(e.Tags, reaches) {
				found = append(found, fmt.Sprintf("entity %s tags%s", name, f))
			}
		}
	}

	for _, uid := range slices.SortedFunc(mapKeys(s.Actions), func(a, b types.EntityUID) int {
		return strings.Compare(a.String(), b.String())
	}) {
		a := s.Actions[uid]
		if a.AppliesTo == nil {
			continue
		}

		for _, f := range typeReaches(a.AppliesTo.Context, anyEntity) {
			found = append(found, fmt.Sprintf("action %s context %s", uid, f))
		}
	}

	return found
}

// typeReaches walks t and returns the path of each entity type for which hit
// is true.
func typeReaches(t resolved.IsType, hit func(types.EntityType) bool) []string {
	switch v := t.(type) {
	case resolved.EntityType:
		if hit(types.EntityType(v)) {
			return []string{": " + string(v)}
		}

		return nil
	case resolved.SetType:
		var out []string
		for _, f := range typeReaches(v.Element, hit) {
			out = append(out, "[set]"+f)
		}

		return out
	case resolved.RecordType:
		var out []string

		for _, k := range slices.Sorted(mapKeys(v)) {
			for _, f := range typeReaches(v[k].Type, hit) {
				out = append(out, "."+string(k)+f)
			}
		}

		return out
	default:
		return nil
	}
}

// reachesGroup reports whether et is the group type or has the group type
// among its ancestors.
func reachesGroup(s *resolved.Schema, et types.EntityType, seen map[types.EntityType]bool) bool {
	if et == typeGroup {
		return true
	}

	if seen[et] {
		return false
	}

	seen[et] = true

	for _, p := range s.Entities[et].ParentTypes {
		if reachesGroup(s, p, seen) {
			return true
		}
	}

	return false
}

func mapKeys[K comparable, V any](m map[K]V) func(func(K) bool) {
	return func(yield func(K) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// TestNoSchemaReachesAGroupThroughAnAttribute loads each schema of the engine
// and fails when an attribute can reach a group.
func TestNoSchemaReachesAGroupThroughAnAttribute(t *testing.T) {
	t.Parallel()

	points := gate.DecisionPoints()
	versions := make([]gate.SchemaVersion, 0, 1+len(points))
	versions = append(versions, gate.SchemaVersion{
		Subject: gate.SchemaAccess, Major: knownMajor, Minor: knownMinorOf(gate.SchemaAccess),
	})

	for _, p := range points {
		versions = append(versions, gate.SchemaVersion{
			Subject: string(p), Major: knownMajor, Minor: knownMinorOf(string(p)),
		})
	}

	pathSets := []gate.ID{"set-a", "set-b"}

	for _, v := range versions {
		t.Run(v.String(), func(t *testing.T) {
			t.Parallel()

			src, err := schemaText(v, pathSets, gatetest.EngineAccessActions())
			if err != nil {
				t.Fatalf("schemaText(%s): %v", v, err)
			}

			if found := groupReaches(resolvedSchema(t, src.text)); len(found) > 0 {
				t.Errorf("schema %s: an attribute reaches a group: %s.\nRule: %s",
					v, strings.Join(found, "; "), groupRule)
			}
		})
	}
}

// TestGroupReachesFindsEachShape checks the walk of the test above with
// hostile schemas: each one hides a group behind an attribute. Without this
// test, a walk that finds nothing would pass the test above for every
// schema.
func TestGroupReachesFindsEachShape(t *testing.T) {
	t.Parallel()

	head := "namespace OpenDustpan {\nentity Group;\nentity Principal in [Group];\nentity Unit"
	action := "\naction \"a\" appliesTo { principal: Principal, resource: Unit, context: "

	cases := []struct {
		name string
		text string
		want int
	}{
		{"clean", head + ";" + action + `{"kind": String}` + " };\n}\n", 0},
		{"entity attribute of type Group", head + ` = {"owner": Group};` + action + "{} };\n}\n", 1},
		{"entity attribute of type Set<Group>", head + ` = {"owners": Set<Group>};` + action + "{} };\n}\n", 1},
		{"entity attribute of a type with a Group parent", head + ` = {"who": Principal};` + action + "{} };\n}\n", 1},
		{"entity attribute in a nested record", head + ` = {"r": {"g": Group}};` + action + "{} };\n}\n", 1},
		{"entity tags of type Group", head + " tags Group;" + action + "{} };\n}\n", 1},
		{"context field of type Group", head + ";" + action + `{"g": Group}` + " };\n}\n", 1},
		{"context field of type Set<Group>", head + ";" + action + `{"g": Set<Group>}` + " };\n}\n", 1},
		{"context field of an entity type with no group", head + ";" + action + `{"u": Unit}` + " };\n}\n", 1},
		{"context field in a nested record", head + ";" + action + `{"r": {"p": Principal}}` + " };\n}\n", 1},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			if got := groupReaches(resolvedSchema(t, c.text)); len(got) != c.want {
				t.Errorf("groupReaches = %q, want %d findings", got, c.want)
			}
		})
	}
}
