package dustpan_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/api/apidesc/headertest"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/dustpan"
)

// reuseBase is the namespace of the operations of these tests.
const reuseBase = "/api/dustpan/v1/namespaces/acme"

// keyedPath is one operation that takes an Idempotency-Key.
type keyedPath struct{ id, method, path string }

// namedParams returns, for each path parameter of an operation with a key, whether it is
// the name of an object that a person can delete and make again. The others are a stable
// ID, a namespace, which nobody can delete, or a name inside the object that the route
// acts on.
func namedParams() map[string]bool {
	return map[string]bool{
		"collection": true, "tool": true, "name": true, "profile": true,
		"namespace": false, "id": false, "kind": false, "installation_id": false, "delivery_id": false,
		"revision": false, "tag": false, "fingerprint": false, "system": false, "version": false,
		"subscription_id": false, "view_id": false, "runner": false, "sink_id": false,
		"unit_id": false, "trigger_id": false, "rule_id": false,
		"attachment": false, "job_id": false, "attempt": false, "invocation": false,
		"key_id": false, "pool": true,
	}
}

// keyedByName returns the operations with an Idempotency-Key whose path names an object
// by a name that another object can take later.
func keyedByName(t *testing.T) []keyedPath {
	t.Helper()

	var doc struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(apidesc.Document(), &doc); err != nil {
		t.Fatalf("read the API description: %v", err)
	}

	var out []keyedPath

	for path, methods := range doc.Paths {
		for method, raw := range methods {
			var op map[string]json.RawMessage

			// An item of a path can hold a list of parameters too.
			if json.Unmarshal(raw, &op) != nil {
				continue
			}

			id := strings.Trim(string(op["operationId"]), `"`)
			if _, keyed := headertest.KeptRecords()[id]; keyed && hasNamedParam(t, path) {
				// These four operations use runnerpools.keyedControl, which deliberately
				// replays without resolving the pool after a rename or delete. Its
				// contract has separate tests in runnerpools/pool_replay_test.go.
				switch id {
				case "deleteRunnerPool", "updateRunnerPool", "createRunnerJoinToken", "revokeRunnerJoinToken":
					continue
				default:
					out = append(out, keyedPath{id, strings.ToUpper(method), path})
				}
			}
		}
	}

	return out
}

// hasNamedParam reports whether path has a parameter that is the name of an object. A
// parameter that namedParams does not know fails the test.
func hasNamedParam(t *testing.T, path string) bool {
	t.Helper()

	// The registry has no route that deletes a package, so no other package takes its name.
	found, registry := false, strings.Contains(path, "/registry/")

	for part := range strings.SplitSeq(path, "/") {
		name, ok := strings.CutPrefix(part, "{")
		if !ok {
			continue
		}

		named, known := namedParams()[strings.TrimSuffix(name, "}")]
		if !known {
			t.Errorf("%s: say in namedParams whether %s is a name that another object can take", path, part)
		}

		found = found || (named && !registry)
	}

	return found
}

// collectionRuleOp is the operation that changes a sharing rule of a collection.
const collectionRuleOp = "replaceCollectionSharingRule"

// currentETag in place of an If-Match header stands for the ETag that the profile has now.
const currentETag = "current"

// reuseCall is the request of one operation, and the requests that make what it needs.
type reuseCall struct {
	// seed holds "<method> <path>", the body and the If-Match header of each request
	// before the call.
	seed [][3]string
	body string
	// match is the If-Match header, or empty.
	match string
}

// gateReuseBodies returns the body of a set for each part of a path with gate
// configuration.
func gateReuseBodies() map[string]string {
	return map[string]string{
		"access-limits":    `{"policy":"forbid (principal, action == OpenDustpan::Action::\"unit:write\", resource);"}`,
		"approval-default": `{"count":1,"approvers":{}}`,
		"approval-rules":   `{"count":1,"approvers":{"unitOwners":true}}`,
		"gates": `{"decisionPoint":"state.write","condition":"context.operation.kind == \"write\"",` +
			`"outcome":"deny","message":"Writes are frozen","mode":"enforce"}`,
		"ownership-rules": `{"count":1,"approvers":{"users":["rita"]}}`,
		"path-sets":       `{"globs":["docs/**"]}`,
	}
}

