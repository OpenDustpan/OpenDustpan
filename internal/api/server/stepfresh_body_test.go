package server_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"

	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/recheck"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/session"
)

// lastRead runs during at the end of a body.
type lastRead struct{ during func() }

func (l lastRead) Read([]byte) (int, error) {
	l.during()

	return 0, io.EOF
}

// closeWindow sets the fresh window to 0, so no sign-in is fresh any more.
func (f accessFixture) closeWindow(t *testing.T) {
	t.Helper()

	at := f.sessions.Now()

	_, err := f.store.UpdateSessionPolicy(t.Context(), func(old session.Policy) (session.Policy, audit.Entry, error) {
		old.FreshAuth, old.FreshAuthDefault, old.UpdatedAt = 0, false, at

		return old, policyChangeEntry(at), nil
	})
	if err != nil {
		t.Errorf("close the window: %v", err)
	}
}

// bodyStep is one route that needs a fresh sign-in and that reads a body.
type bodyStep struct {
	name, method, path, body string
	action                   identity.Action
}

func bodySteps() []bodyStep {
	return []bodyStep{
		{
			name: "own token", method: http.MethodPost, path: "/api/dustpan/v1/me/tokens", body: `{"name":"late"}`,
			action: identity.ActionTokenManageOwn,
		},
		{
			name:   "own rotation",
			method: http.MethodPost,
			path:   "/api/dustpan/v1/me/tokens/tok-none/rotate",
			body:   `{}`,
			action: identity.ActionTokenManageOwn,
		},
		{
			name:   "token of a service principal",
			method: http.MethodPost,
			path:   "/api/server/principals/prn-bot/tokens",
			body:   `{"name":"late"}`,
			action: identity.ActionPrincipalManageTokens,
		},
		{
			name: "token policy", method: http.MethodPatch, path: "/api/server/token-policy",
			body: `{"maxLifetimeSeconds":86400}`, action: identity.ActionServerManageTokenPolicy,
		},
		{
			name: "group trust", method: http.MethodPut, path: "/api/server/groups/grp-none/trust", body: "",
			action: identity.ActionServerManageSignIn,
		},
		{
			name: "break-glass account", method: http.MethodPost, path: "/api/dustpan/v1/break-glass/accounts",
			body: `{"subject":"late"}`, action: identity.ActionServerManagePrincipals,
		},
		{
			name: "passkey", method: http.MethodPost, path: "/api/dustpan/v1/me/passkeys/register/finish",
			body: `{"name":"late"}`, action: identity.ActionCallerManageSignIn,
		},
	}
}

// TestStepThatEndsDuringTheBody proves that a change that needs a fresh sign-in is
// refused when the step is not fresh any more after the last byte of the body, with one
// entry and the answer of this API.
func TestStepThatEndsDuringTheBody(t *testing.T) {
	t.Parallel()

	for _, step := range bodySteps() {
		t.Run(step.name, func(t *testing.T) {
			t.Parallel()

			f := newAccessFixture(t)
			f.seedSessionAdmin(t, "admin")
			cookie, csrf := f.sessionOf(t, "admin", f.sessions.Now())

			var refusals []recheck.Refusal

			r, watch := recheck.Start(httptest.NewRequestWithContext(t.Context(), step.method, step.path,
				io.MultiReader(strings.NewReader(step.body), lastRead{during: func() { f.closeWindow(t) }}),
			), recheck.Hooks{
				Answer:  func(_ context.Context, w http.ResponseWriter, _ error) { w.WriteHeader(http.StatusTeapot) },
				Refused: func(_ context.Context, refusal recheck.Refusal) { refusals = append(refusals, refusal) },
			})
			r.AddCookie(cookie)
			r.Header.Set(apiserver.CSRFHeader, csrf)
			r.Header.Set("Sec-Fetch-Site", "same-origin")
			r.Header.Set("Content-Type", "application/json")

			rec := httptest.NewRecorder()
			watch.Serve(rec, r, f.handler)
			wantStepRefusal(t, rec, "sign in again")

			if len(refusals) != 1 || refusals[0].Failed || refusals[0].Check.Action != string(step.action) ||
				refusals[0].Check.Caller.Subject != "admin" || refusals[0].Check.Reason == "" {
				t.Errorf("refusals = %+v, want one of %s", refusals, step.action)
			}

			listing, err := f.store.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
			if err != nil {
				t.Fatalf("list audit entries: %v", err)
			}

			for i := range listing.Entries {
				if e := listing.Entries[i]; e.Outcome != audit.OutcomeSuccess {
					t.Errorf("a second entry of the refusal: %+v", e)
				}
			}
		})
	}
}

// TestWrappedEndIsNoEmptyBody proves that the two routes that take no body refuse a body
// whose first read fails with an error that wraps io.EOF.
func TestWrappedEndIsNoEmptyBody(t *testing.T) {
	t.Parallel()

	wrapped := iotest.ErrReader(fmt.Errorf("the connection ended: %w", io.EOF))

	t.Run("group trust", func(t *testing.T) {
		t.Parallel()

		f := newAccessFixture(t)
		f.seedSessionAdmin(t, "admin")
		id := f.trustGroup(t)
		cookie, csrf := f.sessionOf(t, "admin", f.sessions.Now())

		req := httptest.NewRequestWithContext(t.Context(), http.MethodPut, trustPath(id), wrapped)
		req.AddCookie(cookie)
		req.Header.Set(apiserver.CSRFHeader, csrf)
		req.Header.Set("Sec-Fetch-Site", "same-origin")

		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest || f.trustOf(t, id).Trust != nil {
			t.Errorf("answer = %d %s, want 400 and no trust", rec.Code, rec.Body)
		}
	})

	t.Run("gate pack", func(t *testing.T) {
		t.Parallel()

		_, h := newGateHandler(t, adminGates())
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, gateBase+packInstall, wrapped)
		req.RemoteAddr = ipTestRemote
		req.Header.Set("Authorization", "Bearer test-token")

		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		wantStatus(t, rec, http.StatusBadRequest)

		stored := serveGate(t, h, gateCall{http.MethodGet, gateBase + "acme/gates/require-plan", "", ""})
		wantStatus(t, stored, http.StatusNotFound)
	})
}
