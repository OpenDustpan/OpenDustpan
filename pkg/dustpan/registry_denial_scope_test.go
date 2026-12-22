package dustpan_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// TestRegistryDenialGoesToOneLog sends a refused read to each registry adapter
// of a server with the real grants. Alice has a role on one collection of acme,
// so the entry of the refusal is in the log of acme. Bob has no grant, so the
// entry is in the installation log. Neither refusal is in the other log.
func TestRegistryDenialGoesToOneLog(t *testing.T) {
	t.Parallel()

	paths := map[string]string{
		"registry API":      "/api/dustpan/v1/namespaces/acme/registry/keys",
		"registry protocol": "https://dustpan.example/v1/providers/acme/payments/versions",
	}

	callers := map[string]struct {
		token     string
		in, other namespace.Name
	}{
		"alice": {discoveryAliceToken, "acme", audit.ServerScope},
		"bob":   {discoveryBobToken, audit.ServerScope, "acme"},
	}

	for adapter, path := range paths {
		for subject, caller := range callers {
			t.Run(adapter+"/"+subject, func(t *testing.T) {
				t.Parallel()

				srv, st := discoveryServer(
					t,
					access.RoleViewer,
					func(st *sqlite.Store) dustpan.Option { return dustpan.WithRegistry(st.Registry(), st.RegistryKeys()) },
					func(st *sqlite.Store) dustpan.Option { return dustpan.WithIssuerStore(st.Issuer()) },
					func(st *sqlite.Store) dustpan.Option {
						return dustpan.WithIdempotencyStore(st.Idempotency(testWrapper(t)))
					},
				)

				req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody)
				req.Header.Set("Authorization", "Bearer "+caller.token)

				rec := httptest.NewRecorder()
				startedHandler(t, srv).ServeHTTP(rec, req)

				if rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
					t.Fatalf("read = %d %s, want a refusal", rec.Code, rec.Body)
				}

				in, other := registryDenials(t, st, caller.in, subject), registryDenials(t, st, caller.other, subject)
				if in != 1 || other != 0 {
					t.Fatalf("denied entries in %s = %d, in %s = %d, want 1 and 0", caller.in, in, caller.other, other)
				}
			})
		}
	}
}

// registryDenials counts the denied registry reads of subject in scope.
func registryDenials(t *testing.T, st *sqlite.Store, scope namespace.Name, subject string) int {
	t.Helper()

	page, err := st.List(t.Context(), scope, audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatalf("list audit of %s: %v", scope, err)
	}

	n := 0

	for i := range page.Entries {
		e := page.Entries[i]
		if e.Outcome == audit.OutcomeDenied && e.Action == "registry:read" && e.Subject == subject {
			n++
		}
	}

	return n
}
