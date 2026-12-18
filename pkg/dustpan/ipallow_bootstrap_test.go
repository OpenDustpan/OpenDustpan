package dustpan_test

import "testing"

func TestIPAllowlistBootstrapToken(t *testing.T) {
	t.Parallel()

	srv, st := newIPAllowlistServerWith(t)
	checkNamespaceCredential(t, startedHandler(t, srv), st, namespaceCredential{
		path:          "/api/dustpan/v1/namespaces/acme/settings",
		authorization: "Bearer " + adminToken,
		action:        "namespace:read-settings",
		reason:        "denied by policy on GET /api/dustpan/v1/namespaces/{namespace}/settings",
		subject:       "admin",
	})
}