// profileReuseCalls returns the request of each operation on a profile.
func profileReuseCalls() map[string]reuseCall {
	const profile = reuseBase + "/profiles/deploy"

	second := [3]string{
		"POST " + profile + "/revisions", `{"document":"schemaVersion: 1\nvalues:\n  a: b\n"}`, currentETag,
	}
	tag := [3]string{"PUT " + profile + "/tags/prod", `{"revision":1}`, ""}

	return map[string]reuseCall{
		"createProfileRevision":  {nil, second[1], second[2]},
		"deleteProfile":          {nil, "", ""},
		"deleteProfileTag":       {[][3]string{tag}, "", ""},
		"openProfile":            {nil, `{"consumer":"api"}`, ""},
		"putProfileTag":          {nil, tag[1], ""},
		"retractProfileRevision": {[][3]string{second}, `{"reason":"wrong value","replacement":2}`, ""},
		"rollbackProfile":        {[][3]string{second}, `{"revision":1}`, currentETag},
		"updateProfileLabels":    {nil, `{"labels":{"team":"core"}}`, ""},
		"updateProfileSettings":  {nil, `{"deletionProtection":false}`, ""},
	}
}

// reuseCallOf returns the request of op at path.
func reuseCallOf(t *testing.T, op keyedPath, path string) reuseCall {
	t.Helper()

	if c, ok := profileReuseCalls()[op.id]; ok {
		return c
	}

	if op.id == "replaceCollectionUnitDefaults" {
		return reuseCall{nil, `{"applyTiming":{"value":"post-merge","allowOverride":true}}`, `"0"`}
	}

	if op.id == collectionRuleOp {
		return reuseCall{nil, `{"outputs":["host"]}`, `"1"`}
	}

	for part, body := range gateReuseBodies() {
		if !strings.Contains(path, "/"+part) {
			continue
		}

		if op.method == http.MethodDelete {
			return reuseCall{[][3]string{{"PUT " + path, body, ""}}, "", `"1"`}
		}

		return reuseCall{nil, body, ""}
	}

	t.Fatalf("%s %s names an object by a name: bind its key to the stable ID of the object, and add its request here",
		op.method, op.path)

	return reuseCall{nil, "", ""}
}

// reuseObject makes and deletes the object that the path of an operation names.
type reuseObject struct{ create, body, remove string }

func reuseObjectOf(path string) reuseObject {
	switch {
	case strings.Contains(path, "{collection}"):
		return reuseObject{
			"POST " + reuseBase + "/collections", `{"name":"payments"}`,
			"DELETE " + reuseBase + "/collections/payments",
		}
	case strings.Contains(path, "{profile}"):
		return reuseObject{
			"POST " + reuseBase + "/profiles", `{"name":"deploy","document":"schemaVersion: 1\n"}`,
			"DELETE " + reuseBase + "/profiles/deploy",
		}
	default:
		return reuseObject{"POST /api/stacks/acme/web", `{"stackName":"prod"}`, "DELETE /api/stacks/acme/web/prod"}
	}
}

// mustAsk is ask for a request that must succeed.
func mustAsk(t *testing.T, srv *dustpan.Server, request, body string) {
	t.Helper()

	if code, answer := ask(t, srv, consolePerson, request, body); code >= http.StatusMultipleChoices {
		t.Fatalf("%s = %d %s, want 2xx", request, code, answer)
	}
}

// askWith sends the request of c with key, or with no key for the empty string.
func askWith(t *testing.T, srv *dustpan.Server, request string, c reuseCall, key string) *httptest.ResponseRecorder {
	t.Helper()

	method, path, _ := strings.Cut(request, " ")
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(c.body))
	req.Header.Set("Content-Type", "application/json")

	if method == http.MethodPatch {
		req.Header.Set("Content-Type", "application/merge-patch+json")
	}

	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}

	if c.match != "" {
		req.Header.Set("If-Match", c.match)
	}

	addConsole(t, srv, req, consolePerson)

	rec := httptest.NewRecorder()
	srv.UngatedHandler().ServeHTTP(rec, req)

	return rec
}

// TestAKeyNeverAnswersForANewObject sends each object-bound operation with a name
// two times with one key: before and after the object is deleted and made again. The
// second answer refuses the key, because nothing was written to the new object.
func TestAKeyNeverAnswersForANewObject(t *testing.T) {
	t.Parallel()

	ops := keyedByName(t)
	seen := map[string]bool{}

	for _, op := range ops {
		seen[op.id] = true

		t.Run(op.id, func(t *testing.T) {
			t.Parallel()

			testNewObject(t, op)
		})
	}

	for _, id := range slices.Sorted(maps.Keys(profileReuseCalls())) {
		if !seen[id] {
			t.Errorf("%s is no operation with a key on a profile", id)
		}
	}
}

