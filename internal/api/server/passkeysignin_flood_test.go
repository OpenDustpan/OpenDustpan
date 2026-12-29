package server_test

import (
	"fmt"
	"net/http"
	"testing"
)

// floodAddresses is the count of source addresses of a flood of starts: more
// than any table of the sign-in ever held.
const floodAddresses = 10_100

// floodBegins sends count begins from the peer address remote and returns the
// answer of the last one.
func (e *passkeySignInEnv) floodBegins(t *testing.T, remote string, count int, header http.Header) int {
	t.Helper()

	e.remote = remote
	defer func() { e.remote = "" }()

	last := 0

	for range count {
		last = e.post(t, signInBeginTarget, "", header).Code
	}

	return last
}

// TestPasskeySignInFloodFromManyAddressesKeepsBreakGlass sends one start from
// each of many source addresses, with no account and no end of a ceremony. A
// break-glass account and a local user must still sign in from an address
// that sent nothing before: no state of the server fills up.
func TestPasskeySignInFloodFromManyAddressesKeepsBreakGlass(t *testing.T) {
	t.Parallel()

	e := newPasskeySignInEnv(t)

	for i := range floodAddresses {
		remote := fmt.Sprintf("10.%d.%d.%d:4000", i>>16, (i>>8)&0xff, i&0xff)
		if got := e.floodBegins(t, remote, 1, nil); got != http.StatusOK {
			t.Fatalf("start %d of the flood = %d, want 200", i+1, got)
		}
	}

	// One address that sends without end reaches no count of all addresses
	// either: only its own budget, which this environment never spends.
	if got := e.floodBegins(t, "198.51.100.7:4000", 200, nil); got != http.StatusOK {
		t.Fatalf("last start of one address = %d, want 200", got)
	}

	e.remote = "192.0.2.99:5000"

	signedIn(t, "break-glass sign-in after the flood", e.signIn(t, e.ana, breakGlassReasonText, nil, nil))
	signedIn(t, "local sign-in after the flood", e.signIn(t, e.lena, "", nil, nil))
}
