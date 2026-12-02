package server_test

import (
	"net/http"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// TestAgentRefusalsOfThePrincipalRoutesWriteFailureEntries proves that each
// refusal that keeps Dusty special on the principal routes writes one
// failure entry: the create of the subject dusty, the create of the kind
// agent, and the add of the agent to a group. The services return the
// refusal and the route writes its entry.
func TestAgentRefusalsOfThePrincipalRoutesWriteFailureEntries(t *testing.T) {
	t.Parallel()

	svc, st := newTestPrincipalStore(t)
	h := newAuditedPrincipalHandler(t, svc, st)

	seedAgentRecord(t, st)

	dusty, err := st.GetPrincipalBySubject(t.Context(), principal.AgentSubject)
	if err != nil {
		t.Fatalf("read the agent record: %v", err)
	}

	var group groupDoc
	mustCall(t, h, apiCall{http.MethodPost, "/api/server/groups", `{"name":"ops"}`, http.StatusCreated}, &group)

	refused := []apiCall{
		{http.MethodPost, "/api/server/principals", `{"subject":"dusty","kind":"person"}`, http.StatusBadRequest},
		{http.MethodPost, "/api/server/principals", `{"subject":"new-agent","kind":"agent"}`, http.StatusBadRequest},
		{
			http.MethodPost, "/api/server/groups/" + group.ID + "/members",
			`{"principalID":"` + dusty.ID + `"}`, http.StatusBadRequest,
		},
	}
	for _, c := range refused {
		mustCall(t, h, c, nil)
	}

	listing, err := st.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.DefaultPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list server entries: %v", err)
	}

	failures := slices.DeleteFunc(slices.Clone(listing.Entries), func(e audit.Entry) bool {
		return e.Outcome != audit.OutcomeFailure
	})

	// Newest first.
	want := []struct{ action, object string }{
		{string(identity.ActionServerManageGroups), "group:" + group.ID + "#member:" + dusty.ID},
		{string(identity.ActionServerManagePrincipals), "principals"},
		{string(identity.ActionServerManagePrincipals), "principals"},
	}

	if len(failures) != len(want) {
		t.Fatalf("failure entries = %d, want %d, one for each refusal: %+v", len(failures), len(want), failures)
	}

	for i, w := range want {
		e := failures[i]
		if e.Action != w.action || e.Object != w.object || e.Subject != "tester" || e.Kind != audit.KindChange {
			t.Fatalf("failure entry %d = %+v, want %s on %s by tester", i, e, w.action, w.object)
		}
	}
}

// TestProtectedRoleGrantToTheAgentWritesAFailureEntry proves that the grant
// route writes one failure entry when the access service refuses a role
// with a sensitive action for the agent, and stores no grant.
func TestProtectedRoleGrantToTheAgentWritesAFailureEntry(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)
	seedAgentRecord(t, f.store)

	dusty, err := f.store.GetPrincipalBySubject(t.Context(), principal.AgentSubject)
	if err != nil {
		t.Fatalf("read the agent record: %v", err)
	}

	// ann holds account-administrator on the installation, so only the
	// refusal of a protected role for an agent stops this grant.
	f.as(t, "ann", apiCall{
		http.MethodPost, "/api/server/grants",
		`{"subject":"principal:` + dusty.ID + `","role":"account-administrator"}`, http.StatusBadRequest,
	}, nil)

	listing, err := f.store.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.DefaultPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list server entries: %v", err)
	}

	if len(listing.Entries) == 0 {
		t.Fatal("server entries = 0, want the failure entry of the refused grant")
	}

	e := listing.Entries[0]
	wantObject := "grants " + identity.ServerObject().String() + " principal:" + dusty.ID + " account-administrator"

	if e.Outcome != audit.OutcomeFailure || e.Object != wantObject || e.Subject != "ann" ||
		e.Action != string(identity.ActionServerManageAccess) {
		t.Fatalf("newest server entry = %+v, want the failure of ann on %q", e, wantObject)
	}

	var list grantListDoc
	f.as(t, "ann", apiCall{http.MethodGet, "/api/server/grants", "", http.StatusOK}, &list)

	for _, g := range list.Grants {
		if g.Subject == "principal:"+dusty.ID && g.Role == "account-administrator" {
			t.Fatalf("grants on the installation = %+v, want no protected grant to the agent", list.Grants)
		}
	}
}
