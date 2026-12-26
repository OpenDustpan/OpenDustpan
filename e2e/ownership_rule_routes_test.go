//go:build e2e

package e2e_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

const (
	// ownershipNamespace is the namespace that the ownership rule steps use.
	ownershipNamespace = "ownership"
	// ownershipAgent names the steps in the route coverage: no CLI sends them.
	ownershipAgent = "ownership-rule-steps"
)

const (
	ownersApprovers  = `"count":1,"approvers":{"users":["ownership-approver"]}`
	ownersNeverEntry = `{"if":"!context.plan.available || context.plan.destroy > 0","result":"never"}`
	ownersAutoEntry  = `{"if":"context.source.kind == \"schedule\"","result":"auto"}`

	ownersEvaluateDoc = `{` + ownersApprovers + `}`
	ownersEnforceDoc  = `{"mode":"enforce",` + ownersApprovers + `}`
	ownersNeverDoc    = `{` + ownersApprovers + `,"when":[` + ownersNeverEntry + `]}`
	ownersAutoDoc     = `{` + ownersApprovers + `,"when":[` + ownersNeverEntry + `,` + ownersAutoEntry + `]}`
	ownersPathsDoc    = `{` + ownersApprovers + `,"paths":["modules/**"],"when":[` + ownersNeverEntry + `]}`
)

// TestOwnershipRuleRoutes proves the ownership rule routes of a namespace, a
// collection, a unit and the installation through the real server on each store.
// No CLI sets an ownership rule, so the harness calls the routes, with an access
// token and as a person with a fresh sign-in.
func TestOwnershipRuleRoutes(t *testing.T) {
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
			runOwnershipRuleRoutesOnStore(t, cli, db)
		})
	}
}

func runOwnershipRuleRoutesOnStore(t *testing.T, cli e2e.Install, store e2e.Store) {
	t.Helper()

	if store == e2e.StorePostgres && e2e.PostgresURL() == "" {
		t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
	}

	ctx := t.Context()
	env := e2e.NewEnvWithRealTimeSignIn(ctx, t, cli, store)

	checkReady(ctx, t, env)

	for _, s := range []principalStep{
		{
			http.MethodPost, "/api/server/namespaces",
			`{"name":"` + ownershipNamespace + `","defaultPlacement":false}`, http.StatusCreated,
		},
		{
			http.MethodPost, "/api/server/principals",
			`{"subject":"ownership-approver","kind":"person"}`, http.StatusCreated,
		},
	} {
		gateRoutesCall(ctx, t, env, s)
	}

	env.SeedCatchAllPlacement(ctx, t, ownershipNamespace)

	// The rules of a unit belong to the unit, so the stack exists first.
	status, body, err := env.APIStatus(ctx, http.MethodPost, "/api/stacks/"+ownershipNamespace+"/web",
		`{"stackName":"prod"}`)
	if err != nil || status != http.StatusOK {
		t.Fatalf("create the stack web/prod = %d, %v (%s)", status, err, body)
	}

	// With the setting on, some writes need a fresh sign-in.
	restoreFreshAuth := env.EnableFreshAuth(ctx, t)
	defer restoreFreshAuth()

	base := "/api/dustpan/v1/namespaces/" + ownershipNamespace

	for level, scope := range map[string]string{
		"namespace":    base,
		"collection":   base + "/collections/payments",
		"unit":         base + "/units/by-name/pulumi/" + url.PathEscape("web/prod"),
		"installation": "/api/dustpan/v1",
	} {
		ownershipLifecycle(ctx, t, env, level, scope+"/ownership-rules")
		strictCreateOnly(ctx, t, env, strictObject{
			level: level, item: scope + "/ownership-rules/once", doc: ownersEvaluateDoc, other: ownersNeverDoc,
			stored: `"mode":"evaluate"`,
		})
	}

	ownershipRefusals(ctx, t, env, base)
}

// ownershipTokenCall sends s with an access token.
func ownershipTokenCall(ctx context.Context, t *testing.T, env *e2e.Env, level string, s pathSetStep) {
	t.Helper()

	ownershipKeyedCall(ctx, t, env, ownershipLabel{level: level, key: ""}, s)
}

// ownershipLabel names the scope level of a step and its Idempotency-Key. An
// empty key sends no header.
type ownershipLabel struct {
	level, key string
}

// ownershipKeyedCall sends s with an access token and the key of l.
func ownershipKeyedCall(ctx context.Context, t *testing.T, env *e2e.Env, l ownershipLabel, s pathSetStep) {
	t.Helper()

	headers := map[string]string{"Content-Type": "application/json"}
	if l.key != "" {
		headers["Idempotency-Key"] = l.key
	}

	if s.ifMatch != "" {
		headers["If-Match"] = s.ifMatch
	}

	env.APIStepWithHeaders(ctx, t, e2e.APIStepSpec{
		UserAgent: ownershipAgent,
		Name:      fmt.Sprintf("%s: %s %s with a token answers %d %s", l.level, s.method, s.path, s.want, s.text),
		Method:    s.method, Path: s.path, Body: s.body, Want: s.want, Scheme: "",
		Check: func(body string) error {
			if !strings.Contains(body, s.text) {
				return fmt.Errorf("%w: body %s, want %s", errUnexpected, body, s.text)
			}

			return nil
		},
	}, headers)
}

