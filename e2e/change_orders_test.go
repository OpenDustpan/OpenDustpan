//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
)

// changeOrderAgent is the User-Agent of the change order API requests. The
// route coverage check counts requests that do not carry the harness agent.
const changeOrderAgent = "opendustpan-e2e-change-orders"

// The units of the scenario: a stack that the Pulumi CLI makes and a
// workspace of the TFE-compatible API that OpenTofu speaks.
const (
	changeOrderProject   = "co"
	changeOrderStack     = "prod"
	changeOrderWorkspace = "co-network"
)

var errChangeOrderDoc = errors.New("the change order document is not the expected one")

// changeOrderDoc is the part of a change order answer that the scenario reads.
type changeOrderDoc struct {
	ID                 string `json:"id"`
	State              string `json:"state"`
	Version            int64  `json:"version"`
	UpdatedAt          string `json:"updatedAt"`
	IdleTimeoutSeconds int64  `json:"idleTimeoutSeconds"`
	ExpiresAt          string `json:"expiresAt"`
}

// changeOrderListDoc is the part of a list answer that the scenario reads.
type changeOrderListDoc struct {
	ChangeOrders []changeOrderDoc `json:"changeOrders"`
	LeftOut      int              `json:"leftOut"`
}

// changeOrderInventoryDoc is the inventory list.
type changeOrderInventoryDoc struct {
	Units []inventoryUnitDoc `json:"units"`
}

// changeOrderAuditDoc is the part of an audit list that the scenario reads.
type changeOrderAuditDoc struct {
	Entries []changeOrderEntryDoc `json:"entries"`
}

// changeOrderEntryDoc is one audit entry.
type changeOrderEntryDoc struct {
	Action   string `json:"action"`
	Outcome  string `json:"outcome"`
	Reason   string `json:"reason"`
	Subject  string `json:"subject"`
	ObjectID string `json:"objectID"`
}

// TestChangeOrdersAPI makes a stack with the Pulumi CLI and a workspace that
// OpenTofu speaks to, and drives each change order route on a server of each
// store: a create of both units with an Idempotency-Key, the same create
// again, a list, a get with the idle timeout and the expiry time, a close with
// a reason, and the two audit entries. A second person who can read one unit
// only gets 404 on the get and leftOut 1 on the list.
func TestChangeOrdersAPI(t *testing.T) {
	t.Parallel()

	fetcher := sharedFetcher(t)

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	installCtx, cancel := context.WithTimeout(t.Context(), installLimit)
	t.Cleanup(cancel)

	version := e2e.Pulumi().Single()
	if version == "" {
		t.Fatal("the Pulumi tool needs a version in its matrix")
	}

	pulumiCLI, err := fetcher.Install(installCtx, e2e.Pulumi(), version)
	if err != nil {
		t.Fatalf("install %s %s: %v", e2e.Pulumi().Name, version, err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			if store == e2e.StorePostgres && e2e.PostgresURL() == "" {
				t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
			}

			env := e2e.NewEnvWithSignIn(t.Context(), t, e2e.NoCLI(), store)

			changeOrderScenario(t.Context(), t, env, pulumiCLI)
		})
	}
}

// changeOrderUnits holds the unit IDs of the scenario.
type changeOrderUnits struct {
	stack, workspace string
}

