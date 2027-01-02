package server_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/idempotent"
	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/consolesignin"
	"opendustpan.org/opendustpan/internal/forgelinksvc"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// subjectAuthenticator signs a token in as the subject the token names:
// "admin" is the bootstrap administrator, and every other token is a
// principal with no administrator flag. The bootstrap administrator comes from
// the real static token. "embedder" is an administrator with the same
// exported fields that no static token made.
type subjectAuthenticator struct{}

func (subjectAuthenticator) AuthenticateToken(ctx context.Context, token string) (identity.Principal, error) {
	if token == "admin" {
		return staticAdmin(ctx, token)
	}

	return identity.Principal{
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{},
		Subject:        token,
		DisplayName:    token,
		Admin:          token == "embedder",
		TokenID:        "",
		TokenExpiresAt: time.Time{},
		Kind:           "",
		Credential:     "",
		JobID:          "",
	}, nil
}

// roleDoc and grantDoc decode the wire forms in tests.
type roleDoc struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Actions []string `json:"actions"`
	BuiltIn bool     `json:"builtIn"`
}

type roleListDoc struct {
	Roles []roleDoc `json:"roles"`
}

type grantDoc struct {
	ID        string `json:"id"`
	Subject   string `json:"subject"`
	Role      string `json:"role"`
	Object    string `json:"object"`
	CreatedBy string `json:"createdBy"`
}

type grantListDoc struct {
	Grants     []grantDoc `json:"grants"`
	NextCursor string     `json:"nextCursor"`
	Total      int64      `json:"total"`
}

// accessFixture is a handler that decides with grants, over one store.
type accessFixture struct {
	store *sqlite.Store
	// path is the database file of store. A test opens a second connection to
	// it to plant a row that no port writes.
	path string

	sessions *session.Sessions
	handler  testHandler
	// passwords is the password budget of the handler: it counts each
	// failure of a password or code check.
	passwords *fakeLimiter
	// tokens is the token service of the handler.
	tokens *accesstoken.Service
}

// newAccessFixture builds a handler whose authorizer and access service
// read the grants of a fresh SQLite store. The store holds the namespace
// acme and the principals alice (admin on acme), olga (installation
// operator), ann (account administrator) and bob (no grant).
func newAccessFixture(t *testing.T) accessFixture {
	t.Helper()

	return newAccessFixtureWith(t, func(st *sqlite.Store) auditStore { return st })
}

// auditStore keeps the entries of @server and of each namespace, as the
// handler of the access review needs.
type auditStore interface {
	audit.ServerStore
	Append(ctx context.Context, fence namespace.Fence, e audit.Entry) (audit.Entry, error)
}

// newAccessFixtureWith builds the fixture of newAccessFixture with the
// audit store that entries returns for the store.
func newAccessFixtureWith(t *testing.T, entries func(st *sqlite.Store) auditStore) accessFixture {
	t.Helper()

	return newAccessFixtureFull(t, entries, nil)
}

// newAccessFixtureFull builds the fixture of newAccessFixtureWith with the
// passkey service passkeys. With nil, the handler gets a real passkey service
// over the store.
func newAccessFixtureFull(
	t *testing.T, entries func(st *sqlite.Store) auditStore, passkeys apiserver.PasskeyService,
) accessFixture {
	t.Helper()

	return newAccessFixtureSignIn(t, entries, passkeys, nil)
}

// accessPorts holds the ports of the fixture that a test replaces. A nil
// field keeps the port of the fixture: the stub collection port that lists no
// unit, and no settings reader. authzSettings is the reach setting that the
// authorizer of the routes reads; a nil port keeps the default true.
type accessPorts struct {
	collections   access.UnitCollections
	settings      access.Settings
	authzSettings access.Settings
}

// accessFixtureParts holds the optional parts of a fixture: its audit store,
// its passkey service, the change of its console sign-in, its link service,
// the ports that a test replaces, the clock of its access service and the
// logger of its handler. A nil passkey service gets a real one over the store,
// a nil link service mounts no link route, a nil port keeps the port of the
// fixture, a nil clock is time.Now, and a nil logger discards its lines.
type accessFixtureParts struct {
	entries  func(st *sqlite.Store) auditStore
	passkeys apiserver.PasskeyService
	tweak    func(in *apiserver.SignIn, st *sqlite.Store)
	links    func(*sqlite.Store) *forgelinksvc.Service
	ports    accessPorts
	now      func() time.Time
	logger   *slog.Logger
	// noSignIn builds the handler with no console sign-in for this cause.
	// Empty builds the console sign-in.
	noSignIn consolesignin.Condition
	// getGrantErr is the error of each read of a grant by the access service.
	// With nil, the read goes to the store.
	getGrantErr error
	// afterRevoke, when not nil, runs after each commit of the revoke of a
	// grant, in the goroutine of the request.
	afterRevoke func()
	// tokenList, when not nil, runs at the start of each list of the access
	// tokens, and its error is the error of the list. A test blocks the list
	// until the context ends.
	tokenList func(ctx context.Context) error
	// principalReadFails, when not empty, is the ID of a principal whose read
	// by the principal service fails with a store error.
	principalReadFails string
	// groupCountFails makes the removal of a member fail with
	// principal.ErrBreakGlassUnavailable, as the store answers a floor count
	// that cannot run.
	groupCountFails bool
	// testPeriod, when not nil, is the read of the break-glass test period
	// of the principal service.
	testPeriod func(ctx context.Context) (time.Duration, error)
	// beforeTokenWrite, when not nil, runs before each create and each
	// rotation of a token reaches the store: after every check before the
	// write, and before the check in the write transaction.
	beforeTokenWrite func()
}

// withTestPeriod returns principals with read as the read of the
// break-glass test period, or principals when read is nil.
func withTestPeriod(
	principals *principal.Service, read func(ctx context.Context) (time.Duration, error),
) *principal.Service {
	if read == nil {
		return principals
	}

	return principals.WithBreakGlassTestPeriod(read)
}

// newAccessFixturePorts is newAccessFixture with the collection port and the
// settings reader that ports names.
func newAccessFixturePorts(t *testing.T, ports accessPorts) accessFixture {
	t.Helper()

	return newAccessFixtureAll(t, accessFixtureParts{
		entries: func(st *sqlite.Store) auditStore { return st }, passkeys: nil, tweak: nil,
		links: noGitHostLinks, ports: ports, now: nil, logger: nil,
		noSignIn: "", getGrantErr: nil, afterRevoke: nil, tokenList: nil, principalReadFails: "",
		groupCountFails: false, testPeriod: nil,
		beforeTokenWrite: nil,
	})
}

// newAccessFixtureSignIn builds the fixture of newAccessFixtureFull and lets
// tweak change the console sign-in before the handler reads it. With nil, the
// sign-in stays as it is.
func newAccessFixtureSignIn(
	t *testing.T, entries func(st *sqlite.Store) auditStore, passkeys apiserver.PasskeyService,
	tweak func(in *apiserver.SignIn, st *sqlite.Store),
) accessFixture {
	t.Helper()

	return newAccessFixtureAll(t, accessFixtureParts{
		entries: entries, passkeys: passkeys, tweak: tweak, links: noGitHostLinks,
		ports: accessPorts{collections: nil, settings: nil, authzSettings: nil}, now: nil, logger: nil,
		noSignIn: "", getGrantErr: nil, afterRevoke: nil, tokenList: nil, principalReadFails: "",
		groupCountFails: false, testPeriod: nil,
		beforeTokenWrite: nil,
	})
}

