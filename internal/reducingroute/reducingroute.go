// Package reducingroute holds the list of the HTTP routes that only reduce
// access: they end, revoke, retire or disable, and the store journals the
// write. The list holds the paths of internal HTTP adapters, so it is not
// part of the SDK.
//
// Two production paths read the list. The maintenance gate of the runner
// management API lets the entries under that API pass in maintenance mode.
// The idempotency middleware writes the record of a request in maintenance
// mode only for a route on the list. For the installation API, the list does
// not decide the behavior in maintenance mode: the store transaction of each
// method decides it. Tests check that the list and those store methods
// agree, in both directions.
package reducingroute

import (
	"net/http"

	"opendustpan.org/opendustpan/pkg/maintenance"
)

// Route is one route that only reduces access and that therefore
// works in maintenance mode: it ends, revokes, retires or disables, and the
// store journals the write (see maintenance.Revocation). Method and Pattern
// together are the pattern of the route table, "METHOD /path".
type Route struct {
	// Method is the HTTP method, for example DELETE.
	Method string
	// Pattern is the path pattern, for example /api/server/grants/{id}.
	Pattern string
	// Actions are the authorization actions that the route declares. A route
	// that serves more than one kind of object declares more than one.
	Actions []string
	// Kind is the journal kind of the write: one of the maintenance.Revoked constants.
	Kind string
}

// namespaceManageAccess is the action that manages the grants on a namespace,
// on a profile and on a profile folder.
const namespaceManageAccess = "namespace:manage-access"

// Routes returns the list of the routes that only reduce access, a new slice
// each call. The maintenance gate of the runner management API and the
// idempotency middleware read it in production; see the package doc. The
// kinds of the list are a subset of maintenance.Kinds: a
// temporary administrator ends by expiry, so it has no route of its own. The
// change of a sign-in provider that only disables it depends on the body, so
// only the delete of a provider is on the list.
func Routes() []Route {
	return append(append(runnerReducingRoutes(), serverReducingRoutes()...), profileGrantReducingRoutes()...)
}

// profileGrantReducingRoutes returns the revokes of a grant on one profile
// and on one profile folder. Both take namespace:manage-access: a profile
// has no manage-access action of its own.
func profileGrantReducingRoutes() []Route {
	patterns := []string{
		"/api/server/namespaces/{namespace}/profiles/{profile}/grants/{id}",
		"/api/server/namespaces/{namespace}/profile-folders/{folder}/grants/{id}",
	}

	out := make([]Route, 0, len(patterns))
	for _, pattern := range patterns {
		out = append(out, Route{
			Method: http.MethodDelete, Pattern: pattern, Actions: []string{namespaceManageAccess},
			Kind: maintenance.RevokedGrant,
		})
	}

	return out
}

// runnerReducingRoutes returns the entries of the runner management API.
func runnerReducingRoutes() []Route {
	return []Route{
		{
			Method:  http.MethodPost,
			Pattern: "/api/dustpan/v1/namespaces/{namespace}/runners/{runner}/retire",
			Actions: []string{"namespace:manage-runners"},
			Kind:    maintenance.RevokedRunner,
		},
		{
			Method:  http.MethodPost,
			Pattern: "/api/dustpan/v1/namespaces/{namespace}/runner-pools/{pool}/join-tokens/{id}/revoke",
			Actions: []string{"namespace:manage-runners"},
			Kind:    maintenance.RevokedJoinToken,
		},
	}
}

// serverReducingRoutes returns the entries of the installation API.
func serverReducingRoutes() []Route {
	return []Route{
		{
			Method:  http.MethodDelete,
			Pattern: "/api/server/tokens/{id}",
			Actions: []string{"server:manage-tokens", "principal:manage-tokens"},
			Kind:    maintenance.RevokedToken,
		},
		{
			Method:  http.MethodDelete,
			Pattern: "/api/server/principals/{principal}/tokens/{id}",
			Actions: []string{"principal:manage-tokens"},
			Kind:    maintenance.RevokedToken,
		},
		{
			Method:  http.MethodDelete,
			Pattern: "/api/dustpan/v1/me/tokens/{id}",
			Actions: []string{"token:manage-own"},
			Kind:    maintenance.RevokedToken,
		},
		{
			Method:  http.MethodDelete,
			Pattern: "/api/server/grants/{id}",
			Actions: []string{
				"server:manage-access", namespaceManageAccess, "collection:manage-access", "unit:manage-access",
			},
			Kind: maintenance.RevokedGrant,
		},
		{
			Method:  http.MethodDelete,
			Pattern: "/api/server/namespaces/{namespace}/grants/{id}",
			Actions: []string{namespaceManageAccess},
			Kind:    maintenance.RevokedGrant,
		},
		{
			Method:  http.MethodDelete,
			Pattern: "/api/server/namespaces/{namespace}/collections/{collection}/grants/{id}",
			Actions: []string{"collection:manage-access"},
			Kind:    maintenance.RevokedGrant,
		},
		{
			Method:  http.MethodDelete,
			Pattern: "/api/server/namespaces/{namespace}/unit-grants/{id}",
			Actions: []string{"unit:manage-access"},
			Kind:    maintenance.RevokedGrant,
		},
		{
			Method:  http.MethodDelete,
			Pattern: "/api/server/principals/{principal}/grants/{id}",
			Actions: []string{"server:manage-access"},
			Kind:    maintenance.RevokedGrant,
		},
		{
			Method:  http.MethodDelete,
			Pattern: "/api/server/sign-in-providers/{id}",
			Actions: []string{"server:manage-sign-in"},
			Kind:    maintenance.RevokedProvider,
		},
		{
			Method:  http.MethodPost,
			Pattern: "/api/server/principals/{id}/disable",
			Actions: []string{"server:manage-principals"},
			Kind:    maintenance.RevokedPrincipal,
		},
		{
			Method:  http.MethodPost,
			Pattern: "/api/server/sign-out",
			Actions: []string{"caller:read"},
			Kind:    maintenance.RevokedSession,
		},
	}
}
