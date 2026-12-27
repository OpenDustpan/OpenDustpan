package changeorders_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/apidesc/headertest"
	"opendustpan.org/opendustpan/internal/api/changeorders"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
)

// answerOf returns the error answer of rec.
func answerOf(t *testing.T, rec *httptest.ResponseRecorder) errorDoc {
	t.Helper()

	var d errorDoc
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatalf("decode %s: %v", rec.Body, err)
	}

	return d
}

// wantError fails the test unless rec is an error answer with status and
// code.
func wantError(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) errorDoc {
	t.Helper()

	d := answerOf(t, rec)
	if rec.Code != status || d.ErrorCode != code {
		t.Fatalf("answer = %d %q (%s), want %d %q", rec.Code, d.ErrorCode, d.Message, status, code)
	}

	return d
}

// The holds of the checks of the routes.
func nsRead() string { return string(identity.ActionNamespaceRead) + " acme" }

func readOn(ref string) string { return string(identity.ActionChangeOrderRead) + " " + ref }

func authorOn(ref string) string { return string(identity.ActionChangeOrderAuthor) + " " + ref }

// readOf returns the holds of changeorder:read on each unit.
func readOf(ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		out = append(out, readOn(unitRef(id)))
	}

	return out
}

// TestRouteTableMatchesServedPatterns compares the route table with the
// served patterns in both directions, and checks that each row declares a
// namespace action and is not public.
func TestRouteTableMatchesServedPatterns(t *testing.T) {
	t.Parallel()

	h := newHandler(t)
	routes := h.Routes()
	table := make([]string, 0, len(routes))

	for i := range routes {
		rt := &routes[i]
		table = append(table, rt.Method+" "+rt.Path)

		if rt.Scope != changeorders.ScopeAuthorized || len(rt.NamespaceActions) == 0 ||
			len(rt.Reads)+len(rt.Filters) == 0 {
			t.Errorf("route %s %s: scope %d, namespace actions %v, reads %v, filters %v",
				rt.Method, rt.Path, rt.Scope, rt.NamespaceActions, rt.Reads, rt.Filters)
		}
	}

	served := h.RegisteredPatterns()
	slices.Sort(table)
	slices.Sort(served)

	if !slices.Equal(table, served) {
		t.Errorf("route table %v, served %v", table, served)
	}
}

// newHandler returns the handler of a rig, for its route table.
func newHandler(t *testing.T) *changeorders.Handler {
	t.Helper()

	h, ok := newRig(t).handler.(*changeorders.Handler)
	if !ok {
		t.Fatal("the rig serves no change order handler")
	}

	return h
}

// createCheck is one prefix of the checks of a create.
type createCheck struct {
	name   string
	holds  []string
	units  []string
	status int
	code   string
	// index is the index that the message names, or empty.
	index string
}

// TestRoutesEnforceTheChecks calls each route with each prefix of its checks.
// A refused check never reaches the service.
func TestRoutesEnforceTheChecks(t *testing.T) {
	t.Parallel()

	cases := []createCheck{
		{
			name: "no namespace read", holds: nil, units: []string{"ws-0"},
			status: http.StatusNotFound, code: errcode.NamespaceNotFound, index: "",
		},
		{
			name: "no read on the first unit", holds: []string{nsRead(), authorOn("acme")}, units: []string{"ws-0"},
			status: http.StatusBadRequest, code: errcode.ChangeOrderInvalid, index: "units[0]",
		},
		{
			name: "read on 99 of 100 units", holds: append(readOf(unitIDs(99)), nsRead(), authorOn("acme")),
			units: unitIDs(100), status: http.StatusBadRequest, code: errcode.ChangeOrderInvalid, index: "units[99]",
		},
		{
			name: "each read and no author on one unit", holds: append(readOf(unitIDs(2)), nsRead(),
				authorOn(unitRef("ws-0"))),
			units: unitIDs(2), status: http.StatusForbidden, code: errcode.AccessDenied, index: "",
		},
	}

	for _, tc := range cases {
		t.Run("create/"+tc.name, func(t *testing.T) {
			t.Parallel()
			checkCreate(t, tc)
		})
	}

	t.Run("create/each check", func(t *testing.T) {
		t.Parallel()

		r := newRig(t)
		r.authz.grant("carol", append(readOf(unitIDs(2)), nsRead(), authorOn("acme"))...)

		rec := r.serve(t, request{
			method:  http.MethodPost,
			path:    basePath,
			token:   "tok-carol",
			body:    createBody(t, unitIDs(2)...),
			headers: nil,
		})
		if rec.Code != http.StatusCreated {
			t.Fatalf("create with each check = %d %s", rec.Code, rec.Body)
		}
	})

	t.Run("get, close and list", func(t *testing.T) {
		t.Parallel()
		checkOrderRoutes(t)
	})
}