// noGitHostLinks gives no link service: the routes of the links are not mounted.
func noGitHostLinks(*sqlite.Store) *forgelinksvc.Service { return nil }

// gitHostLinksOf gives the link service of the store: the routes of the links
// are mounted.
func gitHostLinksOf(st *sqlite.Store) *forgelinksvc.Service {
	return forgelinksvc.NewService(st.ForgeLinks(), st, nil, nil).WithIntake()
}

// newAccessFixtureLinks is newAccessFixtureWith with the link service that links
// gives for the store.
func newAccessFixtureLinks(
	t *testing.T, entries func(st *sqlite.Store) auditStore, links func(*sqlite.Store) *forgelinksvc.Service,
) accessFixture {
	t.Helper()

	return newAccessFixtureAll(t, accessFixtureParts{
		entries: entries, passkeys: nil, tweak: nil, links: links,
		ports: accessPorts{collections: nil, settings: nil, authzSettings: nil}, now: nil, logger: nil,
		noSignIn: "", getGrantErr: nil, afterRevoke: nil, tokenList: nil, principalReadFails: "",
		groupCountFails: false, testPeriod: nil,
		beforeTokenWrite: nil,
	})
}

// newAccessFixtureClock is newAccessFixtureWith with the clock now of the
// access service, which stamps the audit entry of an export, and the logger
// of the handler, so a test reads the lines of a request.
func newAccessFixtureClock(
	t *testing.T, entries func(st *sqlite.Store) auditStore, now func() time.Time, logger *slog.Logger,
) accessFixture {
	t.Helper()

	return newAccessFixtureAll(t, accessFixtureParts{
		entries: entries, passkeys: nil, tweak: nil, links: noGitHostLinks,
		ports: accessPorts{collections: nil, settings: nil, authzSettings: nil}, now: now, logger: logger,
		noSignIn: "", getGrantErr: nil, afterRevoke: nil, tokenList: nil, principalReadFails: "",
		groupCountFails: false, testPeriod: nil,
		beforeTokenWrite: nil,
	})
}

// handlerLogger returns logger, or a logger that discards its lines when
// logger is nil.
func handlerLogger(logger *slog.Logger) *slog.Logger {
	if logger != nil {
		return logger
	}

	return slog.New(slog.DiscardHandler)
}

// withReachSettingPort gives authz the settings port settings, and returns
// authz unchanged for a nil port: the authorizer then reads the default true.
func withReachSettingPort(authz *access.Authorizer, settings access.Settings) *access.Authorizer {
	if settings == nil {
		return authz
	}

	return authz.WithSettingsPort(settings)
}

// newAccessFixtureAll builds the fixture with the parts of a fixture.
func newAccessFixtureAll(t *testing.T, parts accessFixtureParts) accessFixture {
	t.Helper()

	return newAccessFixtureStore(t, parts, func(s access.Store) access.Store { return s })
}

// accessFixtureKeys enables keyed retries only for fixtures with a second factor.
func accessFixtureKeys(t *testing.T, st *sqlite.Store, signIn *apiserver.SignIn) *idempotent.Middleware {
	t.Helper()

	if signIn.SecondFactor == nil {
		return nil
	}

	return newHostMiddleware(t, st)
}

// newAccessSessions returns the session service and the session policies of st.
func newAccessSessions(t *testing.T, st *sqlite.Store) (*session.Sessions, *session.Policies) {
	t.Helper()

	sessions, err := session.NewSessions(session.SessionsConfig{Store: st, Providers: st, Inactivity: nil, Now: nil})
	if err != nil {
		t.Fatalf("sessions: %v", err)
	}

	policies, err := session.NewPolicies(session.PolicyConfig{Store: st, Now: nil})
	if err != nil {
		t.Fatalf("session policies: %v", err)
	}

	return sessions, policies
}

