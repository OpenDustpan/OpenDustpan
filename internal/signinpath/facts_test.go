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
	if got := signinpath.NewFacts(nil, nil); got != zero || got.ConfiguredProviders() != "" {
		t.Fatalf("facts of an empty configuration = %+v, want the zero value", got)
	}

	got := signinpath.NewFacts([]string{"okta", "corp"}, new("false"))
	if got.ConfiguredProviders() != "\ncorp\nokta\n" || got.StaticPasswordSignIn() != "false" {
		t.Fatalf("facts = %+v", got)
	}
}
