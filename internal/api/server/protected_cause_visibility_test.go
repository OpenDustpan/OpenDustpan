package server_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// causeGrantDoc is the grant of the cause of a protected group on the wire.
type causeGrantDoc struct {
	GrantID string `json:"grantID"`
}

// causeDoc is the protected flag of a group with its cause on the wire.
type causeDoc struct {
	ProtectedBy *causeGrantDoc `json:"protectedBy"`
	ID          string         `json:"id"`
	Protected   bool           `json:"protected"`
}

// TestProtectedCauseNeedsTheReadOfTheGrant proves that a caller who may read
// the groups but not the grants of the installation sees the protected flag
// of a group without its cause on each group route, and that a caller who
// may read the grants sees the cause.
func TestProtectedCauseNeedsTheReadOfTheGrant(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)
	at := time.Date(2026, time.October, 13, 12, 0, 0, 0, time.UTC)
	role := access.Role{
		CreatedAt: at, UpdatedAt: at, ID: "rol-readers", Name: "Principal reader", Description: "Reads principals.",
		Actions: []identity.Action{identity.ActionServerReadPrincipals}, BuiltIn: false,
	}

	if err := f.store.CreateRole(t.Context(), role, storetest.ServerChange(at, "role:rol-readers")); err != nil {
		t.Fatalf("create role: %v", err)
	}

	f.seed(t, "rita", "rol-readers", identity.ServerObject())
	f.seed(t, "member", "", identity.ServerObject())
	groupID := protectedGroupOf(t, f, "prn-member")

	cases := []struct {
		subject   string
		wantCause string
	}{
		{"rita", "hidden"},
		{"admin", "shown"},
	}

	for _, tc := range cases {
		var one causeDoc
		f.as(t, tc.subject, apiCall{http.MethodGet, "/api/server/groups/" + groupID, "", http.StatusOK}, &one)
		checkCause(t, tc.subject+" get", one, tc.wantCause)

		var list struct {
			Groups []causeDoc `json:"groups"`
		}

		f.as(t, tc.subject, apiCall{http.MethodGet, "/api/server/groups", "", http.StatusOK}, &list)
		var ofMember struct {
			Groups []causeDoc `json:"groups"`
		}

		f.as(t, tc.subject, apiCall{
			http.MethodGet, "/api/server/principals/prn-member/groups", "", http.StatusOK,
		}, &ofMember)

		for _, page := range [][]causeDoc{list.Groups, ofMember.Groups} {
			found := false

			for _, g := range page {
				if g.ID == groupID {
					found = true

					checkCause(t, tc.subject+" list", g, tc.wantCause)
				}
			}

			if !found {
				t.Fatalf("%s: the list misses the group %s", tc.subject, groupID)
			}
		}
	}
}

// checkCause checks that g is protected and that it shows its cause as
// wantCause says.
func checkCause(t *testing.T, name string, g causeDoc, wantCause string) {
	t.Helper()

	if !g.Protected {
		t.Fatalf("%s: the group is not protected", name)
	}

	shown := "hidden"
	if g.ProtectedBy != nil && strings.HasPrefix(g.ProtectedBy.GrantID, "grt-") {
		shown = "shown"
	}

	if shown != wantCause {
		t.Fatalf("%s: cause %s, want %s", name, shown, wantCause)
	}
}