func newAccessFixtureStore(t *testing.T, parts accessFixtureParts, wrap func(access.Store) access.Store) accessFixture {
	t.Helper()

	path := filepath.Join(t.TempDir(), "dustpan.db")
	st := openServerTemplateStore(t, path)

	logger := handlerLogger(parts.logger)

	namespaces, err := namespace.NewService(namespace.Config{Store: st, Now: nil, Installation: "test"})
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	seedNamespaces(t, namespaces, []namespace.Name{"acme"})

	seedStack(t, st, "acme", "web", "prod")

	collections := parts.ports.collections
	if collections == nil {
		collections = stubCollections{}
	}

	authz, err := access.NewAuthorizer(
		access.AuthorizerConfig{Now: nil, Store: st, Callers: st, Collections: collections, Units: st, Principals: st},
	)
	if err != nil {
		t.Fatalf("authorizer: %v", err)
	}

	// The reach setting decides the chain of a namespace object. A test that
	// sets it gives the authorizer its port here; without the port the
	// default true applies.
	authz = withReachSettingPort(authz, parts.ports.authzSettings).WithProfiles(stubProfiles{})

	grants, err := access.NewService(access.ServiceConfig{
		Store:      wrap(readFailStore{Store: st, err: parts.getGrantErr, afterRevoke: parts.afterRevoke}),
		Directory:  st,
		Namespaces: st,
		Authorizer: authz,
		Reach: access.ReachConfig{
			Settings: access.FixedSettings(true),
			Grants:   st, Roles: st, Callers: st, Principals: st, Collections: stubCollections{}, Units: st,
			Now: nil,
		}.WithProfiles(stubProfiles{}),
		Now: parts.now, NewID: nil,
		BootstrapAdmins: []string{"admin"}, Settings: parts.ports.settings, LimitGroups: nil,
	})
	if err != nil {
		t.Fatalf("access service: %v", err)
	}

	grants = grants.WithTrustDecisions(noFreshStepGuard(t))

	principals, err := principal.NewService(
		principal.Config{
			TempAdmins: nil,
			Store: readFailPrincipals{
				Store: st, failID: parts.principalReadFails, countFails: parts.groupCountFails,
			},
			Guard:      grants,
			GroupReach: grants,
			Namespaces: st,
			Tokens:     grants,
			Now:        nil,
			NewID:      nil,
		},
	)
	if err != nil {
		t.Fatalf("principal service: %v", err)
	}

	passkeys := parts.passkeys
	if passkeys == nil {
		passkeys = newRoutePasskeysGuarded(t, st, authz, &access.ReachConfig{
			Grants: st, Roles: st, Callers: st, Principals: st, Collections: stubCollections{}, Units: st,
			Settings: access.FixedSettings(true),
			Now:      nil,
		})
	}

	principals = withTestPeriod(principals.WithInstallationReach(authz), parts.testPeriod).
		WithGroupTrust(grants, sessionStepGuard(t, time.Now))

	tokens, err := accesstoken.NewService(accesstoken.Config{
		Makers:     grants,
		TempAdmins: nil,
		Store:      hookedTokenStore{Store: st, onList: parts.tokenList, beforeWrite: parts.beforeTokenWrite},
		Audit: hookedTokenStore{
			Store:       st,
			onList:      parts.tokenList,
			beforeWrite: parts.beforeTokenWrite,
		},
		Principals: st,
		Guard:      noFreshStepGuard(t),
		Authorizer: authz,
		Reach: access.ReachConfig{
			Settings: access.FixedSettings(true),
			Grants:   st, Roles: st, Callers: st, Principals: st, Collections: stubCollections{}, Units: st,
			Now: nil,
		},
		Logger: nil,
		Now:    nil,
		NewID:  nil,
	})
	if err != nil {
		t.Fatalf("token service: %v", err)
	}

	sessions, policies := newAccessSessions(t, st)

	passwords := &fakeLimiter{gate: nil, mu: sync.Mutex{}, failures: 0, refuse: false, slow: false}

	signIn := &apiserver.SignIn{
		Directories:         nil,
		Rebind:              nil,
		CASAllowedRanges:    nil,
		HeaderAllowedRanges: nil,
		Service:             newTestSignInService(t, st, sessions, principals),
		OnDevRefused:        nil,
		Sealer:              testSealer(),
		StateSealer:         testStateSealer(),
		OnExchangeLimit:     nil,
		ChallengeSealer:     nil,
		Switch:              nil,
		DevCode:             nil,
		DevAdmin:            noBootstrapAdmin,
		Sessions:            sessions,
		Limiter:             nil,
		Stored:              nil,
		Admin:               nil,
		PasswordProviders:   nil,
		Origins:             []string{signInBase},
		Providers:           corpProviders(), // The sessions of sessionOf name the provider "corp".
		PasswordLimiter:     passwords,
		Passkeys:            passkeys,
		PasskeySignIn:       nil,
		PasskeyBeginLimiter: nil, SecondFactorBeginLimiter: nil,
		PasskeyLimiter: nil,
		SecondFactor:   nil, MFA: nil, EnrollmentCodes: nil, TOTPEnrollment: nil,
	}
	if parts.tweak != nil {
		parts.tweak(signIn, st)
	}

	links := parts.links
	if links == nil {
		links = noGitHostLinks
	}

	handler, err := newCheckedHandler(t, &apiserver.Config{
		AddressGate:        nil,
		Agent:              nil,
		FirstAdministrator: nil,
		ProxyRules:         nil,
		Cursors:            testCursors(t),
		LocalUsers:         newRouteLocalUsers(t, st),
		Preferences:        nil,
		GitHostLinks:       links(st),
		Settings:           nil,
		GitHost:            nil,
		Idempotency:        accessFixtureKeys(t, st, signIn),
		Workers:            nil,
		InstallationKind:   "",
		StateWriteGates:    stategate.Effective{Mode: "", Reason: "", Checked: nil, Unchecked: nil},
		Now:                nil,
		TempAdmins:         nil,
		Authenticator:      subjectAuthenticator{},
		Authorizer:         authz,
		Logger:             logger,
		Namespaces:         namespaces,
		Backups:            nil,
		Restores:           nil,
		Maintenance:        newFakeMaintenance(maintenance.StateNormal),
		Metrics:            stubMetrics{},
		Version:            "",
		Schema:             stubSchema{migrations: nil},
		Journal:            nil,
		Principals:         principals,
		Tokens:             tokens,
		Access:             grants,
		Audit:              parts.entries(st),
		OnAuditFailure:     nil,
		DeletedUnits:       nil,
		AuditChain:         nil,
		AuditSinks:         nil,
		Gates:              nil,
		UnitLocks:          nil,
		SessionPolicy:      policies,
		SessionKeys:        nil,
		SignIn:             consoleOf(parts, signIn),
		ConsoleSignIn:      conditionOf(parts),
		CheckpointEpochs:   nil,
		DenialLimiter:      nil,
		Instances:          nil,
		Agreement:          nil,
		StoreChecks:        nil,
		Reach:              routeReach(st),
		LockRecorder:       nil,
		NamespaceRecorder:  nil,
	})
	if err != nil {
		t.Fatalf("handler: %v", err)
	}

	f := accessFixture{
		store: st, path: path, sessions: sessions, handler: handler, passwords: passwords, tokens: tokens,
	}

	f.seed(t, "alice", access.RoleAdmin, identity.NamespaceObject("acme"))
	f.seed(t, "olga", access.RoleInstallationOperator, identity.ServerObject())
	f.seed(t, "ann", access.RoleAccountAdministrator, identity.ServerObject())
	f.seed(t, "bob", "", identity.Object{})
	return f
}

// seed stores the principal "prn-<subject>" and, when role is set, its
// grant of role on obj.
func (f accessFixture) seed(t *testing.T, subject, role string, obj identity.Object) {
	t.Helper()

	at := time.Date(2026, time.October, 13, 12, 0, 0, 0, time.UTC)

	prn := principal.Principal{
		CreatedAt:   at,
		UpdatedAt:   at,
		ID:          "prn-" + subject,
		Subject:     subject,
		DisplayName: "",
		Kind:        principal.KindPerson,
		Source:      principal.SourceLocal,
		Namespace:   "",
		GroupCount:  0,
		BreakGlass:  false,
		DisabledAt:  time.Time{},
	}
	if err := f.store.CreatePrincipal(t.Context(), prn, storetest.ServerChange(at, "principal:"+prn.ID)); err != nil {
		t.Fatalf("seed principal: %v", err)
	}

	if role == "" {
		return
	}

	f.grant(t, subject, role, obj)
}

// grant writes the grant of role on obj to the principal "prn-<subject>".
func (f accessFixture) grant(t *testing.T, subject, role string, obj identity.Object) {
	t.Helper()

	at := time.Date(2026, time.October, 13, 12, 0, 0, 0, time.UTC)
	grt := access.Grant{
		ExpiresAt: nil,
		CreatedAt: at, Condition: nil, Object: obj, ID: "grt-seed-" + subject, Role: role, CreatedBy: "admin",
		Subject: access.Subject{Kind: access.SubjectPrincipal, ID: "prn-" + subject},
	}
	fence, e := storetest.GrantWrite(t, f.store, obj, at, "grant:"+grt.ID)
	if err := f.store.CreateGrant(t.Context(), grt, fence, e, nil); err != nil {
		t.Fatalf("seed grant: %v", err)
	}
}

// as sends one request with the token of subject and fails unless it
// answers c.want. It decodes a JSON answer into out when out is not nil. A
// change of roles or grants that the caller may make uses a console session
// of subject with a recent sign-in: an access token never gives the fresh
// authentication that such a change needs.
func (f accessFixture) as(t *testing.T, subject string, c apiCall, out any) {
	t.Helper()

	if needsFreshSession(c.method, c.path) {
		f.asFresh(t, subject, c, out)

		return
	}

	req := httptest.NewRequestWithContext(t.Context(), c.method, c.path, strings.NewReader(c.body))
	req.Header.Set("Authorization", "Bearer "+subject)

	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)

	if rec.Code != c.want {
		t.Fatalf("%s %s %s answers %d, want %d (%s)", subject, c.method, c.path, rec.Code, c.want, rec.Body.String())
	}

	if out != nil {
		decodeInto(t, rec.Body.String(), out)
	}
}

