package headertest_test

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/api/apidesc/headertest"
)

// describedParameter is a parameter of the API description, or a reference to
// one.
type describedParameter struct {
	Ref  string `json:"$ref"`
	Name string `json:"name"`
}

// keyedOperations returns the IDs of the operations of the API description that
// take an Idempotency-Key, in order.
func keyedOperations(t *testing.T) []string {
	t.Helper()

	var doc struct {
		Paths      map[string]map[string]json.RawMessage `json:"paths"`
		Components struct {
			Parameters map[string]describedParameter `json:"parameters"`
		} `json:"components"`
	}
	if err := json.Unmarshal(apidesc.Document(), &doc); err != nil {
		t.Fatalf("read the API description: %v", err)
	}

	refs := map[string]string{}
	for name, p := range doc.Components.Parameters {
		refs["#/components/parameters/"+name] = p.Name
	}

	var ids []string

	for path, item := range doc.Paths {
		for method, raw := range item {
			if method == "parameters" {
				t.Fatalf("%s has shared parameters, and this test does not read them", path)
			}

			var op struct {
				ID         string               `json:"operationId"`
				Parameters []describedParameter `json:"parameters"`
			}
			if err := json.Unmarshal(raw, &op); err != nil {
				t.Fatalf("read %s %s: %v", method, path, err)
			}

			if slices.ContainsFunc(op.Parameters, func(p describedParameter) bool {
				return p.Name == "Idempotency-Key" || refs[p.Ref] == "Idempotency-Key"
			}) {
				ids = append(ids, op.ID)
			}
		}
	}

	slices.Sort(ids)

	return ids
}

// TestKeptRecordsNamesEachKeyedOperation proves that KeptRecords holds each
// operation that takes an Idempotency-Key, and no other. A new operation fails
// here until its author says what its replay record keeps.
func TestKeptRecordsNamesEachKeyedOperation(t *testing.T) {
	t.Parallel()

	described := keyedOperations(t)
	if len(described) == 0 {
		t.Fatal("the API description has no operation with an Idempotency-Key")
	}

	records := headertest.KeptRecords()

	for _, id := range described {
		if _, ok := records[id]; !ok {
			t.Errorf("%s takes an Idempotency-Key and is not in KeptRecords: read its answer for secrets, then add it", id)
		}
	}

	for _, id := range slices.Sorted(maps.Keys(records)) {
		if !slices.Contains(described, id) {
			t.Errorf("KeptRecords holds %s, which is no operation with an Idempotency-Key", id)
		}
	}
}
