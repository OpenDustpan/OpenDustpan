package workspace

import (
	"errors"
	"testing"
)

// ownTestResource returns a resource with one instance for each index key.
func ownTestResource(keys ...string) map[string]any {
	instances := make([]any, 0, len(keys))
	for _, key := range keys {
		instances = append(instances, map[string]any{"index_key": key, "attributes": map[string]any{"id": key}})
	}

	return map[string]any{
		"mode": "managed", "type": "null_resource", "name": "a", "instances": instances,
	}
}

// TestOwnBaseShapes proves that a document whose instances cannot be read is
// refused, so that a damaged version never looks like a deleted instance.
func TestOwnBaseShapes(t *testing.T) {
	t.Parallel()

	const name = "null_resource.a"

	good := map[string]map[string]any{name: ownTestResource("x")}
	damaged := ownTestResource("x")
	damaged["instances"] = []any{"not an object"}
	bad := map[string]map[string]any{name: damaged}

	for test, docs := range map[string][2]map[string]map[string]any{
		"the base":        {bad, nil},
		"the own version": {good, bad},
		"only the own":    {nil, bad},
	} {
		if _, err := ownBase(docs[0], docs[1], nil); !errors.Is(err, errBadState) {
			t.Errorf("%s: ownBase = %v, want errBadState", test, err)
		}
	}
}

// TestOwnBaseTakesOnlyClaimedInstances proves that an instance or a resource of the
// own version that the claim does not hold is not in the base of the merge.
func TestOwnBaseTakesOnlyClaimedInstances(t *testing.T) {
	t.Parallel()

	own := map[string]map[string]any{"null_resource.a": ownTestResource("x", "y")}

	got, err := ownBase(nil, own, map[string]struct{}{`null_resource.a["x"]`: {}})
	if err != nil || len(instanceMap(got["null_resource.a"])) != 1 {
		t.Fatalf("ownBase = %v, %v, want the instance x only", got, err)
	}

	if got, err = ownBase(nil, own, nil); err != nil || len(got) != 0 {
		t.Fatalf("ownBase with no claimed instance = %v, %v, want no resource", got, err)
	}
}
