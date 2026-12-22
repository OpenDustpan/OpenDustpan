package server_test

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/consolesignin"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// TestCheckConsoleSignIn sends each pair of a sign-in and a condition to the
// check of the handler config. Only a sign-in with a condition that turns it
// on, or no sign-in with a known cause, passes.
func TestCheckConsoleSignIn(t *testing.T) {
	t.Parallel()

	in := new(apiserver.SignIn)

	cases := []struct {
		name   string
		signIn *apiserver.SignIn
		c      consolesignin.Condition
		ok     bool
	}{
		{"sign-in from a provider", in, consolesignin.Provider, true},
		{"sign-in from dev", in, consolesignin.Dev, true},
		{"sign-in from the store", in, consolesignin.Stored, true},
		{"sign-in with a cause of none", in, consolesignin.NoPublicURL, false},
		{"sign-in with no condition", in, "", false},
		{"sign-in with an unknown condition", in, "provider ", false},
		{"no sign-in, no public URL", nil, consolesignin.NoPublicURL, true},
		{"no sign-in, public URL not usable", nil, consolesignin.PublicURLNotUsable, true},
		{"no sign-in, no sessions", nil, consolesignin.NoSessions, true},
		{"no sign-in, no providers", nil, consolesignin.NoProviders, true},
		{"no sign-in that claims a provider", nil, consolesignin.Provider, false},
		{"no sign-in that claims the store", nil, consolesignin.Stored, false},
		{"no sign-in with no condition", nil, "", false},
		{"no sign-in with an unknown condition", nil, "NO-PUBLIC-URL", false},
	}

	for _, tc := range cases {
		err := apiserver.CheckConsoleSignInForTest(tc.signIn, tc.c)
		if (err == nil) != tc.ok {
			t.Errorf("%s: err = %v, want ok %t", tc.name, err, tc.ok)
		}

		if err != nil && !errors.Is(err, apiserver.ErrMissingDependency) {
			t.Errorf("%s: err = %v, want ErrMissingDependency", tc.name, err)
		}
	}
}

// minimalConfig returns the config of a handler with no console sign-in and
// the condition c.
func minimalConfig(t *testing.T, c consolesignin.Condition) *apiserver.Config {
	t.Helper()

	namespaces, err := namespace.NewService(
		namespace.Config{Store: stubNamespaceStore{}, Now: nil, Installation: "test"},
	)
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	return &apiserver.Config{
		AddressGate: nil,
		Agent:       nil, FirstAdministrator: nil, ProxyRules: nil, Cursors: testCursors(t), Reach: noReach(),
		LocalUsers: nil, Preferences: nil, GitHostLinks: nil, Settings: nil, GitHost: nil, Idempotency: nil,
		Workers: nil, InstallationKind: "",
		BreakGlassPasses: nil,
		StateWriteGates:  stategate.Effective{Mode: "", Reason: "", Checked: nil, Unchecked: nil},
		Now:              nil, TempAdmins: nil, Authenticator: subjectAuthenticator{},
		Authorizer: identity.AdminOnly{}, Logger: slog.New(slog.DiscardHandler), Namespaces: namespaces,
		Backups: nil, Restores: nil, Maintenance: newFakeMaintenance(maintenance.StateNormal), Metrics: stubMetrics{},
		Version: "test", Schema: nil, Journal: nil, Principals: nil, Access: nil, Tokens: nil,
		Audit: newTestAudit(), OnAuditFailure: nil, DeletedUnits: nil, AuditChain: nil, AuditSinks: nil,
		Gates: nil, UnitLocks: nil, SessionPolicy: nil, SessionKeys: nil, SignIn: nil, ConsoleSignIn: c,
		CheckpointEpochs: nil, DenialLimiter: nil, Instances: nil, StoreChecks: nil, LockRecorder: nil,
		NamespaceRecorder: nil,
	}
}

// TestNewHandlerRefusesAConditionThatDoesNotMatch proves that NewHandler
// runs the check: a handler with no sign-in and a condition that claims one,
// or no condition, does not start.
func TestNewHandlerRefusesAConditionThatDoesNotMatch(t *testing.T) {
	t.Parallel()

	for _, c := range []consolesignin.Condition{"", "unknown", consolesignin.Provider, consolesignin.Stored} {
		if _, err := apiserver.NewHandler(minimalConfig(t, c)); !errors.Is(err, apiserver.ErrMissingDependency) {
			t.Errorf("NewHandler with %q = %v, want ErrMissingDependency", c, err)
		}
	}

	if _, err := apiserver.NewHandler(minimalConfig(t, consolesignin.NoSessions)); err != nil {
		t.Fatalf("NewHandler with a known cause: %v", err)
	}
}