// ownershipLifecycle makes, lists, reads, changes and deletes one rule. An
// access token makes the rule and adds a never entry. Each write that can lower
// the approval burden, and each change that ends in enforce mode, needs a person.
func ownershipLifecycle(ctx context.Context, t *testing.T, env *e2e.Env, level, list string) {
	t.Helper()

	item := list + "/network"
	enforced := list + "/enforced"
	refused := http.StatusForbidden

	const freshStep = "mfa.fresh-step-required"

	for _, s := range []pathSetStep{
		{http.MethodGet, list, "", "", http.StatusOK, `"ownershipRules":[]`},
		{http.MethodPut, item, ownersAutoDoc, "", refused, freshStep},
	} {
		ownershipTokenCall(ctx, t, env, level, s)
	}

	// The repeat of the create answers the stored answer. Without the key, it is
	// a replace with no version.
	for _, s := range []pathSetStep{
		{http.MethodPut, item, ownersEvaluateDoc, "", http.StatusOK, `"version":1`},
		{http.MethodPut, item, ownersEvaluateDoc, "", http.StatusOK, `"version":1`},
		{http.MethodPut, item, ownersNeverDoc, "", http.StatusUnprocessableEntity, "request.idempotency-key-reused"},
	} {
		ownershipKeyedCall(ctx, t, env, ownershipLabel{level: level, key: "e2e-create"}, s)
	}

	for _, s := range []pathSetStep{
		{http.MethodPut, item, ownersNeverDoc, "", http.StatusPreconditionRequired, "request.precondition-required"},
		{http.MethodPut, item, ownersNeverDoc, `"9"`, http.StatusConflict, "gate.version-conflict"},
		{http.MethodPut, item, ownersNeverDoc, `"1"`, http.StatusOK, `"version":2`},
		{http.MethodPut, item, ownersAutoDoc, `"2"`, refused, freshStep},
		{http.MethodPut, item, ownersEnforceDoc, `"2"`, refused, freshStep},
		{http.MethodPut, item, ownersPathsDoc, `"2"`, refused, freshStep},
		{http.MethodDelete, item, "", `"2"`, refused, freshStep},
		{http.MethodGet, item, "", "", http.StatusOK, `"version":2`},
		{http.MethodPut, enforced, ownersEnforceDoc, "", http.StatusOK, `"mode":"enforce"`},
		{http.MethodGet, list, "", "", http.StatusOK, `"id":"enforced"`},
		{http.MethodGet, list + "?pageSize=1", "", "", http.StatusOK, `"nextPageToken":"ey`},
		{http.MethodGet, list + "?pageSize=257", "", "", http.StatusBadRequest, "request.invalid-query"},
	} {
		ownershipTokenCall(ctx, t, env, level, s)
	}

	for _, s := range []pathSetStep{
		{http.MethodPut, item, ownersAutoDoc, `"2"`, http.StatusOK, `"result":"auto"`},
		{http.MethodDelete, item, "", `"2"`, http.StatusConflict, "gate.version-conflict"},
		{http.MethodDelete, item, "", `"3"`, http.StatusNoContent, ""},
		{http.MethodDelete, enforced, "", `"1"`, http.StatusNoContent, ""},
		{http.MethodGet, list, "", "", http.StatusOK, `"ownershipRules":[]`},
	} {
		pathSetCall(ctx, t, env, s)
	}
}

// ownershipRefusals sends the rules that the server must refuse, and proves that
// no refused rule is stored.
func ownershipRefusals(ctx context.Context, t *testing.T, env *e2e.Env, base string) {
	t.Helper()

	list := base + "/ownership-rules"
	item := list + "/refused"
	shared := "/ownership-rules/shared"
	invalid := http.StatusUnprocessableEntity
	entry := func(text string) string { return `{` + ownersApprovers + `,"when":` + text + `}` }

	for _, s := range []pathSetStep{
		{http.MethodPut, item, entry(`[{"if":"true"}]`), "", invalid, "when[0] has no result"},
		{http.MethodPut, item, entry(`"true"`), "", invalid, "when is not a list"},
		{http.MethodPut, item, entry(`[{"if":"context.secret","result":"never"}]`), "", invalid, "when[0]"},
		{http.MethodPut, item, `{` + ownersApprovers + `,"paths":["../x"]}`, "", invalid, "gate.invalid"},
		{http.MethodPut, item, `{` + ownersApprovers + `,"scope":"x"}`, "", http.StatusBadRequest, "request.body-invalid"},
		{http.MethodPut, list + "/BAD", ownersEvaluateDoc, "", invalid, "gate.invalid"},
		{http.MethodGet, list, "", "", http.StatusOK, `"ownershipRules":[]`},
		{http.MethodPut, base + shared, ownersEvaluateDoc, "", http.StatusOK, `"version":1`},
		{http.MethodPut, base + "/collections/payments" + shared, ownersEvaluateDoc, "", invalid, "wider scope"},
	} {
		ownershipTokenCall(ctx, t, env, "refusal", s)
	}
}