// checkCreate sends a create with the holds of tc.
func checkCreate(t *testing.T, tc createCheck) {
	t.Helper()

	r := newRig(t)
	r.authz.grant("carol", tc.holds...)

	rec := r.serve(t, request{
		method: http.MethodPost, path: basePath, token: "tok-carol", body: createBody(t, tc.units...), headers: nil,
	})
	d := wantError(t, rec, tc.status, tc.code)

	if tc.index != "" && !strings.Contains(d.Message, tc.index) {
		t.Errorf("message %q does not name %s", d.Message, tc.index)
	}

	if tc.code == errcode.AccessDenied && !strings.Contains(d.Message, string(identity.ActionChangeOrderAuthor)) {
		t.Errorf("message %q does not name %s", d.Message, identity.ActionChangeOrderAuthor)
	}

	if n := r.service.seen(); n != 0 {
		t.Errorf("the service saw %d calls, want 0", n)
	}
}

// orderCheck is one prefix of the checks of a route of one change order.
type orderCheck struct {
	name, method, path, body string
	holds                    []string
	status                   int
	code                     string
}

// checkOrderRoutes calls the get, the close and the list with each prefix
// of their checks, and then with each check.
func checkOrderRoutes(t *testing.T) {
	t.Helper()

	r := newRig(t)
	o := r.create(t, "ws-0", "ws-1")
	path := basePath + "/" + o.ID
	closeBody := fmt.Sprintf(`{"reason":"done","version":%d}`, o.Version)
	ws0 := readOn(unitRef("ws-0"))

	cases := []orderCheck{
		{"get with no namespace read", http.MethodGet, path, "", nil, http.StatusNotFound, errcode.ChangeOrderNotFound},
		{
			"get with one unit unreadable", http.MethodGet, path, "",
			[]string{nsRead(), ws0},
			http.StatusNotFound, errcode.ChangeOrderNotFound,
		},
		{
			"close with no namespace read", http.MethodPost, path + "/close", closeBody, nil,
			http.StatusNotFound, errcode.ChangeOrderNotFound,
		},
		{
			"close with one unit unreadable", http.MethodPost, path + "/close", closeBody,
			[]string{nsRead(), ws0, authorOn("acme")},
			http.StatusNotFound, errcode.ChangeOrderNotFound,
		},
		{
			"close with each read and no author", http.MethodPost, path + "/close", closeBody,
			[]string{nsRead(), readOn("acme")},
			http.StatusForbidden, errcode.AccessDenied,
		},
		{
			"list with no namespace read", http.MethodGet, basePath, "", nil, http.StatusNotFound,
			errcode.NamespaceNotFound,
		},
	}

	for i, tc := range cases {
		subject := fmt.Sprintf("p%d", i)
		r.authz.grant(subject, tc.holds...)

		before := r.service.seen()

		rec := r.serve(
			t,
			request{method: tc.method, path: tc.path, token: "tok-" + subject, body: tc.body, headers: nil},
		)
		wantError(t, rec, tc.status, tc.code)

		if r.service.seen() != before {
			t.Errorf("%s: the service saw a call", tc.name)
		}
	}

	r.authz.grant("bob", nsRead(), readOn("acme"))

	for _, p := range []string{path, basePath} {
		rec := r.serve(t, request{method: http.MethodGet, path: p, token: "tok-bob", body: "", headers: nil})
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s with each check = %d %s", p, rec.Code, rec.Body)
		}
	}
}

// hostileCase is one hostile request.
type hostileCase struct {
	name, method, path, token, body string
	status                          int
	code                            string
}

