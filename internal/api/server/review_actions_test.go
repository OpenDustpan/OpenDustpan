package server_test

import (
	"net/http"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
)

// TestReviewRoutesDeclareTheReadAccessAction pins the action of each
// access-review export. The route table tests prove that a route enforces
// the actions that it declares. This test proves that each export declares
// the read-access action of its scope, and no weaker read action. An export
// lists the grants of its scope, so a weaker action must not open it.
func TestReviewRoutesDeclareTheReadAccessAction(t *testing.T) {
	t.Parallel()

	want := map[string]identity.Action{
		"/api/dustpan/v1/access-review":                                                 identity.ActionServerReadAccess,
		"/api/dustpan/v1/namespaces/{namespace}/access-review":                          identity.ActionNamespaceReadAccess,
		"/api/dustpan/v1/namespaces/{namespace}/collections/{collection}/access-review": identity.ActionCollectionReadAccess,
		"/api/dustpan/v1/namespaces/{namespace}/unit-access-review":                     identity.ActionUnitReadAccess,
		"/api/dustpan/v1/principals/{principal}/access-review":                          identity.ActionServerReadAccess,
	}

	seen := map[string]bool{}

	for _, route := range newTestHandler(t).Routes() {
		action, ok := want[route.Path]
		if !ok || route.Method != http.MethodGet {
			continue
		}

		seen[route.Path] = true

		if !slices.Equal(route.Actions, []identity.Action{action}) {
			t.Errorf("GET %s declares %q, want only %q", route.Path, route.Actions, action)
		}
	}

	for path := range want {
		if !seen[path] {
			t.Errorf("GET %s is not in the route table", path)
		}
	}
}
