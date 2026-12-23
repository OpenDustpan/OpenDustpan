package server_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// TestDisabledChainRefused proves that an account administrator cannot give a
// path through a disabled service principal: "svc-a" acts as "svc-b", which is
// disabled and is an operator. A grant on svc-a, a member add to a group that
// acts as svc-a, and a token of svc-a answer 403. The text of each refusal
// names svc-b, and the read of the group names it.
func TestDisabledChainRefused(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)
	f.seedService(t, "svc-a")
	f.seedService(t, "svc-b")
	f.grant(t, "svc-a", access.RoleTokenManager, identity.PrincipalObject("prn-svc-b"))
	f.grant(t, "svc-b", access.RoleInstallationOperator, identity.ServerObject())

	var ops struct {
		ID string `json:"id"`
	}
	f.as(t, "admin", apiCall{http.MethodPost, "/api/server/groups", `{"name":"ops"}`, http.StatusCreated}, &ops)
	f.as(t, "admin", apiCall{
		http.MethodPost, "/api/server/principals/prn-svc-a/grants",
		`{"subject":"group:` + ops.ID + `#member","role":"token-manager"}`, http.StatusCreated,
	}, nil)

	at := time.Date(2026, time.October, 13, 12, 0, 0, 0, time.UTC)
	change := storetest.ServerChange(at, principal.Ref("prn-svc-b"))

	if err := f.store.DisablePrincipal(t.Context(), "prn-svc-b", change); err != nil {
		t.Fatalf("disable: %v", err)
	}

	for _, tc := range []struct{ path, body, names string }{
		{"/api/server/principals/prn-svc-a/grants", `{"subject":"principal:prn-bob","role":"token-manager"}`, "prn-svc-b"},
		{"/api/server/groups/" + ops.ID + "/members", `{"principalID":"prn-bob"}`, "prn-svc-b"},
		{"/api/server/principals/prn-svc-a/tokens", `{"name":"ci"}`, "prn-svc-b"},
		{"/api/server/principals/prn-svc-b/tokens", `{"name":"ci"}`, "prn-svc-b"},
	} {
		rec := f.postWithSessionOf(t, "ann", tc.path, tc.body)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), tc.names) {
			t.Errorf("POST %s = %d %s, want 403 that names %q", tc.path, rec.Code, rec.Body.String(), tc.names)
		}
	}

	// The refusal of a member add is wrapped. The answer starts with the text of
	// the refusal itself, so no text of a wrapper reaches the caller.
	rec := f.postWithSessionOf(t, "ann", "/api/server/groups/"+ops.ID+"/members", `{"principalID":"prn-bob"}`)
	if want := `:"` + access.ErrEscalation.Error() + ": "; !strings.Contains(rec.Body.String(), want) {
		t.Errorf("member add = %s, want a text that starts with %q", rec.Body.String(), want)
	}

	group := f.groupByID(t, ops.ID)
	if by := group.ProtectedBy; !group.Protected || by == nil ||
		!slices.Equal(by.DisabledPrincipals, []string{"prn-svc-b"}) {
		t.Errorf("group = %+v, cause = %+v, want protected and the disabled principal prn-svc-b", group, by)
	}
}

// chainCause and chainGroup are the parts of the read of a group that the test
// checks.
type chainCause struct {
	DisabledPrincipals []string `json:"disabledPrincipals"`
}

type chainGroup struct {
	ProtectedBy *chainCause `json:"protectedBy"`
	Protected   bool        `json:"protected"`
}

func (f accessFixture) groupByID(t *testing.T, id string) chainGroup {
	t.Helper()

	var group chainGroup
	f.as(t, "admin", apiCall{http.MethodGet, "/api/server/groups/" + id, "", http.StatusOK}, &group)

	return group
}
