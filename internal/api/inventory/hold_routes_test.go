package inventory_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	apiinventory "opendustpan.org/opendustpan/internal/api/inventory"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/session"
)

const holdURL = "/api/dustpan/v1/namespaces/acme/units/ws-1/change-hold"

func registeredHolds(t *testing.T, h *apiinventory.Handler, log *testAudit, svc *releaseStub) *apiinventory.Handler {
	t.Helper()
	api, err := h.HoldAPI(&previewStore{calls: 0}, log, svc)
	if err != nil {
		t.Fatal(err)
	}
	return api
}

func postHold(t *testing.T, api http.Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, holdURL+"/release", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer test-token")
	w := httptest.NewRecorder()
	api.ServeHTTP(w, r)
	return w
}

func TestHoldRouteDescription(t *testing.T) {
	t.Parallel()
	log := newTestAudit()
	h := newReleaseHandler(t, wrongIDReader{Reader: nil, row: releaseUnit()}, "", log)
	var svc releaseStub
	original := h.RegisteredPatterns()
	api := registeredHolds(t, h, log, &svc)
	const path = "/api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/change-hold"
	patterns := []string{"GET " + path, "POST " + path + "/release"}
	if !slices.Equal(api.RegisteredPatterns(), append(original, patterns...)) {
		t.Fatal("wrong routes")
	}
	for _, p := range patterns {
		if slices.Contains(original, p) {
			t.Fatal("default mux unexpectedly serves hold routes")
		}
	}
	ops := holdOperations(api, patterns)
	if len(ops) != 2 {
		t.Fatal("expected one preview and one release")
	}
	for i, op := range ops {
		if op.Public || op.IdempotencyKey != (op.Method == http.MethodPost) ||
			apidesc.Pattern(op.Method, op.Path) != patterns[i] {
			t.Fatal("wrong path or authentication metadata")
		}
		checkHoldActions(t, op)
	}
	if !slices.Equal(ops[0].Statuses, []int{200}) || !slices.Equal(ops[1].Statuses, []int{204}) {
		t.Fatal("wrong success statuses")
	}
	if _, err := apidesc.Build(api.Operations()); err != nil {
		t.Fatal(err)
	}
}

func checkHoldActions(t *testing.T, op apidesc.Operation) {
	t.Helper()
	want := map[string]string{
		string(identity.ActionNamespaceRead):   apidesc.KindNamespace,
		string(identity.ActionUnitRead):        apidesc.KindUnit,
		string(identity.ActionUnitWriteForced): apidesc.KindUnit,
	}
	if op.Method == http.MethodGet {
		want[string(identity.ActionJobRead)] = apidesc.KindUnit
	}
	if len(op.Actions) != len(want) {
		t.Fatal("unexpected action count")
	}
	for action, object := range want {
		if !slices.Contains(op.Actions, action) || op.ActionObjects[action] != object {
			t.Fatalf("missing %s on %s", action, object)
		}
	}
}

func TestHoldRouteDependencies(t *testing.T) {
	t.Parallel()
	log := newTestAudit()
	h := newReleaseHandler(t, wrongIDReader{Reader: nil, row: releaseUnit()}, "", log)
	var svc releaseStub
	_, storeErr := h.HoldAPI(nil, log, &svc)
	_, logErr := h.HoldAPI(&previewStore{calls: 0}, nil, &svc)
	_, svcErr := h.HoldAPI(&previewStore{calls: 0}, log, nil)
	for _, err := range []error{storeErr, logErr, svcErr} {
		if !errors.Is(err, apiinventory.ErrMissingDependency) {
			t.Fatal("accepted incomplete hold routes")
		}
	}
}

func TestHoldRouteBodyLimit(t *testing.T) {
	t.Parallel()
	log := newTestAudit()
	guard := newRecordingGuard(nil)
	h := newReleaseHandlerWithAuth(t, wrongIDReader{Reader: nil, row: releaseUnit()}, "", log, holdAccess{
		auth: releaseCaller{tokenAuthenticator{}}, guard: guard, sessions: nil,
	})
	var svc releaseStub
	api := registeredHolds(t, h, log, &svc)
	rec := postHold(t, api, releaseBody+strings.Repeat(" ", 512<<10))
	if rec.Code != http.StatusRequestEntityTooLarge ||
		!strings.Contains(rec.Body.String(), errcode.RequestBodyTooLarge) {
		t.Fatalf("oversized request returned %d without the expected error code", rec.Code)
	}
	if svc.calls != 0 || len(guard.seen) != 0 || len(log.entries) != 1 ||
		log.entries[0].Outcome != audit.OutcomeDenied {
		t.Fatal("oversized request was not refused and audited before state checks")
	}
	// A flood of oversized requests must not suppress a different denial.
	bad := postHold(t, api, "{}")
	if bad.Code != http.StatusBadRequest || len(log.entries) != 2 || svc.calls != 0 || len(guard.seen) != 0 {
		t.Fatalf("malformed request after oversized request: status %d, entries %d", bad.Code, len(log.entries))
	}
}

func TestHoldRouteSession(t *testing.T) {
	t.Parallel()
	log := newTestAudit()
	guard := newRecordingGuard(nil)
	h := newReleaseHandlerWithAuth(t, wrongIDReader{Reader: nil, row: releaseUnit()}, "", log, holdAccess{
		auth: releaseCaller{tokenAuthenticator{}}, guard: guard, sessions: aliceChecker(t),
	})
	var svc releaseStub
	api := registeredHolds(t, h, log, &svc)
	req, _ := cookieRequest(t, http.MethodPost, holdURL+"/release")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := serveCookie(api, req)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), errcode.SessionCSRF) ||
		svc.calls != 0 || len(guard.seen) != 0 {
		t.Fatal("session reached release without CSRF proof")
	}
	req, secret := cookieRequest(t, http.MethodPost, holdURL+"/release")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set(sessionauth.CSRFHeader, session.CSRFValue(secret))
	req.Body = io.NopCloser(strings.NewReader(releaseBody))
	rec = serveCookie(api, req)
	if rec.Code != http.StatusNoContent || svc.calls != 1 || len(guard.seen) != 1 || svc.in == nil ||
		svc.in.By.Channel != audit.ChannelConsole {
		t.Fatalf("session with CSRF proof: status %d", rec.Code)
	}
}

func TestHoldRoutesNeedSignIn(t *testing.T) {
	t.Parallel()
	log := newTestAudit()
	h := newReleaseHandler(t, wrongIDReader{Reader: nil, row: releaseUnit()}, "", log)
	var svc releaseStub
	var store previewStore
	api, err := h.HoldAPI(&store, log, &svc)
	if err != nil {
		t.Fatal(err)
	}
	for method, path := range map[string]string{http.MethodGet: holdURL, http.MethodPost: holdURL + "/release"} {
		req := httptest.NewRequestWithContext(t.Context(), method, path, http.NoBody)
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized || svc.calls != 0 || store.calls != 0 ||
			strings.Contains(rec.Body.String(), "job-private") {
			t.Fatalf("unsigned %s returned %d or reached private data", method, rec.Code)
		}
	}
}

func holdOperations(api *apiinventory.Handler, patterns []string) []apidesc.Operation {
	var ops []apidesc.Operation
	all := api.Operations()
	for i := range all {
		op := &all[i]
		if slices.Contains(patterns, apidesc.Pattern(op.Method, op.Path)) {
			ops = append(ops, *op)
		}
	}
	return ops
}
