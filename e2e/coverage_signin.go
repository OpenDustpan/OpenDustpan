//go:build e2e

package e2e

import (
	"context"
	"crypto/rand"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	serverapi "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/internal/consolesignin"
	"opendustpan.org/opendustpan/internal/devcode"
	"opendustpan.org/opendustpan/internal/dirrebind"
	"opendustpan.org/opendustpan/internal/localusersvc"
	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/internal/sessionkeysvc"
	"opendustpan.org/opendustpan/internal/sessionkeysvc/sessionkeytest"
	"opendustpan.org/opendustpan/internal/signinsvc"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/installation"
	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/localuser/argon2id"
	"opendustpan.org/opendustpan/pkg/localuser/blocklist"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/mfa/gowebauthn"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/setting"
)

// coverageSignInRoutes returns the sign-in rows of the installation route
// table, with the routes of the sign-in providers of the API. The sign-in needs
// a principal store and a session store, so the table comes from a handler over
// a temporary SQLite store.
func coverageSignInRoutes(tb testing.TB) []RouteRef {
	tb.Helper()

	st := coverageStore(tb)
	settings := coverageSettings(tb, st)
	principals, sessions := coverageSignInServices(tb, st)

	handler, err := serverapi.NewHandler(&serverapi.Config{
		Agreement:          nil,
		AddressGate:        nil,
		ProxyRules:         nil,
		FirstAdministrator: nil,
		LocalUsers:         coverageLocalUsers(tb, st, principals, settings),
		Preferences:        nil,
		GitHostLinks:       nil,
		Settings:           nil,
		GitHost:            nil,
		Idempotency:        nil,
		Instances:          nil,
		StoreChecks:        nil,
		Workers:            nil,
		TempAdmins:         nil,
		Now:                nil,
		Authenticator:      coverageAuthenticator{},
		Authorizer:         coverageAuthorizer{},
		Logger:             slog.New(slog.DiscardHandler),
		Namespaces:         coverageNamespaces(tb),
		Backups:            nil,
		Restores:           nil,
		Maintenance:        coverageMaintenance{},
		Metrics:            coverageMetrics{},
		Version:            "test",
		Schema:             coverageSchema{},
		Journal:            nil,
		Principals:         principals,
		Access:             nil,
		Reach:              coverageReach(settings),
		Tokens:             nil,
		Audit:              coverageAuditStore{},
		OnAuditFailure:     nil,
		DeletedUnits:       nil,
		AuditSinks:         nil,
		AuditChain:         nil,
		Gates:              nil,
		UnitLocks:          nil,
		SessionPolicy:      nil,
		SessionKeys:        nil,
		Agent:              nil,
		SignIn:             coverageStoreSignIn(tb, st, principals, sessions),
		ConsoleSignIn:      consolesignin.Stored,
		CheckpointEpochs:   nil,
		Cursors:            nil,
		InstallationKind:   installation.KindDev,
		StateWriteGates:    stategate.Effective{Mode: "", Reason: "", Checked: nil, Unchecked: nil},
		DenialLimiter:      nil,
		LockRecorder:       nil,
		NamespaceRecorder:  nil,
	})
	if err != nil {
		tb.Fatalf("server handler with the sign-in: %v", err)
	}

	return signInRows(handler)
}

// coverageStoreSignIn returns the sign-in of the coverage handler over st.
func coverageStoreSignIn(
	tb testing.TB, st *sqlite.Store, principals *principal.Service, sessions *session.Sessions,
) *serverapi.SignIn {
	tb.Helper()

	// A one-time code mounts the dev sign-in route, so the route table holds it.
	code, _, err := devcode.Make(nil)
	if err != nil {
		tb.Fatalf("make dev sign-in code: %v", err)
	}

	signIn := coverageSignIn(
		coverageSignInService(tb, st, principals, sessions), sessions, coverageProviderAdmin(tb, st), code,
		coveragePasskeys(tb, st),
	)
	signIn.Rebind = coverageRebind(tb, st)

	return signIn
}