func testNewObject(t *testing.T, op keyedPath) {
	t.Helper()

	path := strings.NewReplacer(
		"{namespace}", "acme", "{collection}", "payments", "{profile}", "deploy", "{tool}", "pulumi",
		"{name}", "web%2Fprod", "{id}", "one", "{tag}", "prod", "{revision}", "1",
	).Replace(op.path)
	srv, request, object := newCollectionServer(t), op.method+" "+path, reuseObjectOf(op.path)

	if op.id == "restoreProfile" {
		// A restore names the profile by its ID only, so no new object has its path.
		mustAsk(t, srv, object.create, object.body)

		if rec := askWith(t, srv, request, reuseCall{nil, "", ""}, "k"); rec.Code != http.StatusBadRequest {
			t.Errorf("a restore by name = %d %s, want 400", rec.Code, rec.Body)
		}

		return
	}

	c := reuseCallOf(t, op, path)

	mustAsk(t, srv, "POST /api/server/principals", `{"subject":"rita","kind":"person"}`)
	makeReuseObject(t, srv, object, c.seed)

	request = withRule(t, srv, request)

	// The second request is the same as the first, so it keeps the first ETag.
	c.match = etagOf(t, srv, object, c.match)

	if rec := askWith(t, srv, request, c, "k"); rec.Code >= http.StatusMultipleChoices {
		t.Fatalf("%s = %d %s, want 2xx", request, rec.Code, rec.Body)
	}

	wantOldAnswer(t, op, askWith(t, srv, request, c, "k"))

	if op.id != "deleteProfile" {
		mustAsk(t, srv, object.remove, "")
	}

	// These routes read the collection first, so a deleted one is not found.
	if op.id != "replaceCollectionUnitDefaults" && op.id != collectionRuleOp {
		wantOldAnswer(t, op, askWith(t, srv, request, c, "k"))
	}

	makeReuseObject(t, srv, object, c.seed)

	rec := askWith(t, srv, request, c, "k")
	if rec.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(rec.Body.String(), `"`+errcode.RequestIdempotencyKeyReused+`"`) {
		t.Errorf("the key on the new object = %d %s, want 422 with %s",
			rec.Code, rec.Body, errcode.RequestIdempotencyKeyReused)
	}
}

// withRule makes a sharing rule of the collection when request names one, and returns
// request with the ID of the rule.
func withRule(t *testing.T, srv *dustpan.Server, request string) string {
	t.Helper()

	const param = "/{rule_id}"

	if !strings.HasSuffix(request, param) {
		return request
	}

	_, path, _ := strings.Cut(strings.TrimSuffix(request, param), " ")
	c := reuseCall{nil, `{"consumer":"acme","outputs":["url"]}`, ""}
	rec := askWith(t, srv, "POST "+path, c, "")

	var rule struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &rule); err != nil || rule.ID == "" {
		t.Fatalf("make a sharing rule = %d %s, want an ID", rec.Code, rec.Body)
	}

	return strings.TrimSuffix(request, "{rule_id}") + rule.ID
}

// makeReuseObject makes the object, and sends the requests of seed.
func makeReuseObject(t *testing.T, srv *dustpan.Server, object reuseObject, seed [][3]string) {
	t.Helper()

	mustAsk(t, srv, object.create, object.body)

	for _, s := range seed {
		c := reuseCall{nil, s[1], etagOf(t, srv, object, s[2])}
		if rec := askWith(t, srv, s[0], c, ""); rec.Code >= http.StatusMultipleChoices {
			t.Fatalf("%s = %d %s, want 2xx", s[0], rec.Code, rec.Body)
		}
	}
}

// etagOf returns match, or the ETag of the object now for currentETag.
func etagOf(t *testing.T, srv *dustpan.Server, object reuseObject, match string) string {
	t.Helper()

	if match != currentETag {
		return match
	}

	rec := askWith(t, srv, strings.Replace(object.remove, "DELETE", "GET", 1), reuseCall{nil, "", ""}, "")
	if rec.Code != http.StatusOK || rec.Header().Get("ETag") == "" {
		t.Fatalf("read the object = %d %s, want 200 with an ETag", rec.Code, rec.Body)
	}

	return rec.Header().Get("ETag")
}

// wantOldAnswer fails the test when rec is not the replay for the object of the first
// request. The replay of an answer with a secret is a refusal of its own.
func wantOldAnswer(t *testing.T, op keyedPath, rec *httptest.ResponseRecorder) {
	t.Helper()

	if headertest.KeptRecords()[op.id] == headertest.KeptObjectID {
		if rec.Code != http.StatusConflict {
			t.Errorf("the key on the same object = %d %s, want 409", rec.Code, rec.Body)
		}

		return
	}

	if rec.Header().Get("Idempotent-Replayed") != "true" {
		t.Errorf("the key on the same object = %d %s, want a replay", rec.Code, rec.Body)
	}
}
