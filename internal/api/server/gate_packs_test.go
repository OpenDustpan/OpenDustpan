package server_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	denials "opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

func TestListGatePacks(t *testing.T) {
	t.Parallel()
	swap := newSwapGates(adminGates())
	st, h := newGateHandler(t, swap)
	read := identity.ActionNamespaceReadGates
	swap.set(gateAuthorizer{allow: map[identity.Action]namespace.Name{read: "acme"}})
	list := func(ns string) *httptest.ResponseRecorder {
		return serveGate(t, h, gateCall{http.MethodGet, gateBase + ns + "/gate-packs", "", ""})
	}
	rec := list("acme")
	wantStatus(t, rec, http.StatusOK)
	const want = `{"packs":[{"id":"change-plan","version":1,"framework":"designed against SOC 2 CC8.1"}]}`
	if strings.TrimSpace(rec.Body.String()) != want {
		t.Fatal("unexpected pack metadata")
	}
	swap.set(gateAuthorizer{allow: map[identity.Action]namespace.Name{read: "beta"}})
	denied := list("acme")
	wantStatus(t, denied, http.StatusForbidden)
	missing := list("absent")
	wantStatus(t, missing, http.StatusForbidden)
	if denied.Body.String() != missing.Body.String() || strings.Contains(denied.Body.String(), "change-plan") {
		t.Fatal("denial disclosed namespace or pack information")
	}
	entries := entriesOf(t, st, "acme", func(e *audit.Entry) bool { return e.Action == string(read) })
	if len(entries) != 1 || entries[0].Outcome != audit.OutcomeDenied ||
		entries[0].Reason != denials.ReasonPolicy+" on GET /api/dustpan/v1/namespaces/{namespace}/gate-packs" {
		t.Fatal("want one policy denial in acme")
	}
}

func TestGatePackFailedAuthorization(t *testing.T) {
	t.Parallel()
	swap := newSwapGates(adminGates())
	st, h := newGateHandler(t, swap)
	swap.set(failingGates{})
	rec := serveGate(t, h, gateCall{http.MethodGet, gateBase + "acme/gate-packs?probe=hidden-query", "", ""})
	wantStatus(t, rec, http.StatusInternalServerError)
	entries := entriesOf(
		t,
		st,
		"acme",
		// The check of the address fails first, and it names the read of the
		// namespace.
		func(e *audit.Entry) bool { return e.Action == string(identity.ActionNamespaceRead) },
	)
	const reason = denials.ReasonFailed + " on GET /api/dustpan/v1/namespaces/{namespace}/gate-packs"
	if len(entries) != 1 || entries[0].Reason != reason || entries[0].Outcome != audit.OutcomeDenied ||
		len(entries[0].Changes) != 0 {
		t.Fatal("want one authorization failure in acme")
	}
	for _, canary := range []string{"hidden-query", "grant store", "change-plan", "framework", "require-plan", "packs"} {
		if strings.Contains(rec.Body.String(), canary) {
			t.Fatalf("failure disclosed %q", canary)
		}
	}
}

func TestGatePackBoundary(t *testing.T) {
	t.Parallel()
	_, h := newGateHandler(t, adminGates())
	path := gateBase + "acme/gate-packs"
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
	req.RemoteAddr = ipTestRemote
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	wantStatus(t, rec, http.StatusUnauthorized)
	wantStatus(
		t,
		serveGate(t, h, gateCall{http.MethodGet, gateBase + "a%20b/gate-packs", "", ""}),
		http.StatusBadRequest,
	)
	wantStatus(t, serveGate(t, h, gateCall{http.MethodPost, path, "", ""}), http.StatusMethodNotAllowed)
	wantStatus(t, serveGate(t, h, gateCall{http.MethodGet, gateBase + "acme/gates/packs", "", ""}), http.StatusNotFound)
}