// coverageStore opens a temporary SQLite store and closes it in a cleanup.
func coverageStore(tb testing.TB) *sqlite.Store {
	tb.Helper()

	// The route coverage check runs in a cleanup, after the context of the
	// test ends.
	st, err := sqlite.Open(context.WithoutCancel(tb.Context()), filepath.Join(tb.TempDir(), "coverage.db"))
	if err != nil {
		tb.Fatalf("open store: %v", err)
	}

	tb.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			tb.Errorf("close store: %v", closeErr)
		}
	})

	return st
}

// coverageSettings returns the settings reader over st, built as the server
// builds it: the settings service over the setting store of st, with the
// declarations of the installation.
func coverageSettings(tb testing.TB, st *sqlite.Store) *setting.Service {
	tb.Helper()

	registry, err := setting.NewRegistry(cli.SettingDeclarations())
	if err != nil {
		tb.Fatalf("settings registry: %v", err)
	}

	return setting.NewService(st.SettingStore(), registry, nil, nil, nil)
}

// coverageSignInServices returns the principal service and the session service
// over st.
func coverageSignInServices(tb testing.TB, st *sqlite.Store) (*principal.Service, *session.Sessions) {
	tb.Helper()

	principals, err := principal.NewService(principal.Config{
		TempAdmins: nil,
		Store:      st, Guard: principal.AdminOnlyGuard{}, Namespaces: nil, Tokens: nil, GroupReach: nil,
		Now: nil, NewID: nil,
	})
	if err != nil {
		tb.Fatalf("principal service: %v", err)
	}

	sessions, err := session.NewSessions(session.SessionsConfig{
		Store: st, Providers: nil, Inactivity: nil, Now: nil,
	})
	if err != nil {
		tb.Fatalf("session service: %v", err)
	}

	return principals, sessions
}

// coverageLocalUsers returns the local user service over st, so the route
// table holds the local user routes and the password sign-in. Its reach config
// holds settings, the settings reader over st.
func coverageLocalUsers(
	tb testing.TB, st *sqlite.Store, principals *principal.Service, settings *setting.Service,
) *localusersvc.Service {
	tb.Helper()

	budget, err := argon2id.NewBudget(localuser.DefaultHashMemoryBudgetKiB)
	if err != nil {
		tb.Fatalf("hash budget: %v", err)
	}

	hasher, err := argon2id.New(budget)
	if err != nil {
		tb.Fatalf("hasher: %v", err)
	}

	svc, err := localusersvc.New(localusersvc.Config{
		Log:           nil,
		Store:         st,
		Principals:    principals,
		ConsoleSignIn: consolesignin.Stored,
		Hasher:        hasher,
		Blocklist:     blocklist.Embedded(),
		Audit:         st,
		Locks:         st,
		Keys:          st,
		Settings:      nil,
		SSO:           nil,
		MFA:           nil,
		Reach: access.ReachConfig{
			Grants: st, Roles: st, Callers: st, Principals: st, Collections: nil, Units: st,
			Settings: settings,
			Now:      nil,
		},
		Subjects: st,
		Kind:     installation.KindDev,
		Now:      nil,
	})
	if err != nil {
		tb.Fatalf("local user service: %v", err)
	}

	return svc
}

// coveragePasskeys returns the passkey service over st, so the route table
// holds the passkey routes.
func coveragePasskeys(tb testing.TB, st *sqlite.Store) *mfasvc.Service {
	tb.Helper()

	rp, err := gowebauthn.New("https://dustpan.example.com")
	if err != nil {
		tb.Fatalf("relying party: %v", err)
	}

	svc, err := mfasvc.New(
		mfasvc.Config{
			Store:       st,
			Used:        st,
			Principals:  st,
			Lanes:       nil,
			RP:          rp,
			Audit:       st,
			Now:         nil,
			Log:         nil,
			Authorizer:  nil,
			Reach:       nil,
			FreshWindow: nil,
		},
	)
	if err != nil {
		tb.Fatalf("passkey service: %v", err)
	}

	return svc
}