func TestRoleRoutes(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)

	var list roleListDoc
	f.as(t, "bob", apiCall{http.MethodGet, "/api/server/roles", "", http.StatusOK}, &list)

	if len(list.Roles) != len(access.BuiltInRoles()) || !list.Roles[0].BuiltIn {
		t.Fatalf("roles = %+v, want the built-in roles", list.Roles)
	}

	f.as(t, "alice", apiCall{
		http.MethodPost, "/api/server/roles", `{"name":"deployer","actions":["unit:read"]}`, http.StatusForbidden,
	}, nil)

	var role roleDoc
	f.as(t, "ann", apiCall{
		http.MethodPost, "/api/server/roles", `{"name":"deployer","actions":["unit:write","unit:read"]}`,
		http.StatusCreated,
	}, &role)

	if !strings.HasPrefix(role.ID, "rol-") || strings.Join(role.Actions, " ") != "unit:read unit:write" {
		t.Fatalf("role = %+v, want a custom role with sorted actions", role)
	}

	for _, c := range []apiCall{
		{http.MethodPost, "/api/server/roles", `{"name":"Deployer","actions":["unit:read"]}`, http.StatusConflict},
		{http.MethodPost, "/api/server/roles", `{"name":"viewer","actions":["unit:read"]}`, http.StatusBadRequest},
		{http.MethodPost, "/api/server/roles", `{"name":"x","actions":["unit:fly"]}`, http.StatusBadRequest},
		{http.MethodPost, "/api/server/roles", `{"name":"x"}`, http.StatusBadRequest},
		{http.MethodPatch, "/api/server/roles/viewer", `{"description":"x"}`, http.StatusConflict},
		{http.MethodDelete, "/api/server/roles/viewer", "", http.StatusConflict},
		{http.MethodPatch, "/api/server/roles/" + role.ID, `{"actions":["unit:read"]}`, http.StatusOK},
		{http.MethodGet, "/api/server/roles/" + role.ID, "", http.StatusOK},
		{http.MethodGet, "/api/server/roles/rol-missing", "", http.StatusNotFound},
	} {
		f.as(t, "ann", c, nil)
	}

	f.as(t, "ann", apiCall{
		http.MethodPost,
		"/api/server/namespaces/acme/grants",
		`{"subject":"principal:prn-bob","role":"` + role.ID + `"}`,
		http.StatusCreated,
	}, nil)
	f.as(t, "ann", apiCall{http.MethodDelete, "/api/server/roles/" + role.ID, "", http.StatusConflict}, nil)
}

func TestGrantRoutes(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)

	var g grantDoc
	f.as(t, "alice", apiCall{
		http.MethodPost, "/api/server/namespaces/acme/unit-grants?tool=pulumi&unit=web%2Fprod",
		`{"subject":"principal:prn-bob","role":"writer"}`, http.StatusCreated,
	}, &g)

	if g.Object != "pulumi:acme/web/prod" || g.Subject != "principal:prn-bob" || g.CreatedBy != "alice" {
		t.Fatalf("grant = %+v, want writer on the unit to bob by alice", g)
	}

	var list grantListDoc
	f.as(t, "alice", apiCall{http.MethodGet, "/api/server/namespaces/acme/grants", "", http.StatusOK}, &list)

	if len(list.Grants) != 1 || list.Grants[0].Role != access.RoleAdmin {
		t.Fatalf("namespace grants = %+v, want the admin grant of alice", list.Grants)
	}

	for _, c := range []apiCall{
		{
			http.MethodPost, "/api/server/namespaces/acme/collections/payments/grants",
			`{"subject":"group:grp-ghost#member","role":"viewer"}`, http.StatusNotFound,
		},
		{
			http.MethodPost, "/api/server/namespaces/acme/grants",
			`{"subject":"bob","role":"viewer"}`, http.StatusBadRequest,
		},
		{
			http.MethodPost, "/api/server/namespaces/acme/grants",
			`{"subject":"principal:prn-bob","role":"account-administrator"}`, http.StatusBadRequest,
		},
		{http.MethodPost, "/api/server/namespaces/acme/unit-grants", `{}`, http.StatusBadRequest},
		{http.MethodPost, "/api/server/grants", `{"subject":"principal:prn-bob","role":"viewer"}`, http.StatusForbidden},
		{http.MethodDelete, "/api/server/namespaces/acme/grants/" + g.ID, "", http.StatusNotFound},
		{
			http.MethodDelete, "/api/server/namespaces/acme/unit-grants/" + g.ID + "?tool=pulumi&unit=web%2Fprod", "",
			http.StatusNoContent,
		},
	} {
		f.as(t, "alice", c, nil)
	}

	// ann holds no operator action, so she cannot give one.
	f.as(t, "ann", apiCall{
		http.MethodPost, "/api/server/grants", `{"subject":"principal:prn-bob","role":"installation-operator"}`,
		http.StatusForbidden,
	}, nil)
}

// TestRevokeGrantByID proves that DELETE /api/server/grants/{id} ends any
// grant by its ID: a namespace grant answers 204 and is gone, an unknown ID
// answers 404, a caller without read on the object gets 404 with the same
// body as the unknown ID, a caller with read but without manage-access gets
// 403, and an installation grant still answers 204.
func TestRevokeGrantByID(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)

	send := func(subject, method, path, body string) (int, string) {
		req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+subject)

		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)

		return rec.Code, rec.Body.String()
	}

	var g grantDoc
	f.as(t, "alice", apiCall{
		http.MethodPost, "/api/server/namespaces/acme/grants",
		`{"subject":"principal:prn-bob","role":"viewer"}`, http.StatusCreated,
	}, &g)

	status, body := send("alice", http.MethodDelete, "/api/server/grants/"+g.ID, "")
	if status != http.StatusNoContent {
		t.Fatalf("revoke namespace grant by ID answers %d, want %d (%s)", status, http.StatusNoContent, body)
	}

	var list grantListDoc
	f.as(t, "alice", apiCall{http.MethodGet, "/api/server/namespaces/acme/grants", "", http.StatusOK}, &list)

	for i := range list.Grants {
		if list.Grants[i].ID == g.ID {
			t.Fatalf("grants on acme still hold %s after the revoke by ID", g.ID)
		}
	}

	unknownStatus, unknownBody := send("alice", http.MethodDelete, "/api/server/grants/grt-unknown-id", "")
	if unknownStatus != http.StatusNotFound {
		t.Fatalf("revoke unknown grant by ID answers %d, want %d (%s)", unknownStatus, http.StatusNotFound, unknownBody)
	}

	var hidden grantDoc
	f.as(t, "alice", apiCall{
		http.MethodPost, "/api/server/namespaces/acme/grants",
		`{"subject":"principal:prn-olga","role":"viewer"}`, http.StatusCreated,
	}, &hidden)

	status, body = send("bob", http.MethodDelete, "/api/server/grants/"+hidden.ID, "")
	if status != http.StatusNotFound {
		t.Fatalf("revoke without read answers %d, want %d (%s)", status, http.StatusNotFound, body)
	}

	want := strings.ReplaceAll(unknownBody, "grt-unknown-id", hidden.ID)
	if body != want {
		t.Fatalf("revoke without read body = %s, want %s", body, want)
	}

	f.seed(t, "carol", access.RoleViewer, identity.NamespaceObject("acme"))

	status, body = send("carol", http.MethodDelete, "/api/server/grants/"+hidden.ID, "")
	if status != http.StatusForbidden {
		t.Fatalf("revoke with read but without manage-access answers %d, want %d (%s)",
			status, http.StatusForbidden, body)
	}

	var inst grantDoc
	f.as(t, "ann", apiCall{
		http.MethodPost, "/api/server/grants", `{"subject":"principal:prn-bob","role":"viewer"}`,
		http.StatusCreated,
	}, &inst)

	status, body = send("ann", http.MethodDelete, "/api/server/grants/"+inst.ID, "")
	if status != http.StatusNoContent {
		t.Fatalf("revoke installation grant by ID answers %d, want %d (%s)", status, http.StatusNoContent, body)
	}
}

// deleteGrantByID sends DELETE /api/server/grants/{id} with the test token
// on a fresh handler that denies deny, and answers its status and body.
// Each call builds a fresh handler, so a revoked grant stays present.
func deleteGrantByID(t *testing.T, deny map[identity.Action]bool, id string) (int, string) {
	t.Helper()

	h := newEnforcingHandler(t, selectiveAuthorizer{deny: deny})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/api/server/grants/"+id, http.NoBody)
	req.Header.Set("Authorization", "Bearer test-token")

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	return rec.Code, rec.Body.String()
}

