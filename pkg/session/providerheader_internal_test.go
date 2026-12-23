package session

import "testing"

// TestEachLayerOfTheHeaderNameRefusesAFoldedLetter proves that the allowlist and
// the reserved names each refuse, without the other, a name whose character
// outside ASCII folds to a letter of another name.
func TestEachLayerOfTheHeaderNameRefusesAFoldedLetter(t *testing.T) {
	t.Parallel()

	for _, name := range []string{
		"X-Du\u017ftpan-Csrf", "X-Reque\u017ft-Id", "X-\u212aey", "X-Au\u017f", "Cf-Acce\u017f\u017f-Jwt-Assertion",
	} {
		if headerNamePattern.MatchString(name) {
			t.Errorf("the allowlist accepts %q", name)
		}

		if !reservedHeader(name) {
			t.Errorf("the reserved names do not hold %q", name)
		}
	}
}