func changeOrderScenario(ctx context.Context, t *testing.T, env *e2e.Env, pulumiCLI e2e.Install) {
	t.Helper()

	checkReady(ctx, t, env)

	units := changeOrderMakeUnits(ctx, t, env, pulumiCLI)
	author := changeOrderPerson(ctx, t, env, personGrants{name: "co-author", role: "planner", unitRole: ""})

	base := "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/change-orders"
	body := fmt.Sprintf(`{"title":"Rotate keys","description":"Rotate the keys of both units.","units":[%q,%q]}`,
		units.stack, units.workspace)
	key := map[string]string{"Idempotency-Key": "e2e-create-1"}

	var created, replayed string

	env.APIStepAsWithHeaders(ctx, t, author, e2e.APIStepSpec{
		UserAgent: changeOrderAgent, Name: "create a change order", Method: http.MethodPost, Path: base,
		Body: body, Want: http.StatusCreated, Scheme: "token", Check: keepBody(&created),
	}, key)
	env.APIStepAsWithHeaders(ctx, t, author, e2e.APIStepSpec{
		UserAgent: changeOrderAgent, Name: "send the create again with the same key", Method: http.MethodPost,
		Path: base, Body: body, Want: http.StatusCreated, Scheme: "token", Check: keepBody(&replayed),
	}, key)

	if created == "" || created != replayed {
		t.Fatalf("the replay answers %s, want the first answer %s", replayed, created)
	}

	var doc changeOrderDoc
	if err := json.Unmarshal([]byte(created), &doc); err != nil || doc.ID == "" {
		t.Fatalf("decode the create answer %s: %v", created, err)
	}

	run := &changeOrderRun{env: env, author: author, base: base, doc: doc, units: units}
	run.reads(ctx, t)
	run.reader(ctx, t)
	run.close(ctx, t)
}

// changeOrderRun is the state of the scenario after the create.
type changeOrderRun struct {
	env    *e2e.Env
	author string
	base   string
	doc    changeOrderDoc
	units  changeOrderUnits
}

// changeOrderMakeUnits makes the stack with the Pulumi CLI and the workspace
// through the TFE-compatible API, and reads their unit IDs.
func changeOrderMakeUnits(ctx context.Context, t *testing.T, env *e2e.Env, pulumiCLI e2e.Install) changeOrderUnits {
	t.Helper()

	dir := filepath.Join(env.Home(), "pulumi-change-orders")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("make %s: %v", dir, err)
	}

	env.WriteFile(t, filepath.Join(dir, "Pulumi.yaml"), "name: "+changeOrderProject+"\nruntime: yaml\n")

	qualified := e2e.Namespace + "/" + changeOrderProject + "/" + changeOrderStack

	res, err := env.RunAs(ctx, pulumiCLI, dir, nil, "stack", "init", qualified)
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("pulumi stack init %s exits %d, %v:\n%s", qualified, res.ExitCode, err, res.Stderr)
	}

	var units changeOrderUnits

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: changeOrderAgent, Name: "create the workspace", Method: http.MethodPost,
		Path: "/api/v2/organizations/" + e2e.Namespace + "/workspaces",
		Body: `{"data":{"type":"workspaces","attributes":{"name":"` + changeOrderWorkspace + `"}}}`,
		Want: http.StatusCreated, Scheme: "", Check: workspaceID(&units.workspace),
	})
	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: changeOrderAgent, Name: "read the unit ID of the stack", Method: http.MethodGet,
		Path: "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/units", Body: "", Want: http.StatusOK,
		Scheme: "token", Check: stackUnitID(&units.stack),
	})

	return units
}

// stackUnitID returns a check that reads the unit ID of the stack of the
// scenario from the inventory list into id.
func stackUnitID(id *string) func(string) error {
	return func(body string) error {
		var doc changeOrderInventoryDoc
		if err := json.Unmarshal([]byte(body), &doc); err != nil {
			return fmt.Errorf("%w: inventory %s: %w", errChangeOrderDoc, body, err)
		}

		for i := range doc.Units {
			u := &doc.Units[i]
			if strings.EqualFold(u.Tool, "pulumi") && strings.HasSuffix(u.Name, changeOrderStack) && u.UnitID != "" {
				*id = u.UnitID

				return nil
			}
		}

		return fmt.Errorf("%w: no stack %s in %s", errChangeOrderDoc, changeOrderStack, body)
	}
}

// personGrants names a person and the roles that it gets: role on the
// namespace, and, when unitRole is set, unitRole on the stack.
type personGrants struct {
	name, role, unitRole string
}

