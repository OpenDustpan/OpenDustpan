package server_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	denials "opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/store/sqlite"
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

const packInstall = "acme/gate-packs/change-plan/install"

func installPack(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
	t.Helper()
	return serveGate(t, h, gateCall{http.MethodPost, gateBase + packInstall, "", ""})
}

// packEntries returns the entries of the gate writes and refusals in acme.
func packEntries(t *testing.T, st *sqlite.Store) []audit.Entry {
	t.Helper()
	return entriesOf(t, st, "acme", func(e *audit.Entry) bool {
		return e.Action == string(identity.ActionNamespaceManageGates) ||
			strings.HasSuffix(e.Object, "/gates/require-plan")
	})
}

// TestInstallGatePack installs with an access token, which never gives a fresh
// sign-in.
func TestInstallGatePack(t *testing.T) {
	t.Parallel()
	st, h := newGateHandler(t, adminGates())

	rec := installPack(t, h)
	wantStatus(t, rec, http.StatusCreated)
	body := rec.Body.String()
	for _, want := range []string{
		`"pack":{"id":"change-plan","version":1,`, `"id":"require-plan"`, `"mode":"evaluate"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("answer = %s, want %s", body, want)
		}
	}

	stored := serveGate(t, h, gateCall{http.MethodGet, gateBase + "acme/gates/require-plan", "", ""})
	wantStatus(t, stored, http.StatusOK)
	if !strings.Contains(stored.Body.String(), `"mode":"evaluate"`) {
		t.Fatalf("stored gate = %s, want evaluate mode", stored.Body)
	}
	entries := packEntries(t, st)
	if len(entries) != 1 || entries[0].Outcome != audit.OutcomeSuccess ||
		entries[0].Reason != "installed from starter pack change-plan version 1" || entries[0].Subject == "" {
		t.Fatalf("entries = %+v, want one that names the caller, the pack and the version", entries)
	}
	wantStatus(t, serveGate(t, h, gateCall{http.MethodGet, gateBase + "beta/gates/require-plan", "", ""}),
		http.StatusForbidden)
}

func TestInstallGatePackOnlyAdds(t *testing.T) {
	t.Parallel()
	st, h := newGateHandler(t, adminGates())
	path := gateBase + "acme/gates/require-plan"
	const own = `{"decisionPoint":"change.planned","condition":"context.plan.available","unless":"",` +
		`"outcome":"warn","message":"mine","mode":"enforce","onError":"fail","final":false}`
	wantStatus(t, serveGate(t, h, gateCall{http.MethodPut, path, own, ""}), http.StatusOK)

	rec := installPack(t, h)
	wantStatus(t, rec, http.StatusConflict)
	wantCode(t, rec, errcode.GateVersionConflict)
	if !strings.Contains(rec.Body.String(), "require-plan") {
		t.Fatalf("answer = %s, want the ID of the gate", rec.Body)
	}
	if got := serveGate(t, h, gateCall{http.MethodGet, path, "", ""}).Body.String(); !strings.Contains(got, `"mine"`) {
		t.Fatalf("gate = %s, want it unchanged", got)
	}
	if denied := deniedPackReasons(t, st); !slices.Equal(denied, []string{errcode.GateVersionConflict}) {
		t.Fatalf("refusals in the audit log = %v, want one conflict", denied)
	}

	// After a delete, the pack installs again.
	wantStatus(t, serveGate(t, h, gateCall{http.MethodDelete, path, "", `"1"`}), http.StatusNoContent)
	wantStatus(t, installPack(t, h), http.StatusCreated)
}

func TestInstallGatePackAtTheSameTime(t *testing.T) {
	t.Parallel()
	_, h := newGateHandler(t, adminGates())
	const callers = 4
	codes := make([]int, callers)
	var wg sync.WaitGroup
	for i := range callers {
		wg.Go(func() { codes[i] = installPack(t, h).Code })
	}
	wg.Wait()
	slices.Sort(codes)
	if !slices.Equal(codes, []int{http.StatusCreated, http.StatusConflict, http.StatusConflict, http.StatusConflict}) {
		t.Fatalf("statuses = %v, want one install and three conflicts", codes)
	}
}

func TestInstallGatePackRefusals(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		allow  identity.Authorizer
		target string
		want   int
	}{
		"read grant only": {
			gateAuthorizer{allow: map[identity.Action]namespace.Name{identity.ActionNamespaceReadGates: "acme"}},
			packInstall, http.StatusForbidden,
		},
		"another namespace": {adminGates(), "beta/gate-packs/change-plan/install", http.StatusForbidden},
		"unknown namespace": {adminGates(), "absent/gate-packs/change-plan/install", http.StatusForbidden},
		"unknown pack":      {adminGates(), "acme/gate-packs/other/install", http.StatusNotFound},
		"pack in a path":    {adminGates(), "acme/gate-packs/..%2Fchange-plan/install", http.StatusNotFound},
		"bad namespace":     {adminGates(), "a%20b/gate-packs/change-plan/install", http.StatusBadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			swap := newSwapGates(adminGates())
			_, h := newGateHandler(t, swap)
			swap.set(tc.allow)
			rec := serveGate(t, h, gateCall{http.MethodPost, gateBase + tc.target, "", ""})
			wantStatus(t, rec, tc.want)
			if strings.Contains(rec.Body.String(), "%2F") || strings.Contains(rec.Body.String(), "..") {
				t.Fatalf("answer = %s, want no text of the request", rec.Body)
			}
			swap.set(adminGates())
			list := serveGate(t, h, gateCall{http.MethodGet, gateBase + "acme/gates", "", ""})
			wantStatus(t, list, http.StatusOK)
			if strings.Contains(list.Body.String(), "require-plan") {
				t.Fatal("a refused install made a gate")
			}
		})
	}
}

// deniedPackReasons returns the reason of each denied gate write in acme.
func deniedPackReasons(t *testing.T, st *sqlite.Store) []string {
	t.Helper()
	var out []string
	entries := packEntries(t, st)
	for i := range entries {
		if entries[i].Outcome == audit.OutcomeDenied {
			out = append(out, entries[i].Reason)
		}
	}
	return out
}

// TestInstallGatePackWithASession installs from the console, whose audit entry
// also holds the session. The sign-in is old, because an install does not ask
// for a recent one. A request with no CSRF value is refused.
func TestInstallGatePackWithASession(t *testing.T) {
	t.Parallel()
	e := newSignInEnv(t, true)
	stale := e.staleSession(t)
	target := gateBase + testNamespace + "/gate-packs/change-plan/install"

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, target, http.NoBody)
	req.AddCookie(stale)
	forged := httptest.NewRecorder()
	e.handler.ServeHTTP(forged, req)
	wantStatus(t, forged, http.StatusForbidden)

	wantStatus(t, e.postWithSession(t, stale, target, ""), http.StatusCreated)
}

func TestInstallGatePackRefusesABody(t *testing.T) {
	t.Parallel()
	st, h := newGateHandler(t, adminGates())
	for _, body := range []string{`{"mode":"enforce"}`, `{}`, " "} {
		rec := serveGate(t, h, gateCall{http.MethodPost, gateBase + packInstall, body, ""})
		wantStatus(t, rec, http.StatusBadRequest)
	}
	if got := deniedPackReasons(t, st); len(got) != 3 {
		t.Fatalf("refusals in the audit log = %v, want 3", got)
	}
	wantStatus(t, installPack(t, h), http.StatusCreated)
}

// TestInstallGatePackUnderAFinalGate has a final gate of the installation with
// the ID of the pack gate. The answer must not tell the caller to delete a gate
// that the namespace does not have.
func TestInstallGatePackUnderAFinalGate(t *testing.T) {
	t.Parallel()
	st, h := newGateHandler(t, adminGatesAndInstallation())
	const final = `{"decisionPoint":"change.planned","condition":"context.plan.available","unless":"",` +
		`"outcome":"warn","message":"wide","mode":"evaluate","onError":"fail","final":true}`
	wantStatus(t, serveGate(t, h, gateCall{http.MethodPut, installationBase + "/gates/require-plan", final, ""}),
		http.StatusOK)

	rec := installPack(t, h)
	wantStatus(t, rec, http.StatusConflict)
	wantCode(t, rec, errcode.GateFinal)
	if got := deniedPackReasons(t, st); !slices.Equal(got, []string{errcode.GateFinal}) {
		t.Fatalf("refusals in the audit log = %v, want one", got)
	}
}