// TestRevokeGrantByIDKindActions proves that DELETE /api/server/grants/{id}
// checks the manage-access action of the grant's own object, for each object
// kind: denying manage answers 403 while read is allowed, and denying read
// answers 404 with the same body as an unknown ID. An unknown ID answers
// 404.
func TestRevokeGrantByIDKindActions(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		grantID string
		manage  identity.Action
		read    identity.Action
	}{
		{
			name: "installation", grantID: testServerGrantID,
			manage: identity.ActionServerManageAccess, read: identity.ActionServerReadAccess,
		},
		{
			name: "namespace", grantID: testNamespaceGrantID,
			manage: identity.ActionNamespaceManageAccess, read: identity.ActionNamespaceRead,
		},
		{
			name: "collection", grantID: testCollectionGrantID,
			manage: identity.ActionCollectionManageAccess, read: identity.ActionCollectionRead,
		},
		{
			name: "unit", grantID: testUnitGrantID,
			manage: identity.ActionUnitManageAccess, read: identity.ActionUnitRead,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkGrantKindActions(t, tc.grantID, tc.manage, tc.read)
		})
	}

	if status, body := deleteGrantByID(t, map[identity.Action]bool{}, "grt-unknown-id"); status != http.StatusNotFound {
		t.Fatalf("revoke unknown grant by ID answers %d, want %d (%s)", status, http.StatusNotFound, body)
	}
}

// checkGrantKindActions revokes one grant by ID under each authorizer: 204
// when allowed, 403 when its manage action is denied but read is allowed,
// and 404 with the unknown-ID body when its read action is denied.
func checkGrantKindActions(t *testing.T, grantID string, manage, read identity.Action) {
	t.Helper()

	if status, body := deleteGrantByID(t, map[identity.Action]bool{}, grantID); status != http.StatusNoContent {
		t.Fatalf("revoke %s by ID answers %d, want %d (%s)", grantID, status, http.StatusNoContent, body)
	}

	denyManage := map[identity.Action]bool{manage: true}
	if status, body := deleteGrantByID(t, denyManage, grantID); status != http.StatusForbidden {
		t.Fatalf("revoke %s without manage answers %d, want %d (%s)", grantID, status, http.StatusForbidden, body)
	}

	_, unknownBody := deleteGrantByID(t, map[identity.Action]bool{}, "grt-unknown-id")

	denyRead := map[identity.Action]bool{read: true}

	status, body := deleteGrantByID(t, denyRead, grantID)
	if status != http.StatusNotFound {
		t.Fatalf("revoke %s without read answers %d, want %d (%s)", grantID, status, http.StatusNotFound, body)
	}

	if want := strings.ReplaceAll(unknownBody, "grt-unknown-id", grantID); body != want {
		t.Fatalf("revoke %s without read body = %s, want %s", grantID, body, want)
	}
}

// TestStoredSiteAdministratorRevokesHousekeepingGrantsByRoute proves that a
// stored site administrator revokes each grant of the built-in housekeeping
// principals by its ID, on @server and on a namespace, and that each revoke
// writes one audit entry. The site administrator holds none of the actions
// that the housekeeping roles give, so the revoke needs only the
// manage-access action of the grant's object.
func TestStoredSiteAdministratorRevokesHousekeepingGrantsByRoute(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)

	f.seed(t, "site", access.RoleSiteAdministrator, identity.ServerObject())
	f.as(t, "ann", apiCall{http.MethodPost, "/api/server/namespaces", `{"name":"gamma"}`, http.StatusCreated}, nil)

	var serverList grantListDoc
	f.as(t, "ann", apiCall{http.MethodGet, "/api/server/grants", "", http.StatusOK}, &serverList)

	installation := grantsWithRolePrefix(serverList.Grants, "housekeeping-")

	var namespaceList grantListDoc
	f.as(t, "ann", apiCall{
		http.MethodGet, "/api/server/namespaces/gamma/grants", "", http.StatusOK,
	}, &namespaceList)

	namespaces := grantsWithRolePrefix(namespaceList.Grants, "housekeeping-")

	wantInstallation, wantNamespaces := 0, 0

	for _, p := range principal.HousekeepingPurposes() {
		if p.ActsOnInstallation() {
			wantInstallation++
		}

		if p.ActsInsideNamespace() {
			wantNamespaces++
		}
	}

	if len(installation) != wantInstallation || len(namespaces) != wantNamespaces {
		t.Fatalf("housekeeping grants = %d on @server and %d on gamma, want %d and %d",
			len(installation), len(namespaces), wantInstallation, wantNamespaces)
	}

	checkRevokeByRoute(t, f, audit.ServerScope, installation)

	for i := range namespaces {
		checkRevokeByRoute(t, f, "gamma", []grantDoc{namespaces[i]})
	}
}

// checkRevokeByRoute revokes each grant of grants as the stored site
// administrator and checks that each revoke added one entry of the scope. A
// grant of a namespace already has the entry of its creation.
func checkRevokeByRoute(t *testing.T, f accessFixture, scope namespace.Name, grants []grantDoc) {
	t.Helper()

	count := func(grantID string) int {
		listing, err := f.store.List(t.Context(), scope, audit.Page{Size: audit.MaxPageSize, Before: 0})
		if err != nil {
			t.Fatalf("list audit of %q: %v", scope, err)
		}

		found := 0

		for j := range listing.Entries {
			e := listing.Entries[j]
			if strings.HasPrefix(e.Object, "grant:"+grantID+" ") && e.Outcome == audit.OutcomeSuccess {
				found++
			}
		}

		return found
	}

	for i := range grants {
		g := grants[i]
		before := count(g.ID)

		f.as(t, "site", apiCall{http.MethodDelete, "/api/server/grants/" + g.ID, "", http.StatusNoContent}, nil)

		if after := count(g.ID); after != before+1 {
			t.Fatalf("entries of grant %s in %q went from %d to %d, want one more", g.ID, scope, before, after)
		}
	}
}

// grantsWithRolePrefix returns the grants whose role starts with prefix.
func grantsWithRolePrefix(grants []grantDoc, prefix string) []grantDoc {
	var out []grantDoc

	for i := range grants {
		if strings.HasPrefix(grants[i].Role, prefix) {
			out = append(out, grants[i])
		}
	}

	return out
}

// TestRevokeBuiltinWithoutManageAccessIsRefused proves that a caller with the
// read action of @server but without its manage-access action cannot revoke
// the grant of a built-in principal, and that the refusal writes an audit
// entry.
func TestRevokeBuiltinWithoutManageAccessIsRefused(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)

	f.seed(t, "reader", "", identity.Object{})

	var role roleDoc
	f.as(t, "ann", apiCall{
		http.MethodPost, "/api/server/roles",
		`{"name":"access-reader","actions":["server:read-access"]}`, http.StatusCreated,
	}, &role)

	f.as(t, "ann", apiCall{
		http.MethodPost, "/api/server/grants",
		fmt.Sprintf(`{"subject":"principal:prn-reader","role":%q}`, role.ID), http.StatusCreated,
	}, nil)

	var list grantListDoc
	f.as(t, "ann", apiCall{http.MethodGet, "/api/server/grants", "", http.StatusOK}, &list)

	grants := grantsWithRolePrefix(list.Grants, "housekeeping-")
	if len(grants) == 0 {
		t.Fatal("no housekeeping grant on @server")
	}

	f.as(t, "reader", apiCall{
		http.MethodDelete, "/api/server/grants/" + grants[0].ID, "", http.StatusForbidden,
	}, nil)

	listing, err := f.store.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}

	denied := 0

	for i := range listing.Entries {
		e := listing.Entries[i]
		if e.Subject == "reader" && e.Action == string(identity.ActionServerManageAccess) &&
			e.Outcome == audit.OutcomeDenied {
			denied++
		}
	}

	if denied != 1 {
		t.Fatalf("denied entries of reader for server:manage-access = %d, want 1", denied)
	}
}

