package signinpath_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/signinpath"
)

// TestFacts gives each provider ID with a separator on both sides, so the ID of
// one provider never matches a part of another one.
func TestFacts(t *testing.T) {
	t.Parallel()

	var zero signinpath.Facts
	if got := signinpath.NewFacts(nil, nil); got != zero {
		t.Fatalf("facts of an empty configuration = %+v, want the zero value", got)
	}

	none := signinpath.ProvidersOf(nil)

	got := signinpath.NewFacts([]string{"okta", "corp"}, nil).SignIn(none, "")
	if got.Providers != "\ncorp\nokta\n" {
		t.Fatalf("facts = %+v", got)
	}
}