// changeOrderPerson makes a person with a personal token and the grants of g.
func changeOrderPerson(ctx context.Context, t *testing.T, env *e2e.Env, g personGrants) string {
	t.Helper()

	name, role, unitRole := g.name, g.role, g.unitRole

	var p e2ePrincipal
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/principals",
		fmt.Sprintf(`{"subject":%q,"kind":"person"}`, e2e.SignInSubject(name)), http.StatusCreated,
	}, &p)

	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/namespaces/" + e2e.Namespace + "/grants",
		`{"subject":"principal:` + p.ID + `","role":"` + role + `"}`, http.StatusCreated,
	}, nil)

	if unitRole != "" {
		principalCall(ctx, t, env, principalStep{
			http.MethodPost, "/api/server/namespaces/" + e2e.Namespace + "/unit-grants?tool=pulumi&unit=" +
				changeOrderProject + "%2F" + changeOrderStack,
			`{"subject":"principal:` + p.ID + `","role":"` + unitRole + `"}`, http.StatusCreated,
		}, nil)
	}

	return env.PersonalToken(ctx, t, p.ID, name).Secret
}

// keepBody returns a check that keeps the body in out.
func keepBody(out *string) func(string) error {
	return func(body string) error {
		*out = body

		return nil
	}
}

// reads lists and reads the change order as its author, and checks the idle
// timeout and the expiry time.
func (r *changeOrderRun) reads(ctx context.Context, t *testing.T) {
	t.Helper()

	env, author, base, doc := r.env, r.author, r.base, r.doc

	env.APIStep(ctx, t, author, e2e.APIStepSpec{
		UserAgent: changeOrderAgent, Name: "list the change orders", Method: http.MethodGet,
		Path: base + "?state=planning", Body: "", Want: http.StatusOK, Scheme: "token",
		Check: func(body string) error {
			var list changeOrderListDoc
			if err := json.Unmarshal([]byte(body), &list); err != nil || len(list.ChangeOrders) != 1 ||
				list.ChangeOrders[0].ID != doc.ID || list.LeftOut != 0 {
				return fmt.Errorf("%w: list %s", errChangeOrderDoc, body)
			}

			return nil
		},
	})
	env.APIStep(ctx, t, author, e2e.APIStepSpec{
		UserAgent: changeOrderAgent, Name: "get the change order", Method: http.MethodGet,
		Path: base + "/" + doc.ID, Body: "", Want: http.StatusOK, Scheme: "token", Check: checkExpiry,
	})
}

// checkExpiry checks the idle timeout of 30 days and the expiry time 30 days
// after the last write of a change order in planning.
func checkExpiry(body string) error {
	var doc changeOrderDoc
	if err := json.Unmarshal([]byte(body), &doc); err != nil || doc.State != "planning" {
		return fmt.Errorf("%w: get %s", errChangeOrderDoc, body)
	}

	updated, err := time.Parse(time.RFC3339Nano, doc.UpdatedAt)
	if err != nil {
		return fmt.Errorf("%w: updatedAt %q: %w", errChangeOrderDoc, doc.UpdatedAt, err)
	}

	expires, err := time.Parse(time.RFC3339Nano, doc.ExpiresAt)
	if err != nil || doc.IdleTimeoutSeconds != 2592000 || !expires.Equal(updated.Add(30*24*time.Hour)) {
		return fmt.Errorf("%w: idleTimeoutSeconds %d, expiresAt %q, updatedAt %q", errChangeOrderDoc,
			doc.IdleTimeoutSeconds, doc.ExpiresAt, doc.UpdatedAt)
	}

	return nil
}

