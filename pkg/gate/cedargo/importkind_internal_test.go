package cedargo

import (
	"errors"
	"testing"

	xast "github.com/cedar-policy/cedar-go/x/exp/ast"
)

// TestCheckImportKindSeesAnotherNameForContext calls the function on its own, so that it
// does not rely on another check that refuses such a gate.
func TestCheckImportKindSeesAnotherNameForContext(t *testing.T) {
	t.Parallel()

	for text, refused := range map[string]bool{"import": true, "apply": false} {
		body, err := clauseBody(whenTemplate, `{"c": context}.c.operation.kind == "`+text+`"`, xast.ConditionWhen)
		if err != nil {
			t.Fatal(err)
		}

		for _, p := range []*xast.Policy{xast.Permit().When(body), xast.Permit().Unless(body)} {
			if got := checkImportKind(p); errors.Is(got, errPolicy) != refused {
				t.Errorf("checkImportKind(%s) = %v, want a refusal: %v", text, got, refused)
			}
		}
	}
}