// hostileCases returns the hostile requests of the boundary. id is the ID of
// a change order of the rig.
func hostileCases(t *testing.T, id string) []hostileCase {
	t.Helper()

	title := func(s string) string { return fmt.Sprintf(`{"title":%q,"units":["ws-0"]}`, s) }
	get, post := http.MethodGet, http.MethodPost
	bad, invalid := http.StatusBadRequest, errcode.ChangeOrderInvalid

	return []hostileCase{
		{
			"namespace with a newline", get, "/api/dustpan/v1/namespaces/acme%0A/change-orders", "tok-alice", "",
			http.StatusNotFound, errcode.NamespaceNotFound,
		},
		{
			"ID with a slash",
			get,
			basePath + "/cho-a%2Fb",
			"tok-alice",
			"",
			http.StatusNotFound,
			errcode.ChangeOrderNotFound,
		},
		{
			"ID with a NUL",
			get,
			basePath + "/cho-%00",
			"tok-alice",
			"",
			http.StatusNotFound,
			errcode.ChangeOrderNotFound,
		},
		{
			"ID of 300 characters", get, basePath + "/cho-" + strings.Repeat("a", 296), "tok-alice", "",
			http.StatusNotFound, errcode.ChangeOrderNotFound,
		},
		{
			"body of 64 KiB plus 1", post, basePath, "tok-alice",
			`{"title":"t","units":["ws-0"]}` + strings.Repeat(" ", 64<<10), bad, invalid,
		},
		{
			"unknown field",
			post,
			basePath,
			"tok-alice",
			`{"title":"t","units":["ws-0"],"operation":"apply"}`,
			bad,
			invalid,
		},
		{"two values", post, basePath, "tok-alice", title("t") + title("t"), bad, invalid},
		{"title with a right-to-left mark", post, basePath, "tok-alice", title("a\u200fb"), bad, invalid},
		{"title of 201 characters", post, basePath, "tok-alice", title(strings.Repeat("t", 201)), bad, invalid},
		{"101 units", post, basePath, "tok-alice", createBody(t, unitIDs(101)...), bad, invalid},
		{"unit of another namespace", post, basePath, "tok-alice", createBody(t, "ws-0", "ws-x"), bad, invalid},
		{"no token", get, basePath, "", "", http.StatusUnauthorized, errcode.AuthUnauthenticated},
		{"bad token", get, basePath, "nobody", "", http.StatusUnauthorized, errcode.AuthUnauthenticated},
		{
			"close body of another shape",
			post,
			basePath + "/" + id + "/close",
			"tok-alice",
			`{"reason":1}`,
			bad,
			invalid,
		},
		{"page size 101", get, basePath + "?pageSize=101", "tok-alice", "", bad, invalid},
		{"page size 0", get, basePath + "?pageSize=0", "tok-alice", "", bad, invalid},
		{"page size that is not a number", get, basePath + "?pageSize=ten", "tok-alice", "", bad, invalid},
		{"author that is not a principal ID", get, basePath + "?author=alice", "tok-alice", "", bad, invalid},
		{"unit with a newline", get, basePath + "?unit=ws-0%0A", "tok-alice", "", bad, invalid},
		{"unknown query", get, basePath + "?reviewer=bob", "tok-alice", "", bad, invalid},
		{"unknown state", get, basePath + "?state=open", "tok-alice", "", bad, invalid},
		{
			"change order of another namespace", get,
			"/api/dustpan/v1/namespaces/other/change-orders/" + id, "tok-alice", "",
			http.StatusNotFound, errcode.ChangeOrderNotFound,
		},
	}
}

// TestChangeOrderRoutesHostile sends hostile requests at the boundary. Each
// one is refused before the service runs.
func TestChangeOrderRoutesHostile(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	o := r.create(t, "ws-0")
	before := r.service.seen()

	// Alice can read the namespace other too, so a change order of acme
	// under the path of other meets the namespace check of the path.
	r.authz.grant("alice", "namespace:read other", "changeorder:read other")

	for _, tc := range hostileCases(t, o.ID) {
		rec := r.serve(t, request{method: tc.method, path: tc.path, token: tc.token, body: tc.body, headers: nil})
		d := answerOf(t, rec)

		if rec.Code != tc.status || d.ErrorCode != tc.code {
			t.Errorf("%s: answer = %d %q (%s), want %d %q", tc.name, rec.Code, d.ErrorCode, d.Message,
				tc.status, tc.code)
		}

		if strings.HasPrefix(tc.name, "page size") && !strings.Contains(d.Message, "pageSize") {
			t.Errorf("%s: message %q does not name pageSize", tc.name, d.Message)
		}
	}

	if n := r.service.seen(); n != before {
		t.Errorf("the service saw %d calls of hostile requests, want 0", n-before)
	}

	if n := r.store.count(); n != 1 {
		t.Errorf("store holds %d change orders, want 1", n)
	}
}

