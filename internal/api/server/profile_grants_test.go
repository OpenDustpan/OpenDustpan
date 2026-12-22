package server_test

import (
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// TestProfileGrantRoutes proves the grant routes of one profile and of one
// profile folder: a grant names the prf- ID or the folder, a path with a
// name or a bad folder answers 400, a profile that is not live answers 404,
// and a caller without namespace:manage-access gets 403 with a denied entry.
func TestProfileGrantRoutes(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)

	const (
		profiles = "/api/server/namespaces/acme/profiles/"
		folders  = "/api/server/namespaces/acme/profile-folders/"
		body     = `{"subject":"principal:prn-bob","role":"viewer"}`
	)

	var g grantDoc
	f.as(t, "alice", apiCall{http.MethodPost, profiles + testProfileID + "/grants", body, http.StatusCreated}, &g)

	if g.Object != "profile/acme/"+testProfileID {
		t.Fatalf("grant object = %q, want profile/acme/%s", g.Object, testProfileID)
	}

	f.as(t, "alice", apiCall{http.MethodPost, folders + "payments/grants", body, http.StatusCreated}, &g)

	if g.Object != "profile-folder/acme/payments" {
		t.Fatalf("grant object = %q, want profile-folder/acme/payments", g.Object)
	}

	for _, c := range []apiCall{
		{http.MethodPost, profiles + "payments%2Faws/grants", body, http.StatusBadRequest},
		{http.MethodPost, profiles + "aws/grants", body, http.StatusBadRequest},
		{http.MethodPost, profiles + "prf-/grants", body, http.StatusBadRequest},
		{http.MethodPost, profiles + "PRF-ROUTES/grants", body, http.StatusBadRequest},
		{http.MethodPost, profiles + "prf-r%E2%80%AEoutes/grants", body, http.StatusBadRequest},
		{http.MethodPost, folders + "prf-routes/grants", body, http.StatusBadRequest},
		{http.MethodPost, folders + "Payments/grants", body, http.StatusBadRequest},
		{http.MethodPost, folders + "pay%20ments/grants", body, http.StatusBadRequest},
		{http.MethodPost, folders + "pay%2Fments/grants", body, http.StatusBadRequest},
		{http.MethodPost, profiles + "prf-gone/grants", body, http.StatusNotFound},
		{http.MethodGet, profiles + "prf-gone/grants", "", http.StatusNotFound},
	} {
		f.as(t, "alice", c, nil)
	}

	f.as(t, "bob", apiCall{http.MethodPost, profiles + testProfileID + "/grants", body, http.StatusForbidden}, nil)
	f.as(t, "bob", apiCall{http.MethodPost, folders + "payments/grants", body, http.StatusForbidden}, nil)

	listing, err := f.store.List(t.Context(), "acme", audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}

	denied := map[string]bool{}

	for i := range listing.Entries {
		e := listing.Entries[i]
		if e.Subject == "bob" && e.Action == string(identity.ActionNamespaceManageAccess) &&
			e.Outcome == audit.OutcomeDenied {
			denied[e.Object] = true
		}
	}

	for _, want := range []string{"profile/acme/" + testProfileID, "profile-folder/acme/payments"} {
		if !denied[want] {
			t.Errorf("denied entries of bob name %v, want %s", denied, want)
		}
	}
}