// signInRows keeps the sign-in rows of the route table of handler.
func signInRows(handler *serverapi.Handler) []RouteRef {
	var out []RouteRef

	for _, ref := range serverRefs(handler.Routes()) {
		if strings.Contains(ref.Path, "/sign-in/") || strings.HasPrefix(ref.Path, "/api/server/sign-in-providers") ||
			strings.HasPrefix(ref.Path, "/api/dustpan/v1/local-users") || ref.Path == "/api/dustpan/v1/me/password" ||
			strings.HasPrefix(ref.Path, "/api/dustpan/v1/me/passkeys") ||
			strings.Contains(ref.Path, "/enrollment-codes") ||
			strings.HasPrefix(ref.Path, "/api/dustpan/v1/me/factors") ||
			ref.Path == "/api/server/session" ||
			ref.Path == "/api/server/sign-out" {
			out = append(out, ref)
		}
	}

	return out
}

// coverageRebind returns a service of the rebind of the sign-in providers of st.
func coverageRebind(tb testing.TB, st *sqlite.Store) *dirrebind.Service {
	tb.Helper()

	rebind, err := dirrebind.NewService(st, time.Now)
	if err != nil {
		tb.Fatalf("rebind of the sign-in providers: %v", err)
	}

	return rebind
}

// coverageProviderAdmin returns a service of the sign-in providers of the
// API over st, so the handler mounts the provider routes.
func coverageProviderAdmin(tb testing.TB, st *sqlite.Store) *session.ProviderAdmin {
	tb.Helper()

	secrets, err := secret.NewInstallationSecrets(secret.InstallationConfig{Keys: st, Wrapper: nil, Now: nil})
	if err != nil {
		tb.Fatalf("installation secrets: %v", err)
	}

	admin, err := session.NewProviderAdmin(session.ProviderAdminConfig{
		Store: st, Secrets: secrets, Now: nil, Guard: nil, Static: nil,
		Logger:    slog.New(slog.DiscardHandler),
		Egress:    egress.Rules{Allow: nil, LoopbackForTests: false},
		PublicURL: "https://dustpan.example", CASAllowed: nil, HeaderAllowed: nil, Directory: nil,
	})
	if err != nil {
		tb.Fatalf("sign-in provider service: %v", err)
	}

	return admin
}

// coveragePasswordLimiter is the password budget of the coverage handler:
// it admits each request and counts nothing.
type coveragePasswordLimiter struct{}

func (coveragePasswordLimiter) Admit(context.Context) error { return nil }

func (coveragePasswordLimiter) Fail(context.Context) {}

func (coveragePasswordLimiter) Spend(context.Context) (bool, error) { return false, nil }

// coveragePasswordMethod is the method of the password provider of the
// coverage handler. The coverage test calls no route, so it checks nothing.
type coveragePasswordMethod struct{}

func (coveragePasswordMethod) Kind() session.MethodKind { return session.MethodLDAP }

func (coveragePasswordMethod) Verify(
	context.Context,
	session.Credentials,
	session.BindGate,
) (session.Assertion, error) {
	var none session.Assertion

	return none, session.ErrMethodUnavailable
}

// coveragePasswordProvider returns the LDAP provider of the coverage handler,
// so the route table holds the password sign-in of a provider.
func coveragePasswordProvider() serverapi.PasswordProvider {
	return serverapi.PasswordProvider{
		Method:              coveragePasswordMethod{},
		ID:                  "coverage-ldap",
		DisplayName:         "",
		AutoCreate:          false,
		SubjectFailureLimit: 0,
		Stored:              nil,
		LDAP: serverapi.LDAPSettings{
			AllowedRanges:             nil,
			AllowedRangesFlag:         "",
			BindPasswordRef:           "",
			BindPasswordSet:           false,
			CABundle:                  "",
			URL:                       "",
			BindDN:                    "",
			BaseDN:                    "",
			UserFilter:                "",
			UserNameAttribute:         "",
			EmailAttribute:            "",
			NameAttribute:             "",
			Subject:                   "",
			DisabledAttribute:         "",
			Groups:                    "",
			GroupBaseDN:               "",
			GroupFilter:               "",
			GroupMemberAttribute:      "",
			GroupMemberOfAttribute:    "",
			GroupNameAttribute:        "",
			StartTLS:                  false,
			SubjectFailureLimit:       0,
			SubjectFailureLimitSource: "",
			CAFile:                    "",
			DisabledMask:              "",
			DisabledValues:            nil,
		},
	}
}

// coverageBindings is a signinsvc.Bindings in which each provider has its
// record. The coverage handler completes no sign-in.
type coverageBindings struct{}