// TestDeleteBuiltinPrincipalByRouteIsRefused proves that the route that
// deletes a principal refuses a principal of the source builtin, and writes
// one denied entry for the refusal, with no failure entry.
func TestDeleteBuiltinPrincipalByRouteIsRefused(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)

	const id = "prn-housekeeping-token-sweep"

	f.as(t, "admin", apiCall{
		http.MethodDelete, "/api/server/principals/" + id, "", http.StatusBadRequest,
	}, nil)

	f.as(t, "ann", apiCall{http.MethodGet, "/api/server/principals/" + id, "", http.StatusOK}, nil)

	listing, err := f.store.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}

	outcomes := map[audit.Outcome]int{}

	for i := range listing.Entries {
		e := listing.Entries[i]
		if e.Object == "principal:"+id {
			outcomes[e.Outcome]++
		}
	}

	if outcomes[audit.OutcomeDenied] != 1 || outcomes[audit.OutcomeFailure] != 0 {
		t.Fatalf("entries of the delete of %s = %v, want 1 denied and no failure", id, outcomes)
	}
}

// TestOperatorRefusals checks the families over HTTP: an installation
// operator cannot make a principal and cannot grant.
func TestOperatorRefusals(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)

	for _, c := range []apiCall{
		{http.MethodPost, "/api/server/principals", `{"subject":"eve","kind":"person"}`, http.StatusForbidden},
		{http.MethodGet, "/api/server/principals", "", http.StatusForbidden},
		{http.MethodPost, "/api/server/grants", `{"subject":"principal:prn-olga","role":"viewer"}`, http.StatusForbidden},
		{
			http.MethodPost, "/api/server/namespaces/acme/grants", `{"subject":"principal:prn-olga","role":"viewer"}`,
			http.StatusForbidden,
		},
		{http.MethodPost, "/api/server/namespaces", `{"name":"ops"}`, http.StatusForbidden},
		{http.MethodGet, "/api/dustpan/v1/maintenance", "", http.StatusOK},
	} {
		f.as(t, "olga", c, nil)
	}
}

// TestNamespaceCreateGrantsTheCreator checks that the creator of a namespace
// holds the namespace-admin role on it, that the bootstrap admin gets no
// grant, and that the grant writes an audit entry.
func TestNamespaceCreateGrantsTheCreator(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)

	f.as(t, "alice", apiCall{http.MethodPost, "/api/server/namespaces", `{"name":"beta"}`, http.StatusForbidden}, nil)
	f.as(t, "ann", apiCall{http.MethodPost, "/api/server/namespaces", `{"name":"gamma"}`, http.StatusCreated}, nil)
	f.as(t, "admin", apiCall{http.MethodPost, "/api/server/namespaces", `{"name":"delta"}`, http.StatusCreated}, nil)

	var list grantListDoc
	f.as(t, "ann", apiCall{http.MethodGet, "/api/server/namespaces/gamma/grants", "", http.StatusOK}, &list)

	people := otherGrants(list.Grants)
	if len(people) != 1 || people[0].Subject != "principal:prn-ann" || people[0].Role != access.RoleAdmin {
		t.Fatalf("gamma grants = %+v, want admin to ann", people)
	}

	checkHousekeepingGrants(t, "gamma", housekeepingGrants(list.Grants))

	var deltaList grantListDoc
	f.as(t, "admin", apiCall{http.MethodGet, "/api/server/namespaces/delta/grants", "", http.StatusOK}, &deltaList)

	if people := otherGrants(deltaList.Grants); len(people) != 0 {
		t.Fatalf("delta grants = %+v, want none", people)
	}

	checkHousekeepingGrants(t, "delta", housekeepingGrants(deltaList.Grants))

	listing, err := f.store.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.DefaultPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list server entries: %v", err)
	}

	// Newest first: the create of delta by the bootstrap admin, then the
	// create of gamma with the grant of ann. The seeds come before them.
	want := []string{"namespace:delta", "grant:" + list0(t, f).ID + " principal:prn-ann admin gamma"}
	if len(listing.Entries) < len(want) {
		t.Fatalf("server entries = %+v, want at least %d", listing.Entries, len(want))
	}

	for i, object := range want {
		e := listing.Entries[i]
		if e.Object != object || e.Action != string(identity.ActionServerCreateNamespace) {
			t.Errorf("entry %d = %+v, want the namespace create %q", i, e, object)
		}
	}
}

// list0 returns the one grant on gamma that is not a housekeeping grant.
func list0(t *testing.T, f accessFixture) grantDoc {
	t.Helper()

	var list grantListDoc
	f.as(t, "ann", apiCall{http.MethodGet, "/api/server/namespaces/gamma/grants", "", http.StatusOK}, &list)

	people := otherGrants(list.Grants)
	if len(people) != 1 {
		t.Fatalf("gamma grants = %+v, want one grant that is not a housekeeping grant", people)
	}

	return people[0]
}

// housekeepingNamespaceRoles maps the subject of each housekeeping principal
// that acts inside a namespace to the role of its grant.
func housekeepingNamespaceRoles() map[string]string {
	roles := map[string]string{}

	for _, p := range principal.HousekeepingPurposes() {
		if p.ActsInsideNamespace() {
			roles["principal:"+p.ID()] = p.NamespaceRole()
		}
	}

	return roles
}

// housekeepingGrants returns the grants of the housekeeping principals that
// act inside a namespace.
func housekeepingGrants(grants []grantDoc) []grantDoc {
	roles := housekeepingNamespaceRoles()

	return grantsWhere(grants, func(subject string) bool {
		_, ok := roles[subject]

		return ok
	})
}

// otherGrants returns the grants that are not grants of the housekeeping
// principals that act inside a namespace.
func otherGrants(grants []grantDoc) []grantDoc {
	roles := housekeepingNamespaceRoles()

	return grantsWhere(grants, func(subject string) bool {
		_, ok := roles[subject]

		return !ok
	})
}

// grantsWhere returns the grants whose subject keep accepts.
func grantsWhere(grants []grantDoc, keep func(subject string) bool) []grantDoc {
	var out []grantDoc

	for i := range grants {
		if keep(grants[i].Subject) {
			out = append(out, grants[i])
		}
	}

	return out
}

// checkHousekeepingGrants checks that a created namespace has one grant for
// each housekeeping principal that acts inside a namespace, with its role.
func checkHousekeepingGrants(t *testing.T, name string, grants []grantDoc) {
	t.Helper()

	roles := housekeepingNamespaceRoles()
	if len(grants) != len(roles) {
		t.Fatalf("%s housekeeping grants = %+v, want %d", name, grants, len(roles))
	}

	for i := range grants {
		if roles[grants[i].Subject] != grants[i].Role {
			t.Errorf("%s grant %+v, want role %q", name, grants[i], roles[grants[i].Subject])
		}
	}
}