// TestUnknownAndUnreadableAnswerAlike compares the answers of an unknown and
// an unreadable change order, and of an unknown, a foreign and an unreadable
// unit of a create.
func TestUnknownAndUnreadableAnswerAlike(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	o := r.create(t, "ws-0", "ws-1")
	unknown := "cho-" + strings.Repeat("a", 26)

	r.authz.grant("bob", nsRead(), readOn(unitRef("ws-0")), authorOn("acme"))

	answer := func(method, path, body string) string {
		rec := r.serve(t, request{method: method, path: path, token: "tok-bob", body: body, headers: nil})

		return fmt.Sprintf("%d %s", rec.Code, rec.Body)
	}

	closeBody := `{"reason":"done","version":1}`

	if a, b := answer(http.MethodGet, basePath+"/"+unknown, ""), answer(http.MethodGet, basePath+"/"+o.ID, ""); a != b {
		t.Errorf("get answers differ:\n%s\n%s", a, b)
	}

	unknownClose := answer(http.MethodPost, basePath+"/"+unknown+"/close", closeBody)
	if b := answer(http.MethodPost, basePath+"/"+o.ID+"/close", closeBody); unknownClose != b {
		t.Errorf("close answers differ:\n%s\n%s", unknownClose, b)
	}

	unknownUnit := answer(http.MethodPost, basePath, createBody(t, "ws-0", "ws-404"))
	foreign := answer(http.MethodPost, basePath, createBody(t, "ws-0", "ws-x"))
	unreadable := answer(http.MethodPost, basePath, createBody(t, "ws-0", "ws-1"))

	if unknownUnit != foreign || foreign != unreadable || !strings.Contains(unknownUnit, "units[1]") {
		t.Errorf("create answers differ:\n%s\n%s\n%s", unknownUnit, foreign, unreadable)
	}
}

// denialCase is one refused request and the one denial entry that it writes.
type denialCase struct {
	name   string
	holds  []string
	token  string
	method string
	// path is the path after the change order path; "{id}" is the ID of the
	// change order of the rig.
	path string
	// closeBody sends the body of a close, and else the body of a create of
	// ws-0 for a POST.
	closeBody bool
	action    identity.Action
	object    string
}

// TestRefusedRequestWritesOneDenialEntry checks that each refusal that
// reaches the server writes exactly one denial entry, whichever layer refuses
// it.
func TestRefusedRequestWritesOneDenialEntry(t *testing.T) {
	t.Parallel()

	post, get, ws0 := http.MethodPost, http.MethodGet, unitRef("ws-0")
	author, read := identity.ActionChangeOrderAuthor, identity.ActionChangeOrderRead

	cases := []denialCase{
		{"create with no namespace read", nil, "tok-carol", post, "", false, identity.ActionNamespaceRead, "acme"},
		{"create with an unreadable unit", []string{nsRead()}, "tok-carol", post, "", false, read, ws0},
		{"create with no author", append(readOf(unitIDs(1)), nsRead()), "tok-carol", post, "", false, author, ws0},
		{"agent create", everything(), "tok-agent", post, "", false, author, "acme"},
		{"agent close", everything(), "tok-agent", post, "/{id}/close", true, author, "acme"},
		{"close by a person who is not an author", everything(), "tok-bob", post, "/{id}/close", true, author, "acme"},
		{"get with an unreadable unit", []string{nsRead()}, "tok-carol", get, "/{id}", false, read, ws0},
		{
			"list with a unit filter on an unreadable unit",
			[]string{nsRead()},
			"tok-carol", get, "?unit=ws-0", false,
			read, ws0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkOneDenial(t, tc)
		})
	}
}

