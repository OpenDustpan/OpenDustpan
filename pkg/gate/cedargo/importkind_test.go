package cedargo_test

import (
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
)

// TestImportKindAtStateWrite sends gates at state.write that compare values
// with the text "import". The engine refuses each form that tests the operation
// kind for it, and no other gate.
func TestImportKindAtStateWrite(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, condition, unless string
		refused                 bool
	}{
		{"equal", `context.operation.kind == "import"`, "", true},
		{"equal with the sides changed", `"import" == context.operation.kind`, "", true},
		{"not equal", `context.operation.kind != "import"`, "", true},
		{"in the unless", "", `context.operation.kind == "import"`, true},
		{"in a set", `["apply", "import"].contains(context.operation.kind)`, "", true},
		{"set and any", `["import"].containsAny([context.operation.kind])`, "", true},
		{"set and all", `["import"].containsAll([context.operation.kind])`, "", true},
		{"in a longer condition", `context.source.kind == "cli" && !(context.operation.kind == "import")`, "", true},
		{"index form", `context["operation"]["kind"] == "import"`, "", true},
		{"branch of an if", `context.operation.kind == (if context.source.kind == "cli" then "import" else "apply")`, "", true},
		{"kind in a branch", `(if context.source.kind == "cli" then context.operation.kind else "x") == "import"`, "", true},
		{"kind in the other branch", `(if context.source.kind == "cli" then "x" else context.operation.kind) == "import"`, "", true},
		{"record", `{"k": context.operation.kind} == {"k": "import"}`, "", true},
		{"like", `context.operation.kind like "import"`, "", true},
		{"like with a wildcard", `context.operation.kind like "imp*"`, "", true},
		{"like of a branch", `(if context.source.kind == "cli" then context.operation.kind else "x") like "import"`, "", true},
		{"whole group", `context.operation == {"kind": "import"}`, "", true},
		{"member of a record", `{"k": context.operation.kind}.k == "import"`, "", true},
		{"member of a record, like", `{"k": context.operation.kind}.k like "import"`, "", true},
		{"text in the member of a record", `context.operation.kind == {"k": "import"}.k`, "", true},
		{"member of a branch", `(if context.source.kind == "cli" then context.operation else context.operation).kind == "import"`, "", true},
		{"group in a record", `{"c": context.operation}.c.kind == "import"`, "", true},
		{"context in a record", `{"c": context}.c.operation.kind == "import"`, "", true},
		{"branch in the member of a record", `{"k": if context.source.kind == "cli" then context.operation.kind else "a"}.k == "import"`, "", true},
		{"record in a record", `{"a": {"b": context.operation.kind}}.a.b == "import"`, "", true},

		{"other member of a record", `{"k": context.operation.kind, "s": context.source.kind}.s == "import"`, "", false},
		{"whole group of apply", `context.operation == {"kind": "apply"}`, "", false},
		{"other whole group", `context.source == {"commit": "", "kind": "import", "protected": false, "ref": "", "upstreamUnit": ""}`, "", false},
		{"apply", `context.operation.kind == "apply"`, "", false},
		{"state-import", `context.operation.kind == "state-import"`, "", false},
		{"like of both imports", `context.operation.kind like "*import"`, "", false},
		{"like of another kind", `context.operation.kind like "un*"`, "", false},
		{"other attribute", `context.source.kind == "import"`, "", false},
		{"other attribute like", `context.source.kind like "import"`, "", false},
		{"two comparisons", `(context.operation.kind == "apply") == (context.source.kind == "import")`, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			diags, err := newEngine(t).Check(t.Context(), gate.Schema{
				Version:  gate.SchemaVersion{Subject: string(gate.PointStateWrite), Major: 1, Minor: 0},
				PathSets: nil,
			}, []gate.Policy{
				{
					ID:        gate.PolicyID{Scope: gate.InstallationScope(), ID: "import-kind"},
					Version:   1,
					Kind:      gate.PolicyGate,
					Point:     gate.PointStateWrite,
					Condition: tc.condition,
					Unless:    tc.unless,
					Text:      "",
				},
			})
			if err != nil {
				t.Fatalf("Check() = %v", err)
			}

			if !tc.refused {
				if len(diags) != 0 {
					t.Fatalf("Check() = %v, want no diagnostic", diags)
				}

				return
			}

			if len(diags) != 1 || !strings.Contains(diags[0].Message, `has the kind "apply"`) {
				t.Fatalf("Check() = %v, want one diagnostic that names the kind apply", diags)
			}
		})
	}
}