// TestGrantChangesWriteAuditEntries checks one entry for each grant and
// revoke, with the whole tuple, and one failure entry for a refused grant.
func TestGrantChangesWriteAuditEntries(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)

	var g grantDoc
	f.as(t, "alice", apiCall{
		http.MethodPost, "/api/server/namespaces/acme/grants", `{"subject":"principal:prn-bob","role":"viewer"}`,
		http.StatusCreated,
	}, &g)
	f.as(t, "alice", apiCall{
		http.MethodPost, "/api/server/namespaces/acme/grants", `{"subject":"principal:prn-bob","role":"viewer"}`,
		http.StatusConflict,
	}, nil)
	f.as(
		t,
		"alice",
		apiCall{http.MethodDelete, "/api/server/namespaces/acme/grants/" + g.ID, "", http.StatusNoContent},
		nil,
	)

	// A grant on a namespace writes its entries in that namespace, so the
	// auditor of the namespace sees them.
	listing, err := f.store.List(t.Context(), "acme", audit.Page{Size: audit.DefaultPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list acme entries: %v", err)
	}

	tuple := "grant:" + g.ID + " principal:prn-bob viewer acme"
	want := []struct {
		object  string
		outcome audit.Outcome
	}{
		{tuple, audit.OutcomeSuccess},
		{"grants acme principal:prn-bob viewer", audit.OutcomeFailure},
		{tuple, audit.OutcomeSuccess},
	}

	// Newest first. The seeds come before these entries.
	if len(listing.Entries) < len(want) {
		t.Fatalf("acme entries = %+v, want at least %d", listing.Entries, len(want))
	}

	for i, w := range want {
		e := listing.Entries[i]
		if e.Object != w.object || e.Outcome != w.outcome || e.Subject != "alice" ||
			e.Action != string(identity.ActionNamespaceManageAccess) {
			t.Errorf("entry %d = %+v, want %q %s", i, e, w.object, w.outcome)
		}
	}
}

func TestAccessRoutesWithoutStore(t *testing.T) {
	t.Parallel()

	h := newPrincipalHandler(t, nil)

	for _, c := range []apiCall{
		{http.MethodGet, "/api/server/roles", "", http.StatusNotImplemented},
		{http.MethodGet, "/api/server/grants", "", http.StatusNotImplemented},
	} {
		if status, body := call(t, h, c); status != c.want {
			t.Fatalf("%s %s answers %d, want %d (%s)", c.method, c.path, status, c.want, body)
		}
	}
}

// decodeInto decodes the JSON text body into out.
func decodeInto(t *testing.T, body string, out any) {
	t.Helper()

	if err := json.Unmarshal([]byte(body), out); err != nil {
		t.Fatalf("decode %q: %v", body, err)
	}
}

func TestGrantPaging(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)

	for _, subject := range []string{"olga", "ann", "bob"} {
		f.as(t, "alice", apiCall{
			http.MethodPost, "/api/server/namespaces/acme/grants",
			`{"subject":"principal:prn-` + subject + `","role":"viewer"}`, http.StatusCreated,
		}, nil)
	}

	var got []string

	path := "/api/server/namespaces/acme/grants?limit=2"

	for path != "" {
		var page grantListDoc
		f.as(t, "alice", apiCall{http.MethodGet, path, "", http.StatusOK}, &page)

		if page.Total != 4 {
			t.Fatalf("total = %d, want 4", page.Total)
		}

		for i := range page.Grants {
			got = append(got, page.Grants[i].Subject+" "+page.Grants[i].Role)
		}

		path = ""
		if page.NextCursor != "" {
			path = "/api/server/namespaces/acme/grants?limit=2&cursor=" + page.NextCursor
		}
	}

	want := []string{
		"principal:prn-alice admin",
		"principal:prn-ann viewer",
		"principal:prn-bob viewer",
		"principal:prn-olga viewer",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("pages = %q, want %q", got, want)
	}

	refusals := []string{
		"limit=0", "limit=0x1", "limit=1001", "cursor=%21",
		"cursor=YQBiAGM", // a NUL in the role: "a\x00b\x00c"
		"cursor=_wBy",    // not UTF-8: "\xff\x00r"
		"cursor=" + strings.Repeat("A", 513),
	}
	for _, bad := range refusals {
		f.as(t, "alice", apiCall{
			http.MethodGet, "/api/server/namespaces/acme/grants?" + bad, "", http.StatusBadRequest,
		}, nil)
	}
}

// TestAccountAdministratorCannotReachOperatorActions proves the three
// refusals of the security review over HTTP: an account administrator
// cannot make a role with an operator action, cannot join a group that
// holds site-administrator, and cannot revoke a site-administrator grant.
// Each answers 403.
func TestAccountAdministratorCannotReachOperatorActions(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)

	var ops struct {
		ID string `json:"id"`
	}
	f.as(t, "admin", apiCall{http.MethodPost, "/api/server/groups", `{"name":"ops"}`, http.StatusCreated}, &ops)

	var grant grantDoc
	f.as(t, "admin", apiCall{
		http.MethodPost, "/api/server/grants",
		`{"subject":"group:` + ops.ID + `#member","role":"site-administrator"}`, http.StatusCreated,
	}, &grant)

	for _, c := range []apiCall{
		{http.MethodPost, "/api/server/roles", `{"name":"restorer","actions":["server:restore"]}`, http.StatusForbidden},
		{
			http.MethodPost, "/api/server/groups/" + ops.ID + "/members", `{"principalID":"prn-ann"}`,
			http.StatusForbidden,
		},
		{http.MethodDelete, "/api/server/grants/" + grant.ID, "", http.StatusForbidden},
		{http.MethodDelete, "/api/server/groups/" + ops.ID, "", http.StatusForbidden},
	} {
		f.as(t, "ann", c, nil)
	}

	f.as(t, "ann", apiCall{http.MethodGet, "/api/server/metrics", "", http.StatusForbidden}, nil)
}

// TestEnableNeedsGrantActions proves that the enable route needs every
// action that the grants of the principal give: an account administrator
// cannot enable a disabled site administrator, but a site administrator
// that is not a bootstrap admin can.
func TestEnableNeedsGrantActions(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)
	f.seed(t, "boss", access.RoleSiteAdministrator, identity.ServerObject())
	f.seed(t, "sam", access.RoleSiteAdministrator, identity.ServerObject())

	_, err := f.store.SweepInactive(t.Context(), accesstoken.Sweep{
		Inactivity: time.Hour,
		Tokens:     false,
		Accounts:   true,
	}, storetest.ServerChange)
	if err != nil {
		t.Fatalf("sweep inactive: %v", err)
	}

	f.as(t, "ann", apiCall{
		method: http.MethodPost, path: "/api/server/principals/prn-boss/enable", body: "",
		want: http.StatusForbidden,
	}, nil)

	boss, err := f.store.GetPrincipal(t.Context(), "prn-boss")
	if err != nil {
		t.Fatalf("get boss: %v", err)
	}

	if boss.DisabledAt.IsZero() {
		t.Fatal("boss is enabled after a refused enable, want disabled")
	}

	f.as(t, "sam", apiCall{
		method: http.MethodPost, path: "/api/server/principals/prn-boss/enable", body: "",
		want: http.StatusOK,
	}, nil)

	boss, err = f.store.GetPrincipal(t.Context(), "prn-boss")
	if err != nil {
		t.Fatalf("get boss: %v", err)
	}

	if !boss.DisabledAt.IsZero() {
		t.Fatal("boss is disabled after an allowed enable, want enabled")
	}
}

