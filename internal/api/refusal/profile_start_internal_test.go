package refusal

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/profile"
)

// TestEachRefusalHasAnEntry proves that each answer of this package has an audit
// entry too. Only an expression that did not finish has none: the server failed.
func TestEachRefusalHasAnEntry(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("opentofu", "acme", "net")
	if err != nil {
		t.Fatal(err)
	}

	for _, r := range profileRefusals() {
		_, got := Start(r.err, identity.ActionUnitRunPlan, unit, "")
		if want := !errors.Is(r.err, profile.ErrUnfinished); got != want {
			t.Errorf("an entry for %v = %t, want %t", r.err, got, want)
		}
	}
}

func TestProfileStartUnfinishedImport(t *testing.T) {
	t.Parallel()

	err := fmt.Errorf("%w: %w", profile.ErrReference, profile.ErrUnfinished)
	status, code, ok := ProfileStart(err)
	if !ok || status != http.StatusServiceUnavailable || code != errcode.ProfileUnfinished {
		t.Fatalf("unfinished import = %d, %s, %t, want retryable profile.unfinished", status, code, ok)
	}
}
