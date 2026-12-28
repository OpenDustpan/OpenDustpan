package selfservice_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	selfserviceapi "opendustpan.org/opendustpan/internal/api/selfservice"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// collections has the collections databases and secret of namespace-a.
type collections struct{}

func (collections) CollectionName(_ context.Context, ns namespace.Name, id string) (collection.Name, error) {
	names := map[string]collection.Name{"col-databases": "databases", "col-secret": "secret"}
	if name, ok := names[id]; ok && ns == "namespace-a" {
		return name, nil
	}

	return "", collection.ErrNotFound
}

// versionAnswer is the part of a version description that these tests read.
type versionAnswer struct {
	CollectionID   string          `json:"collectionID"`
	CollectionName string          `json:"collectionName"`
	Warnings       []warningAnswer `json:"warnings"`
}

type warningAnswer struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
}

// send sends one request to the handler and returns its answer.
func send(t *testing.T, env *testEnv, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()

	r := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer token-a")
	r.Header.Set("If-Match", `"1"`)

	w := httptest.NewRecorder()
	env.handler.ServeHTTP(w, r)

	return w
}

// publishWith stores a draft with the collection id, and returns the answer
// of its publish.
func publishWith(t *testing.T, env *testEnv, id string) *httptest.ResponseRecorder {
	t.Helper()

	draft := strings.Replace(draftJSON, `"schemaVersion": 1,`, `"schemaVersion": 1, "collectionID": "`+id+`",`, 1)
	if w := send(t, env, http.MethodPut, testDraftPath, draft); w.Code != http.StatusOK {
		t.Fatalf("write draft = %d %s", w.Code, w.Body.String())
	}

	return send(t, env, http.MethodPost, testVersionsPath, `{"draftVersion": 2}`)
}

func decodeVersion(t *testing.T, w *httptest.ResponseRecorder, status int) versionAnswer {
	t.Helper()

	var out versionAnswer
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != status {
		t.Fatalf("answer = %d %s, %v, want %d", w.Code, w.Body.String(), err, status)
	}

	return out
}

// TestPublishShowsTheCollection proves that the answer of a publish gives the ID
// and the name of the collection.
func TestPublishShowsTheCollection(t *testing.T) {
	t.Parallel()

	env := newEnv(t, append(allActions(), identity.ActionCollectionRead))

	got := decodeVersion(t, publishWith(t, env, "col-databases"), http.StatusCreated)
	if got.CollectionID != "col-databases" || got.CollectionName != "databases" || len(got.Warnings) != 0 {
		t.Fatalf("publish = %+v, want the collection databases and no warning", got)
	}
}

// TestVersionShowsAReadableCollection proves that a read of a version names the
// collection only to a caller who can read it. The ID is in the blueprint, so
// each reader of the blueprint gets it.
func TestVersionShowsAReadableCollection(t *testing.T) {
	t.Parallel()

	for id, name := range map[string]string{"col-databases": "databases", "col-secret": "", "col-gone": ""} {
		env := newEnv(t, append(readActions(), identity.ActionCollectionRead))
		for key, v := range env.store.versions {
			v.Blueprint.CollectionID = id
			env.store.versions[key] = v
		}

		got := decodeVersion(t, send(t, env, http.MethodGet, testVersionPath, ""), http.StatusOK)
		if got.CollectionID != id || got.CollectionName != name || len(got.Warnings) != 0 {
			t.Errorf("version with the collection %s = %+v, want the name %q", id, got, name)
		}
	}
}

// TestPublishHidesACollection proves that the answers for a collection that the
// author cannot read and for one that does not exist are equal. The audit log
// tells them apart.
func TestPublishHidesACollection(t *testing.T) {
	t.Parallel()

	answers := make([]string, 0, 2)

	for _, tc := range []struct {
		id      string
		outcome audit.Outcome
	}{{"col-secret", audit.OutcomeDenied}, {"col-gone", audit.OutcomeFailure}} {
		env := newEnv(t, append(allActions(), identity.ActionCollectionRead))
		w := publishWith(t, env, tc.id)

		var result struct {
			ErrorCode string `json:"errorCode"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != http.StatusBadRequest ||
			result.ErrorCode != errcode.SelfServiceBlueprintCollection {
			t.Fatalf("publish(%s) = %d %s, %v", tc.id, w.Code, w.Body.String(), err)
		}

		answers = append(answers, w.Body.String())

		if !slices.ContainsFunc(env.audit.entries, func(e audit.Entry) bool { return e.Outcome == tc.outcome }) {
			t.Errorf("publish(%s) wrote no entry with the outcome %s", tc.id, tc.outcome)
		}
	}

	if answers[0] != answers[1] {
		t.Fatalf("the answers differ: %s and %s", answers[0], answers[1])
	}
}

// TestVersionWithNoCollectionWarns proves that each description of a version
// with no collection says that a request cannot make a unit from it.
func TestVersionWithNoCollectionWarns(t *testing.T) {
	t.Parallel()

	env := newEnv(t, readActions())

	got := decodeVersion(t, send(t, env, http.MethodGet, testVersionPath, ""), http.StatusOK)
	if got.CollectionID != "" || got.CollectionName != "" || len(got.Warnings) != 1 ||
		got.Warnings[0].Kind != "no-collection" || !strings.Contains(got.Warnings[0].Message, "collectionID") {
		t.Fatalf("version = %+v, want the warning no-collection", got)
	}
}

// TestCollectionObjects proves that the adapter checks a collection on itself,
// and refuses an object that is not a collection of the named namespace.
func TestCollectionObjects(t *testing.T) {
	t.Parallel()

	adapter := selfserviceapi.NewNamespaceAuthorizer(&authorizer{grants: map[namespace.Name][]identity.Action{
		"namespace-a": {identity.ActionCollectionRead}, "namespace-b": {identity.ActionCollectionRead},
	}})

	for _, tc := range []struct {
		name string
		unit identity.Object
		kind selfservice.ObjectKind
		want error
	}{
		{"the collection", identity.CollectionObject("namespace-a", "databases"), selfservice.ObjectCollection, nil},
		{
			"another collection", identity.CollectionObject("namespace-a", "secret"),
			selfservice.ObjectCollection, identity.ErrDenied,
		},
		{
			"a collection of another namespace", identity.CollectionObject("namespace-b", "databases"),
			selfservice.ObjectCollection, identity.ErrDenied,
		},
		{
			"a namespace as a collection", identity.NamespaceObject("namespace-a"),
			selfservice.ObjectCollection, identity.ErrDenied,
		},
		{
			"a collection as a principal", identity.CollectionObject("namespace-a", "databases"),
			selfservice.ObjectPrincipal, identity.ErrDenied,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := adapter.Authorize(t.Context(), testPrincipal(), identity.ActionCollectionRead, selfservice.Object{
				Unit: tc.unit, Kind: tc.kind, Namespace: "namespace-a", Blueprint: "",
			})
			if !errors.Is(err, tc.want) {
				t.Fatalf("Authorize() = %v, want %v", err, tc.want)
			}
		})
	}
}
