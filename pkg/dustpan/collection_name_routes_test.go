package dustpan_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/dustpan"
)

// newCollectionServer returns a server with the namespace acme. The requests of
// its tests come from the console session of a person, because the bootstrap
// administrator passes the authorization with no read of the collection.
func newCollectionServer(t *testing.T) *dustpan.Server {
	t.Helper()

	p := newPorts(t)

	opts := append(fullServerOptions(t, p.st, p.blobs, p.authn), moduleOptions(t, p.st)...)
	opts = append(opts, signInOptions(t, p.st)...)

	srv, err := dustpan.NewServer(opts...)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	registerServer(srv, p.st, nil)

	code, body := ask(t, srv, consolePerson, "POST /api/server/namespaces", `{"name":"acme"}`)
	if code != http.StatusCreated {
		t.Fatalf("make the namespace = %d %s", code, body)
	}

	return srv
}

// ask sends a request, "<method> <path>", from the console session of the
// person, and returns the status and the body of the answer.
func ask(t *testing.T, srv *dustpan.Server, person, request, body string) (int, string) {
	t.Helper()

	method, path, _ := strings.Cut(request, " ")
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	addConsole(t, srv, req, person)

	rec := httptest.NewRecorder()
	srv.UngatedHandler().ServeHTTP(rec, req)

	return rec.Code, rec.Body.String()
}

// TestInvalidCollectionNameIsABadRequest names collections that no collection
// can have, in the path of each route that authorizes one and in the object of
// the access question. Each answer is 400 and not an internal error.
func TestInvalidCollectionNameIsABadRequest(t *testing.T) {
	t.Parallel()

	srv := newCollectionServer(t)

	names := map[string]string{
		"too short":              "zz",
		"too long":               strings.Repeat("a", 41),
		"a separator at the end": "web-",
		"a dot":                  "a.b.c",
		"an encoded slash":       "web%2Fprod",
		"an encoded line break":  "web%0Aprod",
		"not ASCII":              "caf%C3%A9",
	}

	for what, name := range names {
		for _, request := range []string{
			"GET /api/server/namespaces/acme/collections/" + name + "/grants",
			"POST /api/server/namespaces/acme/collections/" + name + "/grants",
			"DELETE /api/server/namespaces/acme/collections/" + name + "/grants/grt-aaaaaaaaaaaaaaaaaaaa",
			"GET /api/dustpan/v1/namespaces/acme/collections/" + name + "/access-review",
			"GET /api/dustpan/v1/me/access?object=acme/" + name,
		} {
			code, body := ask(t, srv, consolePerson, request, `{}`)
			if code != http.StatusBadRequest || !strings.Contains(body, `"request.invalid-object"`) {
				t.Errorf("%s: %s = %d %s, want 400 with request.invalid-object", what, request, code, body)
			}
		}
	}
}

// TestUnknownCollectionLooksLikeAForbiddenOne proves that a person with no
// access gets the same answer for a collection that exists and for one that
// does not. The administrator, who may know it, gets 404.
func TestUnknownCollectionLooksLikeAForbiddenOne(t *testing.T) {
	t.Parallel()

	srv := newCollectionServer(t)

	code, body := ask(t, srv, consolePerson, "POST /api/server/principals", `{"subject":"nobody","kind":"person"}`)
	if code != http.StatusCreated {
		t.Fatalf("make the person = %d %s", code, body)
	}

	nobody := idOf(t, body)

	for _, suffix := range []string{"GET %s/grants", "POST %s/grants", "DELETE %s/grants/grt-aaaaaaaaaaaaaaaaaaaa"} {
		request := func(name string) string {
			return strings.Replace(suffix, "%s", "/api/server/namespaces/acme/collections/"+name, 1)
		}

		known, knownBody := ask(t, srv, nobody, request("default"), `{}`)
		unknown, unknownBody := ask(t, srv, nobody, request("missing"), `{}`)

		if known != http.StatusForbidden || unknown != known || unknownBody != knownBody {
			t.Errorf("%s: a known collection = %d %s, an unknown one = %d %s, want the same 403",
				suffix, known, knownBody, unknown, unknownBody)
		}
	}

	code, body = ask(t, srv, consolePerson, "GET /api/server/namespaces/acme/collections/missing/grants", "")
	if code != http.StatusNotFound {
		t.Errorf("the administrator = %d %s, want 404", code, body)
	}
}

// idOf returns the ID of the object in the answer body.
func idOf(t *testing.T, body string) string {
	t.Helper()

	var made struct {
		ID string `json:"id"`
	}

	if err := json.Unmarshal([]byte(body), &made); err != nil || made.ID == "" {
		t.Fatalf("no ID in %s: %v", body, err)
	}

	return made.ID
}

// TestGrantOnACollectionWithASpace gives, lists and ends a grant on a
// collection with a space in its name, which the rules of a name allow.
func TestGrantOnACollectionWithASpace(t *testing.T) {
	t.Parallel()

	const grants = "/api/server/namespaces/acme/collections/Team%20One/grants"

	srv := newCollectionServer(t)

	code, body := ask(t, srv, consolePerson,
		"POST /api/dustpan/v1/namespaces/acme/collections", `{"name":"Team One"}`)
	if code != http.StatusCreated {
		t.Fatalf("make the collection = %d %s", code, body)
	}

	grant := `{"subject":"principal:` + consolePerson + `","role":"` + access.RoleViewer + `"}`

	code, body = ask(t, srv, consolePerson, "POST "+grants, grant)
	if code != http.StatusCreated {
		t.Fatalf("grant = %d %s, want 201", code, body)
	}

	id := idOf(t, body)

	code, body = ask(t, srv, consolePerson, "GET "+grants, "")
	if code != http.StatusOK || !strings.Contains(body, id) {
		t.Errorf("list = %d %s, want 200 with the grant %s", code, body, id)
	}

	code, body = ask(t, srv, consolePerson, "DELETE "+grants+"/"+id, "")
	if code != http.StatusNoContent {
		t.Errorf("revoke = %d %s, want 204", code, body)
	}
}