// checkOneDenial sends the request of tc and checks its one denial entry.
func checkOneDenial(t *testing.T, tc denialCase) {
	t.Helper()

	r := newRig(t)
	o := r.create(t, "ws-0")

	subject, _ := strings.CutPrefix(tc.token, "tok-")
	r.authz.grant(subject, tc.holds...)

	body := ""

	switch {
	case tc.closeBody:
		body = fmt.Sprintf(`{"reason":"done","version":%d}`, o.Version)
	case tc.method == http.MethodPost:
		body = createBody(t, "ws-0")
	default:
		// A read has no body.
	}

	path := basePath + strings.ReplaceAll(tc.path, "{id}", o.ID)
	rec := r.serve(t, request{method: tc.method, path: path, token: tc.token, body: body, headers: nil})

	list := strings.Contains(tc.path, "unit=")
	if list != (rec.Code == http.StatusOK) || list && !strings.Contains(rec.Body.String(), `"leftOut":0`) {
		t.Fatalf("answer = %d %s, want a refusal, or an empty page with leftOut 0 for a list", rec.Code, rec.Body)
	}

	denials := r.audit.denials()
	if len(denials) != 1 {
		t.Fatalf("denial entries = %d (%+v), want 1", len(denials), denials)
	}

	d := &denials[0]
	if d.Action != string(tc.action) || d.Object != tc.object || d.Outcome != audit.OutcomeDenied ||
		d.Subject != subject {
		t.Errorf("denial = %s %s %s %s, want %s %s", d.Subject, d.Action, d.Object, d.Outcome, tc.action, tc.object)
	}
}

// keyedAnswer is the answer of a request with an Idempotency-Key.
type keyedAnswer struct {
	code     int
	body     string
	replayed string
}

// answer returns the status and the body for the check of the replay record.
func (a keyedAnswer) answer() headertest.Answer {
	return headertest.Answer{Status: a.code, Header: nil, Body: a.body}
}

// sendKeyed sends a POST of alice with the key.
func (r *rig) sendKeyed(t *testing.T, path, body, key string) keyedAnswer {
	t.Helper()

	rec := r.serve(t, request{
		method: http.MethodPost, path: path, token: "tok-alice", body: body,
		headers: map[string]string{"Idempotency-Key": key},
	})

	return keyedAnswer{code: rec.Code, body: rec.Body.String(), replayed: rec.Header().Get("Idempotent-Replayed")}
}

// TestIdempotencyKeyReplaysTheCreate sends the same create and the same close
// two times with one key. The second answer is the first answer, and the
// store holds one change order.
func TestIdempotencyKeyReplaysTheCreate(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	r.authz.grant("alice", everything()...)

	body := createBody(t, "ws-0", "ws-1")
	first := r.sendKeyed(t, basePath, body, "key-create-1")
	second := r.sendKeyed(t, basePath, body, "key-create-1")

	if first.code != http.StatusCreated || second.code != http.StatusCreated || first.body != second.body ||
		first.replayed != "" || second.replayed != "true" {
		t.Fatalf("answers = %+v, %+v", first, second)
	}

	headertest.CheckRecord(t, "createChangeOrder", first.answer(), second.answer())

	if n := r.store.count(); n != 1 {
		t.Fatalf("store holds %d change orders, want 1", n)
	}

	if other := r.sendKeyed(t, basePath, createBody(t, "ws-2"), "key-create-1"); other.code !=
		http.StatusUnprocessableEntity {
		t.Errorf("another body with the key = %d, want 422", other.code)
	}

	checkKeyedClose(t, r, first.body)
}

// checkKeyedClose sends the same close of the change order of the create
// answer created two times with one key.
func checkKeyedClose(t *testing.T, r *rig, created string) {
	t.Helper()

	var o orderDoc
	if err := json.Unmarshal([]byte(created), &o); err != nil {
		t.Fatalf("decode: %v", err)
	}

	closeBody := fmt.Sprintf(`{"reason":"done","version":%d}`, o.Version)
	path := basePath + "/" + o.ID + "/close"

	c1 := r.sendKeyed(t, path, closeBody, "key-close-1")
	c2 := r.sendKeyed(t, path, closeBody, "key-close-1")

	if c1.code != http.StatusOK || c2.code != http.StatusOK || c1.body != c2.body || c2.replayed != "true" {
		t.Fatalf("close answers = %+v, %+v", c1, c2)
	}

	headertest.CheckRecord(t, "closeChangeOrder", c1.answer(), c2.answer())
}

