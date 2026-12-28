package cedargo

import (
	"testing"

	xast "github.com/cedar-policy/cedar-go/x/exp/ast"
)

// TestIndependentOfStateNeedsNoOtherCheck calls the function with policies that Check
// refuses before it. Each reads the state under another name.
func TestIndependentOfStateNeedsNoOtherCheck(t *testing.T) {
	t.Parallel()

	for clause, want := range map[string]bool{
		"context == context": false,
		"(if true then context else context).state.resources == 0": false,
		"{c: context}.c.state.resources == 0":                      false,
		"context.state == context.state":                           false,
		"context.state.available":                                  true,
		`context.operation.kind == "unlock"`:                       true,
	} {
		body, err := clauseBody(whenTemplate, clause, xast.ConditionWhen)
		if err != nil {
			t.Fatal(err)
		}

		if got := independentOfState(xast.Permit().When(body)); got != want {
			t.Errorf("independentOfState(%s) = %v, want %v", clause, got, want)
		}

		if got := independentOfState(xast.Permit().Unless(body)); got != want {
			t.Errorf("independentOfState(unless %s) = %v, want %v", clause, got, want)
		}
	}
}
