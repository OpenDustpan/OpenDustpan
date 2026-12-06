package server_test

import (
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// TestRedeemStoresTheEscapedUserAgentOnce proves that a redemption with a
// hostile User-Agent header gets the normal answer, and that the stored entry
// holds the escaped text one time, not an escape of an escape.
func TestRedeemStoresTheEscapedUserAgentOnce(t *testing.T) {
	t.Parallel()

	agents := map[string]string{
		"right-to-left override": "curl/8.0" + string(rune(0x202e)) + "0.8/lruc",
		"invalid UTF-8":          "curl/8.0\xff",
		"value with the prefix":  `escaped-user-agent:"curl/8.0"`,
	}

	for name, agent := range agents {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFAFixture(t)
			code := f.offer(t)

			who := asSession("alice").with(map[string]string{"User-Agent": agent})
			rec := f.send(t, http.MethodPost, faRedeemPath, faCodeBody(code), who)
			faWant(t, "redeem", rec, http.StatusOK, "")

			redeems := f.serverEntries(t, string(identity.ActionCallerRedeemFirstAdministrator))
			if len(redeems) != 1 {
				t.Fatalf("redeem entries = %d, want 1", len(redeems))
			}

			want := audit.UserAgentFromHeader(agent)
			if got := redeems[0].UserAgent; got != want || got == agent {
				t.Fatalf("user agent of the entry = %q, want the single escaped %q", got, want)
			}
		})
	}
}