// TestChangeOrderAnswer checks the answer of a create and a get: the
// revision, the units, the effective idle timeout and the expiry time.
func TestChangeOrderAnswer(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	o := r.create(t, "ws-0", "ws-1")

	if o.State != "planning" || o.Revision.Number != 1 || len(o.Revision.Units) != 2 ||
		o.Revision.Units[0].UnitID != "ws-0" || o.Revision.Units[0].Tool != "OpenTofu" {
		t.Errorf("create answer = %+v", o)
	}

	if o.IdleTimeoutSeconds != 2592000 {
		t.Errorf("idleTimeoutSeconds = %d, want 2592000", o.IdleTimeoutSeconds)
	}

	updated, err := time.Parse(time.RFC3339Nano, o.UpdatedAt)
	if err != nil {
		t.Fatalf("updatedAt %q: %v", o.UpdatedAt, err)
	}

	expires, err := time.Parse(time.RFC3339Nano, o.ExpiresAt)
	if err != nil || !expires.Equal(updated.Add(30*24*time.Hour)) {
		t.Errorf("expiresAt = %q, want 30 days after %q", o.ExpiresAt, o.UpdatedAt)
	}

	rec := r.serve(t, request{
		method: http.MethodGet, path: basePath + "/" + o.ID, token: "tok-alice", body: "",
		headers: nil,
	})
	if rec.Code != http.StatusOK || rec.Header().Get("ETag") != `"v1"` {
		t.Errorf("get = %d, ETag %q", rec.Code, rec.Header().Get("ETag"))
	}
}

// TestCloseAnswer checks the answer of a close, of a close with no reason
// and of a close of a closed change order.
func TestCloseAnswer(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	o := r.create(t, "ws-0")
	path := basePath + "/" + o.ID + "/close"

	send := func(body string) *httptest.ResponseRecorder {
		return r.serve(t, request{method: http.MethodPost, path: path, token: "tok-alice", body: body, headers: nil})
	}

	wantError(t, send(`{"reason":"done","version":7}`), http.StatusConflict, errcode.ChangeOrderConflict)

	rec := send(`{"reason":"done","version":1}`)

	closed := decodeOrder(t, rec)
	if rec.Code != http.StatusOK || closed.State != "closed" || closed.ExpiresAt != "" {
		t.Errorf("close = %d %+v", rec.Code, closed)
	}

	wantError(t, send(`{"reason":"","version":2}`), http.StatusBadRequest, errcode.ChangeOrderReasonRequired)
	wantError(t, send(`{"reason":"again","version":2}`), http.StatusConflict, errcode.ChangeOrderFinished)
}

// errGateStore is a failure of the store of the IP allowlists.
var errGateStore = errors.New("allowlist store down")

// gateCase is one answer of the address gate: its error and the answer that
// the handler must give.
type gateCase struct {
	name   string
	err    error
	status int
	code   string
}

// gateRequest is one request of a caller with no read on the namespace.
type gateRequest struct {
	name, method, path, body string
}

// TestAddressGateRefusesWithNoNamespaceRead proves that a caller without read
// on the namespace, with a grant on the change orders only, is stopped by the
// address gate before any lookup, body decode or idempotency step. A refused
// address gets the same 403 for a change order that exists and for one that
// does not. A gate error fails closed with 500. Each case writes one denial
// entry for the namespace read on the namespace. The address gate asks no
// policy, so the policy refusal of the namespace read does not let the
// request continue.
func TestAddressGateRefusesWithNoNamespaceRead(t *testing.T) {
	t.Parallel()

	gates := []gateCase{
		{
			name: "refused address", err: errors.Join(identity.ErrDenied, ipallow.ErrAddressNotAllowed),
			status: http.StatusForbidden, code: errcode.AccessIPNotAllowed,
		},
		{name: "allowlist store error", err: errGateStore, status: http.StatusInternalServerError, code: ""},
	}

	unknown := basePath + "/cho-aaaaaaaaaaaaaaaaaaaaaaaaaa"
	closeBody := `{"reason":"done","version":1}`
	requests := []gateRequest{
		{"get known change order", http.MethodGet, basePath + "/{id}", ""},
		{"get unknown change order", http.MethodGet, unknown, ""},
		{"list", http.MethodGet, basePath, ""},
		{"create", http.MethodPost, basePath, "{create}"},
		{"close known change order", http.MethodPost, basePath + "/{id}/close", closeBody},
		{"close unknown change order", http.MethodPost, unknown + "/close", closeBody},
	}

	for _, g := range gates {
		for _, q := range requests {
			t.Run(g.name+", "+q.name, func(t *testing.T) {
				t.Parallel()

				checkGateCase(t, g, q)
			})
		}
	}
}