// TestCapabilitiesShowTheConsoleSignIn proves that the capabilities document
// shows a signed-in caller whether the installation has a console sign-in and
// the condition that decides it, and shows nothing to a caller with no
// credential.
func TestCapabilitiesShowTheConsoleSignIn(t *testing.T) {
	t.Parallel()

	for _, c := range []consolesignin.Condition{
		consolesignin.NoPublicURL, consolesignin.PublicURLNotUsable, consolesignin.NoSessions,
		consolesignin.NoProviders,
	} {
		h, err := newCheckedHandler(t, minimalConfig(t, c))
		if err != nil {
			t.Fatalf("handler: %v", err)
		}

		doc := readCapabilities(t, h, "Bearer admin")
		if doc.ConsoleSignIn == nil || doc.ConsoleSignIn.Configured || doc.ConsoleSignIn.Condition != string(c) {
			t.Fatalf("consoleSignIn = %+v, want not configured with the condition %q", doc.ConsoleSignIn, c)
		}

		if anon := readCapabilities(t, h, ""); anon.ConsoleSignIn != nil {
			t.Fatalf("consoleSignIn for a caller with no credential = %+v, want none", anon.ConsoleSignIn)
		}
	}

	// A handler with the console sign-in shows the condition of the sign-in.
	f := newAccessFixture(t)

	doc := readCapabilities(t, f.handler, "Bearer admin")
	if doc.ConsoleSignIn == nil || !doc.ConsoleSignIn.Configured ||
		doc.ConsoleSignIn.Condition != string(consolesignin.Stored) {
		t.Fatalf("consoleSignIn = %+v, want configured from the store", doc.ConsoleSignIn)
	}
}

// capabilitiesDoc is the part of the capabilities document that the tests read.
type capabilitiesDoc struct {
	ConsoleSignIn *consoleSignInDoc `json:"consoleSignIn"`
}

// consoleSignInDoc is the field consoleSignIn of the capabilities document.
type consoleSignInDoc struct {
	Condition  string `json:"condition"`
	Configured bool   `json:"configured"`
}

// readCapabilities reads the capabilities document with the Authorization
// header auth, or none when auth is empty.
func readCapabilities(t *testing.T, h http.Handler, auth string) capabilitiesDoc {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/dustpan/v1/capabilities", http.NoBody)
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("capabilities = %d %s", rec.Code, rec.Body)
	}

	var doc capabilitiesDoc
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("decode: %v", err)
	}

	return doc
}

// TestConsoleSignInOffFailsClosed sends each condition, the hostile ones
// included, directly to the answer, the audit cause and the fresh-step record
// of a server with no console sign-in, as if the check of NewHandler failed.
// A known cause keeps its own answer. Each other value, a condition that turns
// the sign-in on included, gets the answer and the cause of a missing public
// URL, so it is still a refusal and no record names a value that the server
// did not check.
func TestConsoleSignInOffFailsClosed(t *testing.T) {
	t.Parallel()

	cases := []struct {
		c     consolesignin.Condition
		code  string
		cause consolesignin.Condition
	}{
		{consolesignin.NoPublicURL, "local-user.public-url-required", consolesignin.NoPublicURL},
		{consolesignin.PublicURLNotUsable, "local-user.public-url-not-usable", consolesignin.PublicURLNotUsable},
		{consolesignin.NoSessions, "local-user.store-keeps-no-sessions", consolesignin.NoSessions},
		{consolesignin.NoProviders, "local-user.store-keeps-no-providers", consolesignin.NoProviders},
		{"", "local-user.public-url-required", consolesignin.NoPublicURL},
		{"unknown", "local-user.public-url-required", consolesignin.NoPublicURL},
		{"NO-SESSIONS", "local-user.public-url-required", consolesignin.NoPublicURL},
		{"store-keeps-no-sessions\r\nx", "local-user.public-url-required", consolesignin.NoPublicURL},
		{consolesignin.Provider, "local-user.public-url-required", consolesignin.NoPublicURL},
		{consolesignin.Dev, "local-user.public-url-required", consolesignin.NoPublicURL},
		{consolesignin.Stored, "local-user.public-url-required", consolesignin.NoPublicURL},
	}

	for _, tc := range cases {
		got := apiserver.ConsoleSignInOffForTest(tc.c)
		if got.Status != http.StatusForbidden || got.Code != tc.code {
			t.Errorf("answer for %q = %d %s, want 403 %s", tc.c, got.Status, got.Code, tc.code)
		}

		if got.Cause != tc.cause {
			t.Errorf("audit cause for %q = %q, want %q", tc.c, got.Cause, tc.cause)
		}

		if want := "not asked: the installation has no console sign-in: " + string(tc.cause); got.Skip != want {
			t.Errorf("fresh-step record for %q = %v, want %q", tc.c, got.Skip, want)
		}
	}
}
