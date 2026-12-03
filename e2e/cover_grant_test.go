//go:build e2e

package e2e_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// e2eApprovedReach is one pair of the approved reach of a token-right
// grant in the access review.
type e2eApprovedReach struct {
	Action string `json:"action"`
	Object string `json:"object"`
}

// e2eCoverRow decodes the fields of an access review row that this test
// reads.
type e2eCoverRow struct {
	GrantID       string             `json:"grantID"`
	Role          string             `json:"role"`
	Object        string             `json:"object"`
	ApprovedReach []e2eApprovedReach `json:"approvedReach"`
}

// e2eCoverPage decodes one page of an access review.
type e2eCoverPage struct {
	Grants []e2eCoverRow `json:"grants"`
}

// TestGrantCoverAndApprovedReach drives the cover check of a token-right
// grant and of a membership add through the installation API, and reads the
// approved reach from the access review. It runs on each store.
func TestGrantCoverAndApprovedReach(t *testing.T) {
	t.Parallel()

	fetcher := sharedFetcher(t)

	databases, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	version := e2e.Pulumi().Single()
	if version == "" {
		t.Fatal("the Pulumi tool needs at least one version in its matrix")
	}

	installCtx, cancel := context.WithTimeout(t.Context(), installLimit)
	t.Cleanup(cancel)

	cli, err := fetcher.Install(installCtx, e2e.Pulumi(), version)
	if err != nil {
		t.Fatalf("install %s %s: %v", e2e.Pulumi().Name, version, err)
	}

	for _, db := range databases {
		t.Run(string(db), func(t *testing.T) {
			t.Parallel()
			runCoverGrantOnStore(t, cli, db)
		})
	}
}

// runCoverGrantOnStore runs the cover steps on one store.
func runCoverGrantOnStore(t *testing.T, cli e2e.Install, store e2e.Store) {
	t.Helper()

	if store == e2e.StorePostgres && e2e.PostgresURL() == "" {
		t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
	}

	ctx := t.Context()
	env := e2e.NewEnvWithRealTimeSignIn(ctx, t, cli, store)

	checkReady(ctx, t, env)

	var admin e2ePrincipal
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/principals",
		`{"subject":"` + e2e.SignInSubject("cover-admin@example.com") + `","kind":"person"}`, http.StatusCreated,
	}, &admin)
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/grants",
		`{"subject":"principal:` + admin.ID + `","role":"account-administrator"}`, http.StatusCreated,
	}, nil)

	var member, blocked e2ePrincipal
	for _, p := range []struct {
		out  *e2ePrincipal
		body string
	}{
		{&member, `{"subject":"` + e2e.SignInSubject("cover-member@example.com") + `","kind":"person"}`},
		{&blocked, `{"subject":"` + e2e.SignInSubject("cover-blocked@example.com") + `","kind":"person"}`},
	} {
		principalCall(ctx, t, env, principalStep{
			http.MethodPost, "/api/server/principals", p.body, http.StatusCreated,
		}, p.out)
	}

	var ops, viewer e2ePrincipal
	for _, p := range []struct {
		out     *e2ePrincipal
		subject string
		role    string
	}{
		{&ops, "ci-cover-ops", "installation-operator"},
		{&viewer, "ci-cover-viewer", "viewer"},
	} {
		principalCall(ctx, t, env, principalStep{
			http.MethodPost, "/api/server/principals",
			`{"subject":"` + p.subject + `","kind":"service"}`, http.StatusCreated,
		}, p.out)
		principalCall(ctx, t, env, principalStep{
			http.MethodPost, "/api/server/grants",
			`{"subject":"principal:` + p.out.ID + `","role":"` + p.role + `"}`, http.StatusCreated,
		}, nil)
	}

	var group e2eGroup
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/groups", `{"name":"cover-holders"}`, http.StatusCreated,
	}, &group)

	// The account administrator holds no operator action, so the grant of
	// the token role on the operator principal is refused, and the refusal
	// names the target.
	status, body := env.SessionAPIStatus(ctx, t, admin.ID, e2e.SessionRequest{
		Method: http.MethodPost,
		Path:   "/api/server/principals/" + ops.ID + "/grants",
		Body:   `{"subject":"group:` + group.ID + `#member","role":"token-manager"}`,
	})
	if status != http.StatusForbidden {
		t.Fatalf("grant on the operator principal = %d (%s), want %d", status, body, http.StatusForbidden)
	}

	if !strings.Contains(body, ops.ID) {
		t.Fatalf("refusal = %s, want the target principal", body)
	}

	// The same grant on the viewer principal passes, and stores its
	// approved reach.
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/principals/" + viewer.ID + "/grants",
		`{"subject":"group:` + group.ID + `#member","role":"token-manager"}`, http.StatusCreated,
	}, nil)

	// The account administrator covers the viewer reach, so the member add
	// passes.
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/groups/" + group.ID + "/members",
		`{"principalID":"` + member.ID + `"}`, http.StatusCreated,
	}, nil)

	// The bootstrap administrator gives the group the token role on the
	// operator principal. The account administrator cannot add a member to
	// that group.
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/principals/" + ops.ID + "/grants",
		`{"subject":"group:` + group.ID + `#member","role":"token-manager"}`, http.StatusCreated,
	}, nil)

	status, body = env.SessionAPIStatus(ctx, t, admin.ID, e2e.SessionRequest{
		Method: http.MethodPost,
		Path:   "/api/server/groups/" + group.ID + "/members",
		Body:   `{"principalID":"` + blocked.ID + `"}`,
	})
	if status != http.StatusForbidden {
		t.Fatalf("member add to the group with the operator reach = %d (%s), want %d",
			status, body, http.StatusForbidden)
	}

	if !strings.Contains(body, group.ID) {
		t.Fatalf("refusal = %s, want the group", body)
	}

	// The access review of the viewer principal lists the approved reach of
	// the token-right grant on it.
	checkCoverReviewApprovedReach(ctx, t, env, viewer)
}

// checkCoverReviewApprovedReach reads the access review of the viewer
// principal and checks that its token-right grant carries the approved
// reach.
func checkCoverReviewApprovedReach(ctx context.Context, t *testing.T, env *e2e.Env, viewer e2ePrincipal) {
	t.Helper()

	var page e2eCoverPage
	principalCall(ctx, t, env, principalStep{
		http.MethodGet, "/api/server/principals/" + viewer.ID + "/access-review?limit=100", "", http.StatusOK,
	}, &page)

	for i := range page.Grants {
		row := &page.Grants[i]

		if row.Role == "token-manager" && row.Object == "principal:"+viewer.ID {
			if len(row.ApprovedReach) == 0 {
				t.Fatalf("the approved reach of grant %q is empty", row.GrantID)
			}

			return
		}
	}

	t.Fatalf("the access review lists no token-right grant on principal %q (%+v)", viewer.ID, page.Grants)
}
