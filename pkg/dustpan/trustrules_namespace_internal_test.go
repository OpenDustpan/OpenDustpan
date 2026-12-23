package dustpan

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/internal/trustrulesvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/trustrule"
)

// trustNamespaceNow is the fixed clock of the trust rule namespace tests.
func trustNamespaceNow() time.Time {
	return time.Date(2026, 10, 20, 8, 0, 0, 0, time.UTC)
}

// errTrustUndecided is an error of the authorizer that is not a refusal.
var errTrustUndecided = errors.New("the authorizer could not decide")

// undecidedAuthorizer answers errTrustUndecided for every check.
type undecidedAuthorizer struct{}

func (undecidedAuthorizer) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return errTrustUndecided
}

func (undecidedAuthorizer) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	return identity.Scope{Namespaces: nil, Collections: nil, Units: nil, Principals: nil}, nil
}

// trustNamespaceWorld is a trust rule service over a real store with the
// namespace acme, and a person with a fresh session and no grant.
type trustNamespaceWorld struct {
	st     *sqlite.Store
	cfg    *settings
	svc    services
	ns     namespace.Namespace
	caller identity.Principal
}

func newTrustNamespaceWorld(t *testing.T) *trustNamespaceWorld {
	t.Helper()

	st := openCollectionStore(t)
	ns := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: trustNamespaceNow(), Name: "acme", PrimaryInstallation: "local",
		FailoverVersion: 1, Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}
	if err := st.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatal(err)
	}

	namespaces, err := namespace.NewService(namespace.Config{Store: st, Now: nil, Installation: "local"})
	if err != nil {
		t.Fatal(err)
	}

	var svc services
	svc.namespaces = namespaces

	cfg := defaultSettings()
	cfg.namespaceStore = st
	cfg.trustRules.store = st.TrustRules()
	cfg.authorizer = identity.AdminOnly{}
	cfg.publicURL = "https://api.example.com"
	cfg.now = trustNamespaceNow
	cfg.sessionCookies = trustNamespaceSessions(t, st)

	caller := identity.Principal{
		Subject: "ada", DisplayName: "ada", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: identity.KindPerson,
		Credential: identity.CredentialSession, JobID: "",
	}

	return &trustNamespaceWorld{st: st, cfg: cfg, svc: svc, ns: ns, caller: caller}
}

// trustNamespaceSessions returns the session check of a server whose built-in
// MFA is off, so the age of the sign-in decides the fresh step.
func trustNamespaceSessions(t *testing.T, st *sqlite.Store) *sessionauth.Checker {
	t.Helper()

	sessions, err := session.NewSessions(session.SessionsConfig{
		Store: st, Providers: nil, Inactivity: nil, Now: trustNamespaceNow,
	})
	if err != nil {
		t.Fatal(err)
	}

	checker, err := sessionauth.New(sessions, []string{"https://api.example.com"})
	if err != nil {
		t.Fatal(err)
	}

	return checker
}

func (w *trustNamespaceWorld) service(t *testing.T) *trustrulesvc.Service {
	t.Helper()

	rules, err := newTrustRuleService(w.svc, w.cfg, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	return rules
}

// freshContext returns the test context with a session that signed in at
// the fixed clock.
func freshContext(t *testing.T) context.Context {
	t.Helper()

	return sessionauth.WithSignIn(
		sessionauth.WithSession(t.Context()), sessionauth.SignIn{
			At: trustNamespaceNow(), Provider: "test",
			Fresh: sessionauth.FreshFact{MFAAt: time.Time{}, At: time.Time{}, Kind: session.FreshNone},
			Owner: session.Owner{
				ActiveAt: time.Time{}, DisabledAt: time.Time{}, ID: "", Subject: "", DisplayName: "",
				Kind: "", BreakGlass: false,
			},
		},
	)
}

func (w *trustNamespaceWorld) save(ctx context.Context, rules *trustrulesvc.Service) error {
	var template audit.Entry

	var fields trustrule.BundleFields

	_, err := rules.SaveBundle(ctx, w.caller, template, w.ns.Name, fields)

	return err
}

// checkLastDenial checks that the last entry of acme is the refusal of the
// namespace action, at sequence 1, with reason.
func (w *trustNamespaceWorld) checkLastDenial(t *testing.T, reason string) {
	t.Helper()

	e, ok, err := w.st.LastEntry(t.Context(), w.ns.Name)
	if err != nil || !ok || e.Sequence != 1 || e.Subject != w.caller.Subject ||
		e.Action != string(identity.ActionNamespaceManageTrustRules) ||
		e.Object != identity.NamespaceObject(w.ns.Name).String() || e.Outcome != audit.OutcomeDenied ||
		e.Reason != reason {
		t.Fatalf("last entry: action %q, outcome %q, reason %q, sequence %d, found %t, error %v",
			e.Action, e.Outcome, e.Reason, e.Sequence, ok, err)
	}
}

// TestTrustNamespaceDenialAudit calls the service without a route guard.
// The refusal must reach the audit log of the target namespace once.
func TestTrustNamespaceDenialAudit(t *testing.T) {
	t.Parallel()

	w := newTrustNamespaceWorld(t)

	if err := w.save(freshContext(t), w.service(t)); !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("save: %v, want permission denied", err)
	}

	w.checkLastDenial(t, refusal.ReasonPolicy)
}

