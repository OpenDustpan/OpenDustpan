package pulumijournal_test

import (
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// form is one form of a journal entry that no recorded case holds. A CLI can
// send it, so the replay must apply it.
type form struct {
	name    string
	entries []string
	// resources and pending are the wanted lists. Each case also keeps the
	// pending create of the base, after the operations of pending.
	resources []string
	pending   []string
}

// entry returns a journal entry of kind for the operation op, with the more
// members of rest. An entry must name removeOld and removeNew, also with null.
func entry(seq, kind, op int, rest string) string {
	if rest != "" {
		rest = "," + rest
	}

	for _, member := range []string{"removeOld", "removeNew"} {
		if !strings.Contains(rest, member) {
			rest += `,"` + member + `":null`
		}
	}

	return `{"version":1,"kind":` + strconv.Itoa(kind) + `,"sequenceID":` + strconv.Itoa(seq) +
		`,"operationID":` + strconv.Itoa(op) + rest + `}`
}

// marked returns the resource state of urn with one more member.
func marked(urn, member string) string {
	return `{"urn":"` + urn + `","custom":true,"type":"t:mod:T","id":"x",` + member + `}`
}

// operation returns an operation of the type kind on the resource urn.
func operation(urn, kind string) string {
	return `{"resource":` + resourceJSON(urn) + `,"type":"` + kind + `"}`
}

// forms returns the cases. Each one starts from the resource urn:a and from
// urn:b, which depends on urn:a and on a resource that is gone.
func forms() []form {
	stateA, stateC, stateD := resourceJSON("urn:a"), resourceJSON("urn:c"), resourceJSON("urn:d")
	stateB := marked("urn:b", `"dependencies":["urn:a","urn:gone"]`)
	changedA := marked("urn:a", `"outputs":{"value":"changed"}`)
	changedC := marked("urn:c", `"outputs":{"value":"changed"}`)
	made := entry(1, 1, 1, `"state":`+stateC)

	return []form{
		{
			name:      "a success marks a new resource for a delete",
			entries:   []string{made, entry(2, 1, 2, `"state":`+stateD+`,"deleteNew":1`)},
			resources: []string{marked("urn:c", `"delete":true`), stateD, stateA, stateB},
			pending:   nil,
		},
		{
			name:      "a success marks a new resource for a replacement",
			entries:   []string{made, entry(2, 1, 2, `"state":`+stateD+`,"pendingReplacementNew":1`)},
			resources: []string{marked("urn:c", `"pendingReplacement":true`), stateD, stateA, stateB},
			pending:   nil,
		},
		{
			name:      "a success removes a new resource",
			entries:   []string{made, entry(2, 1, 2, `"removeNew":1`)},
			resources: []string{stateA, stateB},
			pending:   nil,
		},
		{
			name:      "the outputs of a base resource",
			entries:   []string{entry(1, 4, 1, `"removeOld":0,"state":`+changedA)},
			resources: []string{changedA, stateB},
			pending:   nil,
		},
		{
			name:      "a refresh removes a new resource",
			entries:   []string{made, entry(2, 3, 2, `"removeNew":1`)},
			resources: []string{stateA, marked("urn:b", `"dependencies":["urn:a"]`)},
			pending:   nil,
		},
		{
			name:      "a refresh replaces a new resource",
			entries:   []string{made, entry(2, 3, 2, `"removeNew":1,"state":`+changedC)},
			resources: []string{changedC, stateA, marked("urn:b", `"dependencies":["urn:a"]`)},
			pending:   nil,
		},
		{
			name: "a refresh ends its operation",
			entries: []string{
				entry(1, 0, 1, `"operation":`+operation("urn:a", "reading")),
				entry(2, 3, 1, `"removeOld":0,"state":`+changedA),
			},
			resources: []string{changedA, marked("urn:b", `"dependencies":["urn:a"]`)},
			pending:   nil,
		},
		{
			name:      "a success of a refresh rebuilds the links",
			entries:   []string{entry(1, 1, 1, `"isRefresh":true,"state":`+stateC)},
			resources: []string{stateC, stateA, marked("urn:b", `"dependencies":["urn:a"]`)},
			pending:   nil,
		},
		{
			name:      "a new base holds an open operation one time",
			entries:   []string{entry(1, 0, 1, `"operation":`+operation("urn:c", "creating")), entry(2, 7, 2, "")},
			resources: []string{stateA, stateB},
			pending:   []string{operation("urn:c", "creating")},
		},
		{
			name: "a new base keeps that the update has a refresh",
			entries: []string{
				entry(1, 3, 1, `"removeOld":0,"state":`+changedA),
				entry(2, 7, 2, ""),
				entry(3, 1, 3, `"removeOld":0`),
			},
			resources: []string{resourceJSON("urn:b")},
			pending:   nil,
		},
		{
			name: "the open operations are in the order of their IDs",
			entries: []string{
				entry(1, 0, 2, `"operation":`+operation("urn:d", "updating")),
				entry(2, 0, 1, `"operation":`+operation("urn:c", "creating")),
			},
			resources: []string{stateA, stateB},
			pending:   []string{operation("urn:c", "creating"), operation("urn:d", "updating")},
		},
	}
}

// TestReplayFormsWithNoRecordedCase checks the resources and the pending
// operations of each form. The wanted lists follow the replayer of the Pulumi
// CLI. That replayer gives the open operations in no fixed order.
func TestReplayFormsWithNoRecordedCase(t *testing.T) {
	t.Parallel()

	open := operation("urn:open", "creating")
	base := strings.TrimSuffix(baseJSON(
		resourceJSON("urn:a"), marked("urn:b", `"dependencies":["urn:a","urn:gone"]`),
	), "}") + `,"pending_operations":[` + open + `]}`

	for _, tc := range forms() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := replay(base, batch(tc.entries...))
			if err != nil {
				t.Fatal(err)
			}

			checkList(t, got, "resources", tc.resources)
			checkList(t, got, "pending_operations", append(slices.Clone(tc.pending), open))
		})
	}
}

