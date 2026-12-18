package dustpan

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"testing"
	"time"
)

// TestAllowlistDenialEntryEscapesTheUserAgent is the hostile test of the user
// agent in a denial entry. A client outside the list controls the header, so
// each hidden rune and each invalid byte must leave the entry as the escaped
// text, and the entry must stay valid. A clean value stays as it is. It fails
// when the entry takes the raw header.
func TestAllowlistDenialEntryEscapesTheUserAgent(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		agent string
		clean bool
	}{
		{"clean value", "tofu/1.9", true},
		{"CR", "tofu/1.9\rx", false},
		{"LF", "tofu/1.9\nx", false},
		{"CRLF", "tofu/1.9\r\nx-forged: 1", false},
		{"NUL", "tofu/1.9\x00x", false},
		{"ESC", "tofu/1.9\x1bx", false},
		{"DEL", "tofu/1.9\x7fx", false},
		{"line separator", "tofu/1.9 x", false},
		{"invalid UTF-8", "tofu/1.9\xff", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/dustpan/v1/namespaces", http.NoBody)
			r.Header.Set("User-Agent", tc.agent)

			now := func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }
			got := allowlistDenialEntry(
				now,
				r,
				allowDenial{TokenID: "", Scope: allowScopeInstallation, Address: netip.MustParseAddr("203.0.113.9")},
			)

			want := tc.agent
			if !tc.clean {
				want = "escaped-user-agent:" + strconv.QuoteToASCII(tc.agent)
			}

			checkDenialAgent(t, got.UserAgent, want)

			if err := got.Validate(); err != nil {
				t.Fatalf("Validate = %v, want nil", err)
			}
		})
	}
}

// checkDenialAgent checks the user agent of a denial entry: it is
// the wanted text, and it holds no control rune and no rune that is not
// ASCII.
func checkDenialAgent(t *testing.T, got, want string) {
	t.Helper()

	if got != want {
		t.Fatalf("user agent = %q, want %q", got, want)
	}

	for _, c := range got {
		if c < 0x20 || c > 0x7e {
			t.Fatalf("user agent %q holds the control or non-ASCII rune %U", got, c)
		}
	}
}