func (coverageBindings) Bind(context.Context, string) error { return nil }

func (coverageBindings) CheckStored(context.Context, *session.ProviderConfig) error { return nil }

// coverageSignInService returns the sign-in service over st.
func coverageSignInService(
	tb testing.TB, st *sqlite.Store, principals *principal.Service, sessions *session.Sessions,
) *signinsvc.Service {
	tb.Helper()

	service, err := signinsvc.New(signinsvc.Config{
		Bindings:       coverageBindings{},
		Principals:     principals,
		Accounts:       st,
		Disabler:       st,
		Generations:    st,
		Sessions:       sessions,
		Audit:          st,
		TempAdmins:     st,
		Groups:         nil,
		Removals:       nil,
		States:         st,
		SecondFactor:   nil,
		NextToSSO:      nil,
		Locks:          st,
		NameKeys:       st,
		Logger:         slog.New(slog.DiscardHandler),
		OnAuditFailure: nil,
	})
	if err != nil {
		tb.Fatalf("sign-in service: %v", err)
	}

	return service
}

// coverageSignIn returns the sign-in of the coverage handler: the dev
// sign-in code mounts the dev route, and the password budget mounts the
// password routes.
func coverageSignIn(
	service *signinsvc.Service, sessions *session.Sessions, admin *session.ProviderAdmin, code *devcode.Code,
	passkeys *mfasvc.Service,
) *serverapi.SignIn {
	return &serverapi.SignIn{
		CASAllowedRanges:    nil,
		HeaderAllowedRanges: nil,
		Service:             service,
		OnDevRefused:        nil,
		OnExchangeLimit:     nil,
		Sealer:              coverageSealer(),
		StateSealer:         coverageStateSealer(),
		ChallengeSealer:     coverageRing().StateSealer(),
		Switch:              nil,
		Sessions:            sessions,
		Limiter:             nil,
		Stored:              nil,
		Directories:         nil,
		Admin:               admin,
		Rebind:              nil, // The caller sets it.
		Providers:           nil,
		PasswordProviders:   []serverapi.PasswordProvider{coveragePasswordProvider()}, Origins: nil,
		PasswordLimiter: coveragePasswordLimiter{},
		Passkeys:        passkeys,
		PasskeySignIn:   passkeys,
		// The coverage test calls no route, and the route table holds the routes of the passkey sign-in only with a
		// budget for the starts and a budget for the failures.
		PasskeyBeginLimiter: coveragePasswordLimiter{},
		PasskeyLimiter:      coveragePasswordLimiter{},
		SecondFactor:        coverageSecondFactor{},
		EnrollmentCodes:     coverageEnrollmentCodes{EnrollmentCodeService: nil},
		TOTPEnrollment:      coverageTOTPEnrollment{TOTPEnrollmentService: nil},
		MFA:                 nil,
		DevCode:             code,
		DevAdmin:            identity.Principal{}, //nolint:exhaustruct_v5 // The coverage test calls no route.

		SecondFactorBeginLimiter: coveragePasswordLimiter{},
	}
}

// coverageSecondFactor mounts the routes of the second factor. The coverage
// test calls no route.
type coverageSecondFactor struct{}

func (coverageSecondFactor) PendingBinding(context.Context, audit.Entry, string) (mfasvc.Binding, error) {
	return mfasvc.Binding{}, mfa.ErrUnavailable
}

func (coverageSecondFactor) PasskeyBinding(context.Context, audit.Entry, string) (mfasvc.Binding, error) {
	return mfasvc.Binding{}, mfa.ErrUnavailable
}

func (coverageSecondFactor) PasskeyOptions(
	context.Context,
	audit.Entry,
	string,
	func(context.Context) error,
) ([]byte, error) {
	return nil, mfa.ErrUnavailable
}

func (coverageSecondFactor) Finish(
	context.Context, audit.Entry, string, *mfasvc.FactorAnswer,
) (mfasvc.SecondFactorSignIn, error) {
	var none mfasvc.SecondFactorSignIn

	return none, mfa.ErrUnavailable
}

func (coverageSecondFactor) HasFactor(context.Context, string) (bool, error) {
	return false, mfa.ErrUnavailable
}

