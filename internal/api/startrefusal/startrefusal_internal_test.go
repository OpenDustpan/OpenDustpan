package startrefusal

import (
	"fmt"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/profile"
)

// TestKeepDeniedIsOnlyForTheAuthority gives a denial of the caller together with
// one of the authority. The text of the authority names the attachment, so a
// caller with no right gets the standard answer.
func TestKeepDeniedIsOnlyForTheAuthority(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("opentofu", "acme", "net")
	if err != nil {
		t.Fatal(err)
	}

	authority := fmt.Errorf("profile attachment pat-1: %w", profile.ErrAttachmentAuthority)
	caller := &job.DeniedError{Action: identity.ActionUnitRunPlan, Object: unit, Err: nil}

	for name, row := range map[string]struct {
		err  error
		want bool
	}{
		"the authority":                {authority, true},
		"the caller and the authority": {fmt.Errorf("%w: %w", caller, authority), false},
		"the caller":                   {caller, false},
	} {
		if p, got := KeepDenied(row.err); got != row.want {
			t.Errorf("KeepDenied of %s = %+v, %t, want %t", name, p, got, row.want)
		}
	}
}
