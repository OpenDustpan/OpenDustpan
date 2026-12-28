package protocol

import "testing"

// TestSupportedRangePattern sends hostile values to the pattern alone, as if
// the comparison of the two releases did not refuse them.
func TestSupportedRangePattern(t *testing.T) {
	t.Parallel()

	if !supportedRange.MatchString("1.6.x to 1.8.x") {
		t.Error("the pattern refuses a valid range")
	}

	for _, s := range []string{
		"1.6\x1bx to 1.8.x", "1.6.x to 1.8\x1bx", "1\x1b6.x to 1.8.x", "1.6.x to 1\x1b8.x",
		"01.6.x to 1.8.x", "1.06.x to 1.8.x", "1.6.x to 01.8.x", "1.6.x to 1.08.x",
		"\u0666.6.x to 1.8.x", "1.\u0666.x to 1.8.x", "1.6.x to \u0666.8.x", "1.6.x to 1.\u0666.x",
		"1.6.X to 1.8.x", "1.6.x TO 1.8.x", "1.6.x to 1.8.X",
	} {
		if supportedRange.MatchString(s) {
			t.Errorf("the pattern accepts %q", s)
		}
	}
}
