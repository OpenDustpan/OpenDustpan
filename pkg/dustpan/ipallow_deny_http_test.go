package dustpan_test

import (
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// denyHTTPInstallationList and the namespace list of newIPAllowlistServerWith
// (198.51.100.0/24) overlap in 198.51.100.0/25. The rows of
// TestDenyAnyListDeniesOverHTTP send an address from each part.
const denyHTTPInstallationList = "203.0.113.0/24,198.51.100.0/25"

// TestDenyAnyListDeniesOverHTTP is the hostile test of the rule "deny when any
// opted-in list denies" at the HTTP handler. The installation list runs before
// the credential, and the namespace list runs after it, so each row sends the
// request through both. A refusal names the first scope that refuses, writes
// one denial entry that holds the scope and the address, and names no
// namespace in the body. It fails when either scope is dropped.
func TestDenyAnyListDeniesOverHTTP(t *testing.T) {
	t.Parallel()

	checkTokenAndInstallation(t)

	for _, tc := range []struct {
		name string
		addr string
		// scope is "installation" or "namespace" for a refusal, "" for an answer of 200.
		scope string
	}{
		{name: "in the installation list and outside the namespace list", addr: "203.0.113.7", scope: "namespace"},
		{name: "in the namespace list and outside the installation list", addr: "198.51.100.200", scope: "installation"},
		{name: "outside both lists gives the first refusing scope", addr: "192.0.2.9", scope: "installation"},
		{name: "inside both lists", addr: "198.51.100.7", scope: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			srv, st := newIPAllowlistServerWith(t, true)
			dustpan.SeedInstallationList(t, st, denyHTTPInstallationList)

			code, body := serveNamespaceRead(t, srv, tc.addr+":4000")
			if tc.scope == "" {
				if code != http.StatusOK {
					t.Fatalf("%s: status = %d, want 200; body %s", tc.addr, code, body)
				}

				requireNoDenial(t, st, tc.addr)

				return
			}

			if code != http.StatusForbidden || !strings.Contains(body, `"errorCode":"access.ip-not-allowed"`) {
				t.Fatalf("%s: answer = %d %s, want 403 with access.ip-not-allowed", tc.addr, code, body)
			}

			if strings.Contains(body, "acme") {
				t.Fatalf("%s: the body %s names the namespace", tc.addr, body)
			}

			requireOneDenial(t, st, tc.addr, tc.scope)
		})
	}
}

// denialEntries returns the denial entries of one scope of the store
// that hold the client address addr: the entries of the installation scope that
// the installation list wrote, or the denied entries of the namespace acme.
func denialEntries(t *testing.T, st *sqlite.Store, scope, addr string) []audit.Entry {
	t.Helper()

	name := namespace.Name("acme")
	if scope == "installation" {
		name = audit.ServerScope
	}

	list, err := st.List(t.Context(), name, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the entries of %s: %v", name, err)
	}

	var out []audit.Entry

	for i := range list.Entries {
		e := &list.Entries[i]
		if e.Outcome == audit.OutcomeDenied && e.SourceIP == addr {
			out = append(out, *e)
		}
	}

	return out
}

// requireOneDenial checks that the refusal wrote one denial entry in the scope
// that refused, with the address, and none in the other scope.
func requireOneDenial(t *testing.T, st *sqlite.Store, addr, scope string) {
	t.Helper()

	other := "installation"
	if scope == "installation" {
		other = "namespace"
	}

	got := denialEntries(t, st, scope, addr)
	if len(got) != 1 {
		t.Fatalf("%s: denial entries of the scope %s = %d, want 1", addr, scope, len(got))
	}

	if scope == "installation" && got[0].Object != "installation" {
		t.Fatalf("%s: the denial entry names %q, want the scope installation", addr, got[0].Object)
	}

	if more := denialEntries(t, st, other, addr); len(more) != 0 {
		t.Fatalf("%s: %d denial entries of the scope %s, want 0", addr, len(more), other)
	}
}

// requireNoDenial checks that an address inside both lists wrote no denial
// entry in any scope.
func requireNoDenial(t *testing.T, st *sqlite.Store, addr string) {
	t.Helper()

	for _, scope := range []string{"installation", "namespace"} {
		if got := denialEntries(t, st, scope, addr); len(got) != 0 {
			t.Fatalf("%s: %d denial entries of the scope %s, want 0", addr, len(got), scope)
		}
	}
}

func checkTokenAndInstallation(t *testing.T) {
	t.Helper()
	for _, tc := range []struct{ addr, scope string }{
		{"198.51.100.7", "token"},
		{"198.51.100.200", "installation"},
	} {
		t.Run("token and installation refuse at "+tc.scope, func(t *testing.T) {
			t.Parallel()
			r := tokenRoutes(t, seedSwitchOn)
			dustpan.SeedInstallationList(t, r.store, denyHTTPInstallationList)
			setTokenList(t, r, "198.51.100.128/25")
			checkTokenDenial(
				t,
				r,
				tokenRequest(t, r, tc.addr, "Bearer", "/api/dustpan/v1/me/tokens"),
				tc.addr,
				tc.scope,
			)
		})
	}
}
