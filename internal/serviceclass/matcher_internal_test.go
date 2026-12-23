package serviceclass

import (
	"errors"
	"testing"
)

// TestStoredAccountHasNoFacts sends a stored account straight to each matcher
// that needs a sign-in. The answer is an error and never "no match", because
// the store keeps no claim, no group and no OU.
func TestStoredAccountHasNoFacts(t *testing.T) {
	t.Parallel()

	var p StoredPrincipal

	stored := p.account()

	for _, kind := range []MatcherKind{MatcherClaim, MatcherLDAPGroup, MatcherLDAPUnit} {
		m := Matcher{kind: kind, text: "x", values: nil}
		if matched, err := m.Matches(stored); !errors.Is(err, ErrAccountInvalid) || matched {
			t.Errorf("%s = %t, %v; want ErrAccountInvalid", kind, matched, err)
		}
	}
}
