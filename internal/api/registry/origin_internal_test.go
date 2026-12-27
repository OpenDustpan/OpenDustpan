package registry

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/session"
)

// errUnknown is an error that no class of this API knows.
var errUnknown = errors.New("unknown")

// TestCallerChannel checks the channel of the audit entries of a registry
// change: a request that a session signed in is the console whatever its
// header says, and a token request keeps the channel that it declares.
func TestCallerChannel(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		session bool
		header  string
		want    audit.Channel
	}{
		{"session without a header", true, "", audit.ChannelConsole},
		{"session that declares api", true, "api", audit.ChannelConsole},
		{"token without a header", false, "", audit.ChannelAPI},
		{"token that declares the console", false, "console", audit.ChannelConsole},
		{"token with an unknown channel", false, "nonsense", audit.ChannelAPI},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/x", http.NoBody)
			if tc.session {
				r = r.WithContext(
					sessionauth.WithSession(r.Context(), sessionauth.SignIn{
						At: time.Time{}, Provider: "",
						Fresh: sessionauth.FreshFact{MFAAt: time.Time{}, At: time.Time{}, Kind: session.FreshNone},
						Owner: session.Owner{
							ActiveAt: time.Time{}, DisabledAt: time.Time{}, ID: "", Subject: "", DisplayName: "",
							Kind: "", BreakGlass: false,
						},
					}),
				)
			}

			if tc.header != "" {
				r.Header.Set(channelHeader, tc.header)
			}

			var p identity.Principal

			if got := callerOf(r, p).By.Channel; got != tc.want {
				t.Fatalf("channel = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestEveryClassHasACode checks that each error that this API classifies
// answers with a code of the catalog, and that an error it does not know
// passes to the shared classes.
func TestEveryClassHasACode(t *testing.T) {
	t.Parallel()

	for _, rp := range registryProblems {
		p, ok := classifyRegistry(fmt.Errorf("wrapped: %w", rp.err))
		if !ok || !codeInCatalog(p.Code) || p.Status != rp.status {
			t.Errorf("%v: classified %t with status %d and code %q, want %d and a code of the catalog",
				rp.err, ok, p.Status, p.Code, rp.status)
		}
	}

	if _, ok := classifyRegistry(errUnknown); ok {
		t.Error("an unknown error was classified, want it passed to the shared classes")
	}
}

// codeInCatalog reports whether code is in the catalog.
func codeInCatalog(code string) bool {
	_, ok := errcode.Lookup(code)

	return ok
}