// TestDisableNeedsGrantActions proves that the disable route needs every
// action that the grants of the principal give: an account administrator
// cannot disable a site administrator, but a site administrator that is not
// a bootstrap admin can.
func TestDisableNeedsGrantActions(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)
	f.seed(t, "boss", access.RoleSiteAdministrator, identity.ServerObject())
	f.seed(t, "sam", access.RoleSiteAdministrator, identity.ServerObject())

	f.as(t, "ann", apiCall{
		method: http.MethodPost, path: "/api/server/principals/prn-boss/disable", body: "",
		want: http.StatusForbidden,
	}, nil)

	boss, err := f.store.GetPrincipal(t.Context(), "prn-boss")
	if err != nil {
		t.Fatalf("get boss: %v", err)
	}

	if !boss.DisabledAt.IsZero() {
		t.Fatal("boss is disabled after a refused disable, want enabled")
	}

	f.as(t, "sam", apiCall{
		method: http.MethodPost, path: "/api/server/principals/prn-boss/disable", body: "",
		want: http.StatusOK,
	}, nil)

	boss, err = f.store.GetPrincipal(t.Context(), "prn-boss")
	if err != nil {
		t.Fatalf("get boss: %v", err)
	}

	if boss.DisabledAt.IsZero() {
		t.Fatal("boss is enabled after an allowed disable, want disabled")
	}
}

// TestGrantListNamesHoldersAndFilters lists the grants on acme with the
// holder of each, and with the holder and role filters.
func TestGrantListNamesHoldersAndFilters(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)

	var all listedGrantListDoc
	f.as(t, "ann", apiCall{http.MethodGet, "/api/server/namespaces/acme/grants", "", http.StatusOK}, &all)

	if len(all.Grants) != 1 || all.Grants[0].HolderName != "alice" || all.Grants[0].HolderKind != "person" {
		t.Fatalf("grants on acme = %+v, want the grant of alice, a person", all)
	}

	for _, c := range []struct {
		query string
		want  int
	}{
		{"holder=principal:prn-alice", 1},
		{"holder=principal:prn-bob", 0},
		{"role=admin", 1},
		{"role=viewer", 0},
		{"holder=principal:prn-alice&role=admin", 1},
	} {
		var page listedGrantListDoc
		f.as(
			t,
			"ann",
			apiCall{http.MethodGet, "/api/server/namespaces/acme/grants?" + c.query, "", http.StatusOK},
			&page,
		)

		if len(page.Grants) != c.want || page.Total != int64(c.want) {
			t.Errorf("grants with %s = %+v, want %d", c.query, page, c.want)
		}
	}

	for _, query := range []string{
		"holder=alice", "holder=group:x", "role=" + strings.Repeat("r", 129), "role=bad%20role", "role=.viewer",
	} {
		f.as(t, "ann", apiCall{
			http.MethodGet, "/api/server/namespaces/acme/grants?" + query, "", http.StatusBadRequest,
		}, nil)
	}
}

// listedGrantDoc and listedGrantListDoc decode a grant list with the
// holders.
type listedGrantDoc struct {
	ID         string `json:"id"`
	HolderName string `json:"holderName"`
	HolderKind string `json:"holderKind"`
}

type listedGrantListDoc struct {
	Grants []listedGrantDoc `json:"grants"`
	Total  int64            `json:"total"`
}

// TestEscalationRefusalIsAudited proves the domain layer of the denial audit:
// a grant that gives more than the granter holds answers 403 and writes a
// denied entry with the reason of the escalation.
func TestEscalationRefusalIsAudited(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)

	// ann holds no operator action, so she cannot give one.
	f.as(t, "ann", apiCall{
		http.MethodPost, "/api/server/grants", `{"subject":"principal:prn-bob","role":"installation-operator"}`,
		http.StatusForbidden,
	}, nil)

	listing, err := f.store.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}

	var denied []audit.Entry

	for _, e := range listing.Entries {
		if e.Outcome == audit.OutcomeDenied && e.Subject == "ann" {
			denied = append(denied, e)
		}
	}

	if len(denied) != 1 {
		t.Fatalf("denied entries of ann = %+v, want one", denied)
	}

	if !strings.Contains(denied[0].Reason, "outside the reach of the caller: ") ||
		!strings.Contains(denied[0].Reason, "server:backup on the installation") {
		t.Fatalf("reason = %q, want the missing actions of the escalation", denied[0].Reason)
	}
}

// consoleOf returns the console sign-in of the fixture, or nil for a fixture
// of a server with no public URL.
func consoleOf(parts accessFixtureParts, in *apiserver.SignIn) *apiserver.SignIn {
	if parts.noSignIn != "" {
		return nil
	}

	return in
}

// conditionOf returns the console sign-in condition of the fixture.
func conditionOf(parts accessFixtureParts) consolesignin.Condition {
	if parts.noSignIn != "" {
		return parts.noSignIn
	}

	return consolesignin.Stored
}

// readFailStore is the store of the access service. A non-nil err fails each
// read of a grant by ID.
type readFailStore struct {
	*sqlite.Store

	err error
	// afterRevoke runs after each committed revoke of a grant. A test cancels
	// the request there, as a client that leaves after the commit does.
	afterRevoke func()
}

func (s readFailStore) RevokeGrant(
	ctx context.Context, id string, fence namespace.Fence, e audit.Entry, check access.GrantCheck,
) error {
	err := s.Store.RevokeGrant(ctx, id, fence, e, check)
	if err != nil {
		return fmt.Errorf("revoke the grant in the store: %w", err)
	}

	if s.afterRevoke != nil {
		s.afterRevoke()
	}

	return nil
}

func (s readFailStore) GetGrant(ctx context.Context, id string) (access.Grant, error) {
	if s.err != nil {
		return access.Grant{}, s.err
	}

	return s.Store.GetGrant(ctx, id)
}

// hookedTokenStore is the token store of the token service of the fixture. A
// non-nil onList runs at the start of each list of the tokens, and its error
// is the error of the list. A non-nil beforeWrite runs before each create and
// each rotation of a token reaches the store.
type hookedTokenStore struct {
	*sqlite.Store

	onList      func(ctx context.Context) error
	beforeWrite func()
}

func (s hookedTokenStore) CreateToken(
	ctx context.Context, t accesstoken.Token, d accesstoken.Digest, e audit.Entry, check accesstoken.IssueCheck,
) error {
	if s.beforeWrite != nil {
		s.beforeWrite()
	}

	if err := s.Store.CreateToken(ctx, t, d, e, check); err != nil {
		return fmt.Errorf("create the access token in the store: %w", err)
	}

	return nil
}

func (s hookedTokenStore) RotateToken(
	ctx context.Context, r accesstoken.Replacement, e audit.Entry, check accesstoken.IssueCheck,
) error {
	if s.beforeWrite != nil {
		s.beforeWrite()
	}

	if err := s.Store.RotateToken(ctx, r, e, check); err != nil {
		return fmt.Errorf("rotate the access token in the store: %w", err)
	}

	return nil
}

func (s hookedTokenStore) ListTokens(ctx context.Context, q accesstoken.Query) ([]accesstoken.Token, int64, error) {
	if s.onList != nil {
		if err := s.onList(ctx); err != nil {
			return nil, 0, err
		}
	}

	rows, total, err := s.Store.ListTokens(ctx, q)
	if err != nil {
		return nil, 0, fmt.Errorf("list the access tokens in the store: %w", err)
	}

	return rows, total, nil
}