// checkGateCase sends q with the address gate set to fail with g.err, and
// checks the answer, the denial entry and that the service saw no call.
func checkGateCase(t *testing.T, g gateCase, q gateRequest) {
	t.Helper()

	gate := &switchGate{mu: sync.Mutex{}, err: nil, asked: nil}
	r := newRigWithGate(t, gate)
	o := r.create(t, "ws-0")
	r.authz.grant("orders-only",
		string(identity.ActionChangeOrderRead)+" acme", string(identity.ActionChangeOrderAuthor)+" acme")
	gate.fail(g.err)
	before := r.service.seen()

	body := q.body
	if body == "{create}" {
		body = createBody(t, "ws-0")
	}

	rec := r.serve(t, request{
		method: q.method, path: strings.Replace(q.path, "{id}", o.ID, 1),
		token: "tok-orders-only", body: body,
		headers: map[string]string{"Idempotency-Key": "key-" + q.name},
	})

	if rec.Code != g.status {
		t.Errorf("answer = %d %s, want %d", rec.Code, rec.Body, g.status)
	}

	if g.code != "" {
		if d := answerOf(t, rec); d.ErrorCode != g.code {
			t.Errorf("error code = %q (%s), want %q", d.ErrorCode, d.Message, g.code)
		}
	}

	if got := gate.names(); !slices.Equal(got, []string{"acme"}) {
		t.Errorf("the gate checked the namespaces %q, want only the namespace in the path %q", got, "acme")
	}

	checkNamespaceReadDenial(t, r.audit.denials(), refusal.ReasonFor(g.err))

	if n := r.service.seen(); n != before {
		t.Errorf("the service saw %d calls of a refused request, want 0", n-before)
	}
}

// checkNamespaceReadDenial checks that denials holds one entry, for the
// namespace read on the namespace acme. Its reason starts with reason and
// then names the route.
func checkNamespaceReadDenial(t *testing.T, denials []audit.Entry, reason string) {
	t.Helper()

	if len(denials) != 1 {
		t.Fatalf("%d denial entries, want 1", len(denials))
	}

	d := denials[0]
	wantObject := identity.NamespaceObject("acme").String()

	if d.Action != string(identity.ActionNamespaceRead) || d.Object != wantObject ||
		!strings.HasPrefix(d.Reason, reason+" on ") {
		t.Errorf("denial = %s %s %q, want %s %s %q",
			d.Action, d.Object, d.Reason, identity.ActionNamespaceRead, wantObject, reason+" on ...")
	}
}

// TestAddressRefusedBeforeLookup sends requests of a caller whose client
// address is outside the IP allowlist. Each one is refused with the
// allowlist code before a lookup, so an unknown namespace and an unknown
// change order answer as a known one, and each refusal writes a denial
// entry.
func TestAddressRefusedBeforeLookup(t *testing.T) {
	t.Parallel()

	paths := map[string]string{
		"known namespace":      basePath,
		"unknown namespace":    "/api/dustpan/v1/namespaces/nowhere/change-orders",
		"known change order":   basePath + "/{id}",
		"unknown change order": basePath + "/cho-aaaaaaaaaaaaaaaaaaaaaaaaaa",
	}

	for name, path := range paths {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t)
			o := r.create(t, "ws-0")
			r.authz.grant(offsiteSubject, everything()...)
			before := r.service.seen()

			rec := r.serve(t, request{
				method: http.MethodGet, path: strings.Replace(path, "{id}", o.ID, 1),
				token: "tok-" + offsiteSubject, body: "", headers: nil,
			})
			d := answerOf(t, rec)

			if rec.Code != http.StatusForbidden || d.ErrorCode != errcode.AccessIPNotAllowed {
				t.Errorf("answer = %d %q (%s), want 403 %q", rec.Code, d.ErrorCode, d.Message,
					errcode.AccessIPNotAllowed)
			}

			if n := len(r.audit.denials()); n != 1 {
				t.Errorf("%d denial entries, want 1", n)
			}

			if n := r.service.seen(); n != before {
				t.Errorf("the service saw %d calls of a refused request, want 0", n-before)
			}
		})
	}
}