// coverageEnrollmentCodes mounts the routes of the enrollment codes. The
// coverage gate never serves a request.
type coverageEnrollmentCodes struct {
	serverapi.EnrollmentCodeService
}

// coverageTOTPEnrollment mounts the routes of the second factors of a person.
// The coverage gate never serves a request.
type coverageTOTPEnrollment struct {
	serverapi.TOTPEnrollmentService
}

// coverageSessionPolicyStore holds the default session policy: the route
// table needs a session policy service, and the coverage gate never serves
// a request.
type coverageSessionPolicyStore struct{}

func (coverageSessionPolicyStore) GetSessionPolicy(_ context.Context) (session.Policy, error) {
	return session.DefaultPolicy(), nil
}

func (coverageSessionPolicyStore) UpdateSessionPolicy(
	_ context.Context, _ session.PolicyUpdate,
) (session.Policy, error) {
	return session.DefaultPolicy(), nil
}

// coverageSessionPolicies returns the session policy service of the route
// table.
func coverageSessionPolicies(tb testing.TB) *session.Policies {
	tb.Helper()

	svc, err := session.NewPolicies(session.PolicyConfig{Store: coverageSessionPolicyStore{}, Now: nil})
	if err != nil {
		tb.Fatalf("session policy service: %v", err)
	}

	return svc
}

// coverageSessionKeys returns a session key ring over a store in memory, so
// that the route table mounts the session key routes.
func coverageSessionKeys(tb testing.TB) *sessionkeysvc.Ring {
	tb.Helper()

	t, ok := tb.(*testing.T)
	if !ok {
		tb.Fatal("the session key ring of the coverage needs a *testing.T")
	}

	return sessionkeytest.NewRingHarness(t).Ring
}

// coverageKeyBytes is the length of a key-encryption key of the coverage.
const coverageKeyBytes = 32

// coverageSealer returns the sealer of the access cookie of the coverage
// handler.
func coverageSealer() sessionkeysvc.RingSealer { return coverageRing().Sealer() }

// coverageStateSealer returns the sealer of the sign-in request cookie of the
// coverage handler.
func coverageStateSealer() sessionkeysvc.RingStateSealer { return coverageRing().StateSealer() }

// coverageRing returns a loaded session key ring over a store in memory, for
// the sign-in of the coverage handler. It panics on an error: the coverage helpers have no test to fail.
func coverageRing() *sessionkeysvc.Ring {
	key := make([]byte, coverageKeyBytes)
	_, _ = rand.Read(key)

	w, err := secret.NewBuiltinWrapper(key)
	if err != nil {
		panic(err)
	}

	ring, err := sessionkeysvc.NewRing(context.Background(), sessionkeysvc.RingConfig{
		Store: sessionkeytest.NewMemKeyStore(), Wrapper: w, Clock: time.Now,
		Setting: func(context.Context) (sessionkeysvc.RotationSetting, error) {
			return sessionkeysvc.RotationSetting{Layer: "default", Days: session.DefaultKeyRotationDays}, nil
		},
		Logger: slog.New(slog.DiscardHandler), SealCountLimit: 0,
	})
	if err != nil {
		panic(err)
	}

	return ring
}

// sessionKeyAllowEntries returns the session key routes. No CLI reads or
// rotates the ring. The steps of TestSessionKeys call them through the real
// binary.
func sessionKeyAllowEntries() []AllowEntry {
	reason := "Operator route: no CLI reads or rotates the session key ring. " +
		"The harness step calls it through the real binary and checks the answer."

	return []AllowEntry{
		{
			Method: http.MethodGet, Path: "/api/dustpan/v1/session-keys", CoveringTest: "TestSessionKeys",
			Reason: reason,
		},
		{
			Method: http.MethodPost, Path: "/api/dustpan/v1/session-keys/rotate", CoveringTest: "TestSessionKeys",
			Reason: reason,
		},
	}
}

// devCoveringTest names the test that proves the routes of the dev command
// instead of a CLI: no CLI reads the capabilities document or signs in with
// the code of the first run.
const devCoveringTest = "TestDevCommand"

