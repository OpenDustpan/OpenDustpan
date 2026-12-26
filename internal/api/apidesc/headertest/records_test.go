package headertest_test

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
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

// describedComponents holds the parameters that the operations share.
type describedComponents struct {
	Parameters map[string]describedParameter `json:"parameters"`
}

// description is the part of the API description that this test reads.
type description struct {
	Paths      map[string]map[string]map[string]json.RawMessage `json:"paths"`
	Components describedComponents                              `json:"components"`
}

// keyOf returns the ID of the operation op of doc, and whether the operation
// takes an Idempotency-Key.
func keyOf(t *testing.T, doc *description, op map[string]json.RawMessage) (string, bool) {
	t.Helper()

	var (
		id         string
		parameters []describedParameter
	)

	if err := json.Unmarshal(op["operationId"], &id); err != nil {
		t.Fatalf("read the ID of an operation: %v", err)
	}

	if raw, ok := op["parameters"]; ok {
		if err := json.Unmarshal(raw, &parameters); err != nil {
			t.Fatalf("read the parameters of %s: %v", id, err)
		}
	}

	return id, slices.ContainsFunc(parameters, func(p describedParameter) bool {
		shared := doc.Components.Parameters[strings.TrimPrefix(p.Ref, "#/components/parameters/")]

		return p.Name == "Idempotency-Key" || shared.Name == "Idempotency-Key"
	})
}

// keyedOperations returns the IDs of the operations of the API description that
// take an Idempotency-Key, in order.
func keyedOperations(t *testing.T) []string {
	t.Helper()

	var doc description
	if err := json.Unmarshal(apidesc.Document(), &doc); err != nil {
		t.Fatalf("read the API description: %v", err)
	}

	var ids []string

	for path, item := range doc.Paths {
		for method, op := range item {
			id, keyed := keyOf(t, &doc, op)
			if id == "" {
				t.Fatalf("%s %s has no ID", method, path)
			}

			if keyed {
				ids = append(ids, id)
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
			t.Errorf("%s takes an Idempotency-Key: read its answer for secrets and add it to KeptRecords", id)
		}
	}

	for _, id := range slices.Sorted(maps.Keys(records)) {
		if !slices.Contains(described, id) {
			t.Errorf("KeptRecords holds %s, which is no operation with an Idempotency-Key", id)
		}
	}
}
