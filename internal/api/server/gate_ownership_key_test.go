package server_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// keyedGate sends each request of a handler with an Idempotency-Key. An empty
// key sends no header.
type keyedGate struct {
	h   http.Handler
	key string
}

func (k keyedGate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if k.key != "" {
		r.Header.Set("Idempotency-Key", k.key)
	}

	k.h.ServeHTTP(w, r)
}

// revocableGates is an authorizer whose grants end when revoked is set.
type revocableGates struct {
	gateAuthorizer

	revoked *atomic.Bool
}

func (a revocableGates) Authorize(
	ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	if a.revoked.Load() {
		return identity.ErrDenied
	}

	return a.gateAuthorizer.Authorize(ctx, p, action, obj)
}

// ownershipKeyEnv is a gateEnv with grants that a test can end.
type ownershipKeyEnv struct {
	gateEnv

	revoked *atomic.Bool
	item    string
}

func newOwnershipKeyEnv(t *testing.T) ownershipKeyEnv {
	t.Helper()

	revoked := new(atomic.Bool)

	return ownershipKeyEnv{
		gateEnv: newGateEnv(t, revocableGates{gateAuthorizer: adminGates(), revoked: revoked}),
		revoked: revoked, item: gateBase + "acme/ownership-rules/net",
	}
}

// send sends a write of the rule with key and wants the status.
func (e ownershipKeyEnv) send(t *testing.T, key string, c gateCall, want int) *httptest.ResponseRecorder {
	t.Helper()

	rec := serveGate(t, keyedGate{h: e, key: key}, e.itemCall(c))
	wantStatus(t, rec, want)

	return rec
}

// itemCall returns c with the path of the rule.
func (e ownershipKeyEnv) itemCall(c gateCall) gateCall {
	c.target = e.item

	return c
}

// changes returns the number of successful writes in the audit log.
func (e ownershipKeyEnv) changes(t *testing.T) int {
	t.Helper()

	n := 0

	entries := listNamespaceEntries(t, e.env.store, "acme")
	for i := range entries {
		if entries[i].Outcome == audit.OutcomeSuccess {
			n++
		}
	}

	return n
}

// wantReplayOf checks that again is the stored answer first.
func wantReplayOf(t *testing.T, first, again *httptest.ResponseRecorder) {
	t.Helper()

	if again.Code != first.Code || again.Body.String() != first.Body.String() ||
		again.Header().Get("ETag") != first.Header().Get("ETag") || !replayed(again) || replayed(first) {
		t.Errorf("repeat = %d %q ETag %q replayed %t, want a replay of %d %q ETag %q",
			again.Code, again.Body.String(), again.Header().Get("ETag"), replayed(again),
			first.Code, first.Body.String(), first.Header().Get("ETag"))
	}
}

func replayed(rec *httptest.ResponseRecorder) bool {
	return rec.Header().Get("Idempotent-Replayed") == "true"
}

// TestOwnershipRuleKeyReplaysASet proves that a repeat of a set answers the
// stored answer and writes one time, also after the rule changed.
func TestOwnershipRuleKeyReplaysASet(t *testing.T) {
	t.Parallel()

	e := newOwnershipKeyEnv(t)

	created := e.send(t, "create", gateCall{http.MethodPut, "", ownersDoc, ""}, http.StatusOK)
	checkCreatedOwners(t, created)
	wantReplayOf(t, created, e.send(t, "create", gateCall{http.MethodPut, "", ownersDoc, ""}, http.StatusOK))

	// A window makes the member enforced true, so a difference of it shows.
	update := strings.Replace(ownersWith("enforce", neverEntry), "{", `{"freshAuthSeconds":300,`, 1)

	replaced := e.send(t, "replace", gateCall{http.MethodPut, "", update, `"1"`}, http.StatusOK)
	wantReplayOf(t, replaced, e.send(t, "replace", gateCall{http.MethodPut, "", update, `"1"`}, http.StatusOK))
	wantReplayOf(t, created, e.send(t, "create", gateCall{http.MethodPut, "", ownersDoc, ""}, http.StatusOK))

	if n := e.changes(t); n != 2 {
		t.Errorf("audit entries of the writes = %d, want 2", n)
	}

	checkStoredOwners(t, e, 2)
}

