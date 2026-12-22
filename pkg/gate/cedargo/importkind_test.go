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