// TestTrustNamespaceUndecidedAudit gives the service an authorizer that
// cannot decide. The write must fail closed, and the refusal must reach the
// audit log with the fixed reason of a failed check.
func TestTrustNamespaceUndecidedAudit(t *testing.T) {
	t.Parallel()

	w := newTrustNamespaceWorld(t)
	w.cfg.authorizer = undecidedAuthorizer{}

	if err := w.save(freshContext(t), w.service(t)); !errors.Is(err, errTrustUndecided) {
		t.Fatalf("save: %v, want the error of the authorizer", err)
	}

	w.checkLastDenial(t, refusal.ReasonFailed)

	if _, err := w.st.TrustRules().GetBundle(t.Context(), w.ns.Name); !errors.Is(err, trustrule.ErrNotFound) {
		t.Fatalf("bundle: %v, want no bundle", err)
	}
}

// TestTrustNamespaceNoSessionCheck proves that a server with no console sign-in
// refuses the fresh step of a trust rule write, also for a new sign-in.
func TestTrustNamespaceNoSessionCheck(t *testing.T) {
	t.Parallel()

	w := newTrustNamespaceWorld(t)
	w.cfg.sessionCookies = nil

	if err := w.save(freshContext(t), w.service(t)); !errors.Is(err, trustrulesvc.ErrFreshRequired) {
		t.Fatalf("save: %v, want %v", err, trustrulesvc.ErrFreshRequired)
	}
}

// TestTrustRuleServiceNeedsAuthorizer checks that a server with no
// authorizer refuses to build the service, so that no write reaches a nil
// authorizer.
func TestTrustRuleServiceNeedsAuthorizer(t *testing.T) {
	t.Parallel()

	w := newTrustNamespaceWorld(t)
	w.cfg.authorizer = nil

	if _, err := newTrustRuleService(w.svc, w.cfg, nil, nil); !errors.Is(err, trustrule.ErrMissingDependency) {
		t.Fatalf("service: %v, want %v", err, trustrule.ErrMissingDependency)
	}
}

// TestTrustNamespaceDenialLimiter sends many refused writes in one window.
// The refusals must go through the one limiter of the server, which writes
// one entry and counts the others.
func TestTrustNamespaceDenialLimiter(t *testing.T) {
	t.Parallel()

	w := newTrustNamespaceWorld(t)
	w.cfg.denialLimiter = denylimit.New(denylimit.Config{
		Window: time.Hour, MaxKeys: 0, MaxFlush: 0, MaxKeysPerPrincipal: 0,
		Now: trustNamespaceNow,
	})
	rules := w.service(t)

	for range 20 {
		if err := w.save(freshContext(t), rules); !errors.Is(err, identity.ErrDenied) {
			t.Fatalf("save: %v, want permission denied", err)
		}
	}

	w.checkLastDenial(t, refusal.ReasonPolicy)

	if n := w.cfg.denialLimiter.Len(); n != 1 {
		t.Fatalf("keys of the server limiter = %d, want 1", n)
	}
}