// TestReplayMovesTheBaseInAStateMigration checks that a change of a base
// resource stays with that resource when a later state migration puts a new
// resource before it, and that the migration keeps the secrets provider.
func TestReplayMovesTheBaseInAStateMigration(t *testing.T) {
	t.Parallel()

	const secrets = `{"type":"service","state":{"project":"corpus"}}`

	stateB := resourceJSON("urn:b")
	changedA := marked("urn:a", `"outputs":{"value":"changed"}`)
	base := strings.TrimSuffix(baseJSON(resourceJSON("urn:a"), stateB), "}") + `,"secrets_providers":` + secrets + `}`
	migration := migrationEntry(2, `[{"stateIndex":0},{"baseIndex":0},{"baseIndex":1}]`, `[`+migrationInserted+`]`)

	for _, tc := range []struct {
		name      string
		before    string
		resources []string
	}{
		{
			name:      "a resource that is removed",
			before:    entry(1, 1, 1, `"removeOld":0`),
			resources: []string{migrationInserted, stateB},
		},
		{
			name:      "a resource that has new outputs",
			before:    entry(1, 4, 1, `"removeOld":0,"state":`+changedA),
			resources: []string{migrationInserted, changedA, stateB},
		},
		{
			name:      "a resource that is marked for a delete",
			before:    entry(1, 1, 1, `"deleteOld":0`),
			resources: []string{migrationInserted, marked("urn:a", `"delete":true`), stateB},
		},
		{
			name:      "a resource that is marked for a replacement",
			before:    entry(1, 1, 1, `"pendingReplacementOld":0`),
			resources: []string{migrationInserted, marked("urn:a", `"pendingReplacement":true`), stateB},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := replay(base, batch(tc.before, migration))
			if err != nil {
				t.Fatal(err)
			}

			checkList(t, got, "resources", tc.resources)

			if !strings.Contains(got, `"secrets_providers":`+secrets) {
				t.Errorf("the migration lost the secrets provider: %s", got)
			}
		})
	}
}

// checkList compares the list member of the deployment in document with want.
func checkList(t *testing.T, document, member string, want []string) {
	t.Helper()

	doc, isObject := decodeAny(t, document).(map[string]any)
	if !isObject {
		t.Fatalf("the document is not an object: %s", document)
	}

	deployment, isObject := doc["deployment"].(map[string]any)
	if !isObject {
		t.Fatalf("the document has no deployment: %s", document)
	}

	got, isList := deployment[member].([]any)
	if !isList && deployment[member] != nil {
		t.Fatalf("%s is not a list: %s", member, document)
	}

	if len(got) != len(want) {
		t.Fatalf("%s has %d entries, want %d: %s", member, len(got), len(want), document)
	}

	for i := range want {
		if !reflect.DeepEqual(got[i], decodeAny(t, want[i])) {
			t.Errorf("%s %d is %v, want %s", member, i, got[i], want[i])
		}
	}
}
