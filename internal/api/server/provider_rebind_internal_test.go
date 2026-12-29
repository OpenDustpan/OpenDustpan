package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/dirrebind"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/signinsvc"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/installation"
	"opendustpan.org/opendustpan/pkg/session"
)

// TestNewSignInStateNeedsTheRebind proves that a server with the management of
// the providers does not start without the rebind service.
func TestNewSignInStateNeedsTheRebind(t *testing.T) {
	t.Parallel()

	sessions, err := session.NewSessions(session.SessionsConfig{
		Store: unusedSessionStore{Store: nil}, Providers: nil, Inactivity: nil, Now: nil,
	})
	if err != nil {
		t.Fatalf("sessions: %v", err)
	}

	cfg := new(SignIn)
	cfg.Sessions, cfg.Service, cfg.Sealer = sessions, new(signinsvc.Service), new(countingSealer)
	cfg.StateSealer = new(stubStateSealer)
	cfg.Admin = new(session.ProviderAdmin)

	_, err = newSignInState(cfg, installation.KindProduction)
	if !errors.Is(err, ErrMissingDependency) || !strings.Contains(err.Error(), "rebind") {
		t.Fatalf("newSignInState with no rebind = %v, want ErrMissingDependency that names the rebind", err)
	}
}

// TestRebindProviderFailsClosedWithNoService sends a valid body to a handler
// with no rebind service and no access service.
func TestRebindProviderFailsClosedWithNoService(t *testing.T) {
	t.Parallel()

	h := new(Handler)
	h.signIn = new(signInState)
	h.SetFreshPolicy(freshstep.PolicyFunc(func(context.Context) bool { return false }))

	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(
		`{"url":"ldaps://new.example.com","reason":"The directory moved"}`,
	))

	var caller identity.Principal

	_, err := h.rebindProvider(httptest.NewRecorder(), r, caller, "corp-ldap")
	if !errors.Is(err, errNoRebind) {
		t.Fatalf("rebind = %v, want errNoRebind", err)
	}
}

// TestDenialOfAnUnknownReach proves that a rebind whose reach the server cannot
// read answers 403 with a text of its own and no cause.
func TestDenialOfAnUnknownReach(t *testing.T) {
	t.Parallel()

	for _, reason := range []error{access.ErrProviderReach, access.ErrProviderReachUnknown} {
		// The refusal of the service wraps ErrEscalation too.
		err := fmt.Errorf("cause: %w", errors.Join(identity.ErrDenied, reason, access.ErrEscalation))

		f, ok := deniedFailure(err)
		if !ok || f.status != http.StatusForbidden || f.message != reason.Error() {
			t.Errorf("failure = %+v, %t; want 403 with %q", f, ok, reason)
		}
	}
}

// TestProviderRebindErrorCodes checks each refusal, including a wrapped store
// error that a create returns when a directory lost its binding.
func TestProviderRebindErrorCodes(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		err    error
		code   string
		status int
	}{
		{errProviderRebindBody, errcode.ProviderRebindInvalid, http.StatusBadRequest},
		{session.ErrDirectoryURL, errcode.ProviderDirectoryURLInvalid, http.StatusBadRequest},
		{dirrebind.ErrReason, errcode.AuditReasonInvalid, http.StatusBadRequest},
		{audit.ErrInvalidReason, errcode.AuditReasonInvalid, http.StatusBadRequest},
		{dirrebind.ErrNotDirectory, errcode.ProviderNotDirectory, http.StatusConflict},
		{session.ErrProviderHasPeople, errcode.ProviderHasPeople, http.StatusConflict},
	} {
		f, ok := classifyProviders(fmt.Errorf("provider: %w", tc.err))
		if !ok || f.status != tc.status || f.code != tc.code {
			t.Errorf("%v: got %+v, %t, want %d with %q", tc.err, f, ok, tc.status, tc.code)
		}
	}
}

// TestRebindAsksFreshPolicyBeforeTheBody verifies that a request without
// a session must pass the installation policy before the server reads it.
func TestRebindAsksFreshPolicyBeforeTheBody(t *testing.T) {
	t.Parallel()

	h := new(Handler)
	asked := false
	h.SetFreshPolicy(freshstep.PolicyFunc(func(context.Context) bool {
		asked = true

		return true
	}))

	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader("{}"))

	var caller identity.Principal

	_, err := h.rebindProvider(httptest.NewRecorder(), r, caller, "corp-ldap")
	if !asked || !errors.Is(err, errFreshStepRequired) {
		t.Fatalf("asked = %t, rebind = %v, want the policy to require a fresh step", asked, err)
	}
}
