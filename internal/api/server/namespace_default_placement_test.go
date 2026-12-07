package server_test

// The defaultPlacement field of the namespace create request. A missing
// field, null and true keep the default placement. false opts out. A value
// that is not a boolean refuses the request and makes nothing.

import (
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

func TestNamespaceCreateDefaultPlacementField(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		body        string
		status      int
		wantDefault bool
	}{
		{name: "field missing", body: `{"name":"fresh"}`, status: http.StatusCreated, wantDefault: true},
		{
			name: "field null", body: `{"name":"fresh","defaultPlacement":null}`,
			status: http.StatusCreated, wantDefault: true,
		},
		{
			name:        "field true",
			body:        `{"name":"fresh","defaultPlacement":true}`,
			status:      http.StatusCreated,
			wantDefault: true,
		},
		{
			name:        "field false",
			body:        `{"name":"fresh","defaultPlacement":false}`,
			status:      http.StatusCreated,
			wantDefault: false,
		},
		{
			name:        "field is a string",
			body:        `{"name":"fresh","defaultPlacement":"false"}`,
			status:      http.StatusBadRequest,
			wantDefault: false,
		},
		{
			name:        "field is a number",
			body:        `{"name":"fresh","defaultPlacement":0}`,
			status:      http.StatusBadRequest,
			wantDefault: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newAccessFixture(t)
			f.seed(t, "site", access.RoleSiteAdministrator, identity.ServerObject())
			f.as(t, "site", apiCall{http.MethodPost, "/api/server/namespaces", tc.body, tc.status}, nil)

			if tc.wantDefault {
				wantDefaultCounts(t, f, 1, 2)
				wantDefaultEntriesCarryReason(t, f, "fresh", 3)

				return
			}

			wantDefaultCounts(t, f, 0, 0)
		})
	}
}

// wantDefaultEntriesCarryReason checks that the namespace holds want entries
// of the default (the collection and each rule) and that each one gives the
// reason of the default.
func wantDefaultEntriesCarryReason(t *testing.T, f accessFixture, ns namespace.Name, want int) {
	t.Helper()

	listing, err := f.store.List(t.Context(), ns, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list audit of %q: %v", ns, err)
	}

	got := 0

	for i := range listing.Entries {
		if listing.Entries[i].Reason == access.NamespaceDefaultReason {
			got++
		}
	}

	if got != want {
		t.Fatalf("entries with the reason of the default = %d, want %d", got, want)
	}
}

// wantDefaultCounts checks that the namespace fresh holds wantCols collections
// and wantRules placement rules. The default holds one collection and two
// rules, and no default holds none.
func wantDefaultCounts(t *testing.T, f accessFixture, wantCols, wantRules int) {
	t.Helper()

	cols, err := f.store.ListCollections(t.Context(), "fresh")
	if err != nil {
		t.Fatalf("list collections: %v", err)
	}

	rules, err := f.store.ListPlacementRules(t.Context(), "fresh")
	if err != nil {
		t.Fatalf("list placement rules: %v", err)
	}

	if len(cols) != wantCols || len(rules) != wantRules {
		t.Fatalf("collections = %d, rules = %d, want %d and %d", len(cols), len(rules), wantCols, wantRules)
	}
}
