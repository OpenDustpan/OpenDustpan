package backup

import (
	"errors"
	"strings"
	"testing"
)

// TestCheckPortableValueRefusesAHostileMakerID sends the maker ID of an
// access token row straight to the restore check, as if the codec and the
// service did not check it. It refuses a value that is not empty and is not a
// principal ID, and a value that is not text.
func TestCheckPortableValueRefusesAHostileMakerID(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		value   any
		refused bool
	}{
		{"empty", "", false},
		{"a principal ID", "prn-abc123", false},
		{"a subject", "alice@example.com", true},
		{"the prefix alone", "prn-", true},
		{"a path", "prn-../x", true},
		{"a line break", "prn-a\nb", true},
		{"too long", "prn-" + strings.Repeat("a", 80), true},
		{"not text", 7, true},
		{"nil", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := checkPortableValue(TableAccessTokens, "maker_id", tc.value)

			if got := err != nil; got != tc.refused {
				t.Fatalf("maker ID %v: err = %v, want refused = %v", tc.value, err, tc.refused)
			}

			if tc.refused && !errors.Is(err, ErrCorrupt) {
				t.Fatalf("maker ID %v: err = %v, want ErrCorrupt", tc.value, err)
			}
		})
	}
}

func TestPortableTokenList(t *testing.T) {
	t.Parallel()
	for _, v := range []any{1, "invalid", strings.Repeat("192.0.2.1,", 410) + "192.0.2.1"} {
		if err := checkPortableValue(TableAccessTokens, "ip_allowlist", v); !errors.Is(err, ErrCorrupt) {
			t.Fatal("restore accepted an invalid token list")
		}
	}
}
