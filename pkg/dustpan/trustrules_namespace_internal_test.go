package dustpan

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/trustrule"
)

// TestTrustNamespaceDenialAudit calls the service without a route guard.
// The refusal must reach the audit log of the target namespace once.
func TestTrustNamespaceDenialAudit(t *testing.T) {
	t.Parallel()
	st := openCollectionStore(t)
	now := time.Now()
	ns := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: now, Name: "acme", PrimaryInstallation: "local", FailoverVersion: 1,
		Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}
	if err := st.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatal(err)
	}
	var svc services
	namespaces, err := namespace.NewService(namespace.Config{Store: st, Now: nil, Installation: "local"})
	if err != nil {
		t.Fatal(err)
	}
	svc.namespaces = namespaces
	cfg := defaultSettings()
	cfg.namespaceStore = st
	cfg.trustRules.store = st.TrustRules()
	cfg.authorizer = identity.AdminOnly{}
	cfg.publicURL = "https://api.example.com"
	rules, err := newTrustRuleService(svc, cfg, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := sessionauth.WithSignIn(sessionauth.WithSession(t.Context()), sessionauth.SignIn{At: now, Provider: "test"})
	caller := identity.Principal{
		Subject: "ada", DisplayName: "ada", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: identity.KindPerson,
		Credential: identity.CredentialSession, JobID: "",
	}
	var template audit.Entry
	var fields trustrule.BundleFields
	_, err = rules.SaveBundle(ctx, caller, template, ns.Name, fields)
	if !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("save: %v, want permission denied", err)
	}
	e, ok, err := st.LastEntry(ctx, ns.Name)
	if err != nil || !ok || e.Sequence != 1 || e.Subject != caller.Subject ||
		e.Action != string(identity.ActionNamespaceManageTrustRules) ||
		e.Object != identity.NamespaceObject(ns.Name).String() || e.Outcome != audit.OutcomeDenied {
		t.Fatalf("last entry: action %q, outcome %q, sequence %d, found %t, error %v",
			e.Action, e.Outcome, e.Sequence, ok, err)
	}
}
