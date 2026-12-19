//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// changeOrderGuideAgent is the User-Agent of the requests of the change order
// guide.
const changeOrderGuideAgent = "opendustpan-e2e-change-order-guide"

// TestChangeOrdersGuideCommands runs each command of docs/guides/change-orders.md
// against a server of each store: list the units, create a change order with
// an Idempotency-Key, list the change orders, read one, close it with a
// reason, read the audit entries, and list the grants of the caller. The
// guide's units are two workspaces, and the guide's person holds the role
// planner on the namespace.
func TestChangeOrdersGuideCommands(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			env := e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store)

			changeOrderGuideScenario(t.Context(), t, env)
		})
	}
}

// changeOrderGuideScenario runs the guide commands in the order of the guide.
func changeOrderGuideScenario(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	checkReady(ctx, t, env)

	var network, database string

	for _, ws := range []struct {
		name string
		id   *string
	}{{"guide-network", &network}, {"guide-database", &database}} {
		env.APIStepA(ctx, t, e2e.APIStepSpec{
			UserAgent: changeOrderGuideAgent, Name: "make the workspace " + ws.name, Method: http.MethodPost,
			Path: "/api/v2/organizations/" + e2e.Namespace + "/workspaces",
			Body: `{"data":{"type":"workspaces","attributes":{"name":"` + ws.name + `"}}}`,
			Want: http.StatusCreated, Scheme: "", Check: workspaceID(ws.id),
		})
	}

	token := changeOrderPerson(ctx, t, env, personGrants{name: "change-order-guide", role: "planner", unitRole: ""})
	base := "/api/dustpan/v1/namespaces/" + e2e.Namespace

	env.APIStep(ctx, t, token, e2e.APIStepSpec{
		UserAgent: changeOrderGuideAgent, Name: "find the unit IDs", Method: http.MethodGet, Path: base + "/units",
		Body: "", Want: http.StatusOK, Scheme: "token", Check: freezeGuideBodyHas(network, database),
	})

	var created string

	env.APIStepAsWithHeaders(ctx, t, token, e2e.APIStepSpec{
		UserAgent: changeOrderGuideAgent, Name: "create a change order", Method: http.MethodPost,
		Path: base + "/change-orders",
		Body: fmt.Sprintf(`{"title":"Rotate keys","description":"Rotate the keys of the network and the database.",`+
			`"units":[%q,%q]}`, network, database),
		Want: http.StatusCreated, Scheme: "token", Check: keepBody(&created),
	}, map[string]string{"Idempotency-Key": "rotate-keys-1"})

	var doc changeOrderDoc
	if err := json.Unmarshal([]byte(created), &doc); err != nil || doc.ID == "" {
		t.Fatalf("decode the create answer %s: %v", created, err)
	}

	order := base + "/change-orders/" + doc.ID

	env.APIStep(ctx, t, token, e2e.APIStepSpec{
		UserAgent: changeOrderGuideAgent, Name: "list change orders", Method: http.MethodGet,
		Path: base + "/change-orders?state=planning", Body: "", Want: http.StatusOK, Scheme: "token",
		Check: freezeGuideBodyHas(doc.ID, `"leftOut":0`),
	})
	env.APIStep(ctx, t, token, e2e.APIStepSpec{
		UserAgent: changeOrderGuideAgent, Name: "read a change order", Method: http.MethodGet, Path: order,
		Body: "", Want: http.StatusOK, Scheme: "token", Check: freezeGuideBodyHas(`"idleTimeoutSeconds":2592000`),
	})
	env.APIStepAsWithHeaders(ctx, t, token, e2e.APIStepSpec{
		UserAgent: changeOrderGuideAgent, Name: "close a change order", Method: http.MethodPost,
		Path: order + "/close", Body: fmt.Sprintf(`{"reason":"Not needed any more.","version":%d}`, doc.Version),
		Want: http.StatusOK, Scheme: "token", Check: freezeGuideBodyHas(`"state":"closed"`, `"expiresAt":""`),
	}, map[string]string{"Idempotency-Key": "rotate-keys-close-1"})
	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: changeOrderGuideAgent, Name: "read the audit entries", Method: http.MethodGet,
		Path: "/api/audit/entries?organization=" + e2e.Namespace, Body: "", Want: http.StatusOK, Scheme: "token",
		Check: checkChangeOrderEntries,
	})
	env.APIStep(ctx, t, token, e2e.APIStepSpec{
		UserAgent: changeOrderGuideAgent, Name: "list the grants of the caller", Method: http.MethodGet,
		Path: "/api/dustpan/v1/me/access?object=" + e2e.Namespace, Body: "", Want: http.StatusOK, Scheme: "token",
		Check: freezeGuideBodyHas("changeorder:author"),
	})
}
