//go:build e2e

package e2e

import (
	"net/http"
)

// namespacePrincipalCoveringTest names the test that proves the routes of
// the principals of a namespace instead of a CLI: no CLI calls them.
const namespacePrincipalCoveringTest = "TestNamespacePrincipals"

// namespacePrincipalAllowEntries returns the operator and console routes of
// the principals of a namespace. The harness steps of
// namespacePrincipalCoveringTest drive each one through the real binary on
// each store.
func namespacePrincipalAllowEntries() []AllowEntry {
	reason := "Operator and console route: no CLI manages the principals of a namespace. " +
		"The harness step calls it through the real binary and checks the answer."

	const (
		list = "/api/server/namespaces/{namespace}/principals"
		one  = list + "/{id}"
	)

	routes := []struct{ method, path string }{
		{http.MethodPost, list},
		{http.MethodGet, list},
		{http.MethodGet, one},
		{http.MethodPatch, one},
		{http.MethodDelete, one},
	}

	out := make([]AllowEntry, 0, len(routes))
	for _, r := range routes {
		out = append(out, AllowEntry{
			Method: r.method, Path: r.path, CoveringTest: namespacePrincipalCoveringTest, Reason: reason,
		})
	}

	return out
}

// namespaceCoveringTest names the test that proves the namespace create route
// instead of a CLI: no CLI version in the matrix calls it.
const namespaceCoveringTest = "TestCLIs (checkNamespaceCreateThroughAPI)"

// namespaceAllowEntries returns the operator namespace routes that no CLI
// calls. The harness creates the first namespace through the create on an
// empty installation, and the scenario steps prove the duplicate, invalid
// and unauthenticated cases. The harness lists the namespaces through the
// list, which no CLI calls either.
func namespaceAllowEntries() []AllowEntry {
	return []AllowEntry{
		{
			Method: http.MethodPost, Path: "/api/server/namespaces",
			CoveringTest: namespaceCoveringTest,
			Reason: "Operator route: no CLI creates a namespace. The harness " +
				"creates the first one on an empty installation and the scenario " +
				"checks the duplicate, invalid and unauthenticated cases.",
		},
		{
			Method: http.MethodGet, Path: "/api/server/namespaces",
			CoveringTest: "TestRolesAndGrants",
			Reason: "Operator and console route: no CLI lists namespaces. The harness " +
				"step lists them as the admin and as the member and pages through them.",
		},
	}
}