// devAllowEntries returns the capabilities document and the sign-in with the
// one-time code of the dev command. The steps of devCoveringTest start the
// real binary on a pseudo terminal, play the browser with the code from the
// banner, and read the document with and without the token.
func devAllowEntries() []AllowEntry {
	return []AllowEntry{
		{
			Method: http.MethodGet, Path: "/api/dustpan/v1/capabilities", CoveringTest: devCoveringTest,
			Reason: "Console and client route: no CLI reads the capabilities document. The harness " +
				"step reads it from a dev server with and without the token.",
		},
		{
			Method: http.MethodPost, Path: "/api/dustpan/v1/sign-in/dev-code", CoveringTest: devCoveringTest,
			Reason: "Console route: only the one-time link of the dev command signs in with the code. " +
				"The harness step plays the browser with the code from the banner of the real binary.",
		},
	}
}

// signInAllowEntries returns the console sign-in routes. The steps of
// TestSignIn drive each one in the browser flow against a test OpenID
// provider, on each store.
func signInAllowEntries() []AllowEntry {
	reason := "Console route: no CLI signs in through a browser. " +
		"The harness plays the browser with a cookie jar against a test OpenID provider and checks each answer."

	routes := []struct{ method, path string }{
		{http.MethodGet, "/api/server/sign-in/{provider}"},
		{http.MethodGet, "/api/server/sign-in/{provider}/callback"},
		{http.MethodGet, "/api/server/session"},
		{http.MethodPost, "/api/server/sign-out"},
	}

	out := make([]AllowEntry, 0, len(routes))
	for _, r := range routes {
		out = append(out, AllowEntry{
			Method: r.method, Path: r.path, CoveringTest: "TestSignIn", Reason: reason,
		})
	}

	return out
}

// ldapSignInAllowEntries returns the password sign-in of a provider. The steps
// of TestLDAPSignIn drive it against a test LDAP directory on each store.
func ldapSignInAllowEntries() []AllowEntry {
	return []AllowEntry{{
		Method: http.MethodPost, Path: "/api/dustpan/v1/sign-in/providers/{provider}/password",
		CoveringTest: "TestLDAPSignIn",
		Reason: "Console route: no CLI signs in with the password of a directory. The harness step signs " +
			"in over TLS and with no TLS, before and after the change of the setting of plain connections.",
	}}
}

// signInProviderAllowEntries returns the operator and console routes of
// the sign-in providers. The steps of TestSignIn drive each one through the
// real binary on each store: a create, the list, a read, a change, a
// refused delete and a delete.
func signInProviderAllowEntries() []AllowEntry {
	reason := "Operator and console route: no CLI manages sign-in providers. " +
		"The harness calls each route through the real binary and checks the answer."

	const list, one = "/api/server/sign-in-providers", "/api/server/sign-in-providers/{id}"

	routes := []struct{ method, path string }{
		{http.MethodGet, list},
		{http.MethodPost, list},
		{http.MethodGet, one},
		{http.MethodPatch, one},
		{http.MethodDelete, one},
	}

	// The step of TestLDAPSignIn binds a real directory again.
	out := make([]AllowEntry, 0, 1+len(routes))
	out = append(out, AllowEntry{
		Method: http.MethodPost, Path: one + "/rebind", CoveringTest: "TestLDAPSignIn", Reason: reason,
	})

	for _, r := range routes {
		out = append(out, AllowEntry{
			Method: r.method, Path: r.path, CoveringTest: "TestSignIn", Reason: reason,
		})
	}

	return out
}

// sessionPolicyAllowEntries returns the operator and console routes of the
// session policy. The harness steps of TestSessionPolicy drive each one
// through the real binary on each store.
func sessionPolicyAllowEntries() []AllowEntry {
	reason := "Operator and console route: no CLI reads or changes the session policy. " +
		"The harness step calls it through the real binary and checks the answer."

	routes := []struct{ method, path string }{
		{http.MethodGet, "/api/server/session-policy"},
		{http.MethodPatch, "/api/server/session-policy"},
	}

	out := make([]AllowEntry, 0, len(routes))
	for _, r := range routes {
		out = append(out, AllowEntry{
			Method: r.method, Path: r.path, CoveringTest: "TestSessionPolicy", Reason: reason,
		})
	}

	return out
}
