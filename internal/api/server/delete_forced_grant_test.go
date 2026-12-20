package server_test

import (
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// TestGrantOfDeleteForcedNeedsTheAction proves the handler layer of the
// escalation rule for unit:delete-forced: a granter that may manage access in
// the namespace and on its stacks but does not hold unit:delete-forced cannot
// give a role that holds it, on the namespace or on a stack. Each refusal answers 403 and
// writes a denied entry that names the action. A namespace admin, who holds
// the action, can give the role.
func TestGrantOfDeleteForcedNeedsTheAction(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)

	var remover, manager roleDoc
	f.as(t, "ann", apiCall{
		http.MethodPost, "/api/server/roles",
		`{"name":"stack-remover","actions":["` + string(identity.ActionUnitDeleteForced) + `"]}`,
		http.StatusCreated,
	}, &remover)
	f.as(t, "ann", apiCall{
		http.MethodPost, "/api/server/roles",
		`{"name":"access-manager","actions":["` + string(identity.ActionNamespaceManageAccess) + `","` +
			string(identity.ActionUnitManageAccess) + `"]}`,
		http.StatusCreated,
	}, &manager)

	// The maintainer may manage access too, so that only the escalation rule
	// can refuse its grants.
	ns := identity.NamespaceObject("acme")
	f.seed(t, "mia", access.RoleMaintainer, ns)
	f.seedReachGrant(t, "grt-mia-manager", "mia", manager.ID, ns)

	for _, c := range []apiCall{
		{
			http.MethodPost, "/api/server/namespaces/acme/grants",
			`{"subject":"principal:prn-bob","role":"` + remover.ID + `"}`, http.StatusForbidden,
		},
		{
			http.MethodPost, "/api/server/namespaces/acme/unit-grants?tool=pulumi&unit=web%2Fprod",
			`{"subject":"principal:prn-bob","role":"` + remover.ID + `"}`, http.StatusForbidden,
		},
	} {
		if body := f.rawAs(t, "mia", c); !strings.Contains(body, string(identity.ActionUnitDeleteForced)) {
			t.Fatalf("refusal of %s %s = %s, want the action named", c.method, c.path, body)
		}
	}

	listing, err := f.store.List(t.Context(), "acme", audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}

	named := 0

	for _, e := range listing.Entries {
		if e.Outcome == audit.OutcomeDenied && e.Subject == "mia" &&
			strings.Contains(e.Reason, string(identity.ActionUnitDeleteForced)) {
			named++
		}
	}

	if named != 2 {
		t.Fatalf("denied entries of mia that name %s = %d, want 2 (%+v)",
			identity.ActionUnitDeleteForced, named, listing.Entries)
	}

	f.as(t, "alice", apiCall{
		http.MethodPost, "/api/server/namespaces/acme/grants",
		`{"subject":"principal:prn-bob","role":"` + remover.ID + `"}`, http.StatusCreated,
	}, nil)
}