// reader proves that a person who can read the stack only gets 404 on the
// get and leftOut 1 on the list.
func (r *changeOrderRun) reader(ctx context.Context, t *testing.T) {
	t.Helper()

	env, base, id, units := r.env, r.base, r.doc.ID, r.units

	var role e2eRole
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/roles", `{"name":"co-namespace-reader","actions":["namespace:read"]}`,
		http.StatusCreated,
	}, &role)

	reader := changeOrderPerson(ctx, t, env, personGrants{name: "co-reader", role: role.ID, unitRole: "viewer"})

	env.APIStep(ctx, t, reader, e2e.APIStepSpec{
		UserAgent: changeOrderAgent, Name: "get as a person who cannot read the workspace", Method: http.MethodGet,
		Path: base + "/" + id, Body: "", Want: http.StatusNotFound, Scheme: "token",
		Check: codeCheck("changeorder.not-found"),
	})
	env.APIStep(ctx, t, reader, e2e.APIStepSpec{
		UserAgent: changeOrderAgent, Name: "list as a person who cannot read the workspace", Method: http.MethodGet,
		Path: base, Body: "", Want: http.StatusOK, Scheme: "token",
		Check: func(body string) error {
			var list changeOrderListDoc
			if err := json.Unmarshal([]byte(body), &list); err != nil || len(list.ChangeOrders) != 0 ||
				list.LeftOut != 1 {
				return fmt.Errorf("%w: list %s, want no change order and leftOut 1", errChangeOrderDoc, body)
			}

			return nil
		},
	})
	env.APIStep(ctx, t, reader, e2e.APIStepSpec{
		UserAgent: changeOrderAgent, Name: "create with a workspace that the person cannot read",
		Method: http.MethodPost, Path: base,
		Body: fmt.Sprintf(`{"title":"t","units":[%q,%q]}`, units.stack, units.workspace),
		Want: http.StatusBadRequest, Scheme: "token", Check: codeCheck("changeorder.invalid"),
	})
}

// close closes the change order with a reason, and reads the two audit
// entries of the create and the close.
func (r *changeOrderRun) close(ctx context.Context, t *testing.T) {
	t.Helper()

	env, author, base, doc := r.env, r.author, r.base, r.doc

	path := base + "/" + doc.ID + "/close"

	env.APIStep(ctx, t, author, e2e.APIStepSpec{
		UserAgent: changeOrderAgent, Name: "close with no reason", Method: http.MethodPost, Path: path,
		Body: fmt.Sprintf(`{"reason":"","version":%d}`, doc.Version), Want: http.StatusBadRequest, Scheme: "token",
		Check: codeCheck("changeorder.reason-required"),
	})
	env.APIStepAsWithHeaders(ctx, t, author, e2e.APIStepSpec{
		UserAgent: changeOrderAgent, Name: "close the change order", Method: http.MethodPost, Path: path,
		Body: fmt.Sprintf(`{"reason":"Not needed any more.","version":%d}`, doc.Version), Want: http.StatusOK,
		Scheme: "token",
		Check: func(body string) error {
			var closed changeOrderDoc
			if err := json.Unmarshal([]byte(body), &closed); err != nil || closed.State != "closed" ||
				closed.ExpiresAt != "" {
				return fmt.Errorf("%w: close %s", errChangeOrderDoc, body)
			}

			return nil
		},
	}, map[string]string{"Idempotency-Key": "e2e-close-1"})
	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: changeOrderAgent, Name: "read the audit entries", Method: http.MethodGet,
		Path: "/api/audit/entries?organization=" + e2e.Namespace, Body: "", Want: http.StatusOK, Scheme: "token",
		Check: checkChangeOrderEntries,
	})
}

// checkChangeOrderEntries checks that the audit log holds the entry of the
// create and the entry of the close with its reason.
func checkChangeOrderEntries(body string) error {
	var list changeOrderAuditDoc
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		return fmt.Errorf("%w: audit %s: %w", errChangeOrderDoc, body, err)
	}

	var writes, closes int

	for _, e := range list.Entries {
		if e.Action != "changeorder:author" || e.Outcome != "success" {
			continue
		}

		writes++

		if e.Reason == "Not needed any more." {
			closes++
		}
	}

	if writes != 2 || closes != 1 {
		return fmt.Errorf("%w: %d change order entries and %d closes, want 2 and 1: %s", errChangeOrderDoc,
			writes, closes, body)
	}

	return nil
}