// TestOwnershipRuleKeyReplaysADelete proves that a repeat of a delete answers
// 204 and does not delete a rule that was made again with the same version.
func TestOwnershipRuleKeyReplaysADelete(t *testing.T) {
	t.Parallel()

	e := newOwnershipKeyEnv(t)

	// A refused delete stores no answer, so the key is free after it.
	e.send(t, "delete", gateCall{http.MethodDelete, "", "", `"1"`}, http.StatusNotFound)
	e.send(t, "", gateCall{http.MethodPut, "", ownersDoc, ""}, http.StatusOK)

	deleted := e.send(t, "delete", gateCall{http.MethodDelete, "", "", `"1"`}, http.StatusNoContent)

	e.send(t, "", gateCall{http.MethodPut, "", ownersDoc, ""}, http.StatusOK)
	wantReplayOf(t, deleted, e.send(t, "delete", gateCall{http.MethodDelete, "", "", `"1"`}, http.StatusNoContent))
	checkStoredOwners(t, e, 1)

	if n := e.changes(t); n != 3 {
		t.Errorf("audit entries of the writes = %d, want 3", n)
	}
}

// TestOwnershipRuleKeyReplayChecksTheAuthorization proves that a caller who
// lost the action gets 403 and not the stored answer.
func TestOwnershipRuleKeyReplayChecksTheAuthorization(t *testing.T) {
	t.Parallel()

	cases := map[string]gateCall{
		"set":    {http.MethodPut, "", ownersDoc, `"1"`},
		"delete": {http.MethodDelete, "", "", `"1"`},
	}

	for name, call := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newOwnershipKeyEnv(t)
			e.send(t, "", gateCall{http.MethodPut, "", ownersDoc, ""}, http.StatusOK)

			first := serveGate(t, keyedGate{h: e, key: "k"}, e.itemCall(call))
			if first.Code >= http.StatusMultipleChoices {
				t.Fatalf("first request = %d %s, want 2xx", first.Code, first.Body.String())
			}

			e.revoked.Store(true)

			again := e.send(t, "k", call, http.StatusForbidden)
			wantCode(t, again, errcode.AccessDenied)

			if replayed(again) {
				t.Error("the refusal is marked as a replay")
			}

			e.revoked.Store(false)

			wantReplayOf(t, first, serveGate(t, keyedGate{h: e, key: "k"},
				e.itemCall(call)))
		})
	}
}

// TestOwnershipRuleKeyOfAnotherRequest proves that one key names one request
// of one caller.
func TestOwnershipRuleKeyOfAnotherRequest(t *testing.T) {
	t.Parallel()

	e := newOwnershipKeyEnv(t)
	e.send(t, "k", gateCall{http.MethodPut, "", ownersDoc, ""}, http.StatusOK)

	reused := errcode.RequestIdempotencyKeyReused

	wantCode(
		t,
		e.send(
			t,
			"k",
			gateCall{http.MethodPut, "", ownersWith("evaluate", neverEntry), ""},
			http.StatusUnprocessableEntity,
		),
		reused,
	)
	wantCode(t, e.send(t, "k", gateCall{http.MethodPut, "", ownersDoc, `"1"`}, http.StatusUnprocessableEntity), reused)

	// The access token is another principal. Its request is a new one, so the
	// server refuses it as a replace with no version.
	other := serveGate(t, keyedGate{h: e.env.handler, key: "k"}, gateCall{http.MethodPut, e.item, ownersDoc, ""})
	wantStatus(t, other, http.StatusPreconditionRequired)

	checkOwnershipKeyRefusals(t, e)
	wantCode(t, e.send(t, "k\u00e9", gateCall{http.MethodPut, "", ownersDoc, ""}, http.StatusBadRequest),
		errcode.RequestIdempotencyKeyInvalid)
	checkStoredOwners(t, e, 1)

	if n := e.changes(t); n != 1 {
		t.Errorf("audit entries of the writes = %d, want 1", n)
	}
}

// checkOwnershipKeyRefusals checks that each refused key of acme has an entry that
// names the rule.
func checkOwnershipKeyRefusals(t *testing.T, e ownershipKeyEnv) {
	t.Helper()

	const want = string(errcode.RequestIdempotencyKeyReused) + ": ownership rule namespace/acme/net"

	refused := 0

	entries := listNamespaceEntries(t, e.env.store, "acme")
	for i := range entries {
		if entries[i].Reason == want {
			refused++
		}
	}

	if refused != 2 {
		t.Errorf("entries with the reason %q = %d, want 2", want, refused)
	}
}

// TestOwnershipRuleKeyWithNoRecords proves that a server that keeps no answers
// refuses the header and stores no rule.
func TestOwnershipRuleKeyWithNoRecords(t *testing.T) {
	t.Parallel()

	g := newGateEnvKeys(t, adminGates(), false)
	item := gateBase + "acme/ownership-rules/net"

	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		rec := serveGate(t, keyedGate{h: g, key: "k"}, gateCall{method, item, ownersDoc, ""})
		wantStatus(t, rec, http.StatusBadRequest)
		wantCode(t, rec, errcode.RequestIdempotencyKeyUnavailable)
	}

	wantStatus(t, serveGate(t, g, gateCall{http.MethodGet, item, "", ""}), http.StatusNotFound)
}
