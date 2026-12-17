package dustpan

import (
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// ApplyStartFixture holds a jobs handler, its SQLite store and the caller token.
type ApplyStartFixture struct {
	Handler http.Handler
	Store   job.Store
	Token   string
}

// NewApplyStartFixture selects a caller for an apply request.
func NewApplyStartFixture(t *testing.T, subject string) ApplyStartFixture {
	t.Helper()

	env := artifactWiring(t)
	unit := seedUnit(t, env.store, env.ns, "opentofu", "net")
	seedUnit(t, env.store, env.ns, "pulumi", "app/prod")
	createJobPool(t, env.cfg.runners, env.ns, env.ns.CreatedAt)

	env.cfg.watch = newWorkerWatch(env.cfg)
	env.cfg.settingsConfig = settingsConfig{
		store: env.store.SettingStore(), declarations: access.SettingDeclarations(), static: nil,
	}
	grants := wireAccess(t, env.cfg)
	switch subject {
	case "alice":
		grantApplyTestPlanner(t, &env, grants, unit)
	case "admin":
		auth, err := identity.NewStaticToken("admin", artifactRouteToken)
		if err != nil {
			t.Fatalf("administrator: %v", err)
		}
		env.cfg.authenticator = auth
	default:
		t.Fatalf("unknown caller %q", subject)
	}

	starter, err := newJobService(env.svc, env.cfg)
	if err != nil || starter == nil {
		t.Fatalf("job service: %v", err)
	}
	h, err := newJobsHandler(env.svc, env.cfg, func() {}, starter)
	if err != nil || h == nil {
		t.Fatalf("jobs handler: %v", err)
	}

	return ApplyStartFixture{Handler: h, Store: env.store.Jobs(), Token: artifactRouteToken}
}

func grantApplyTestPlanner(t *testing.T, env *artifactEnv, grants *access.Service, unit identity.Object) {
	t.Helper()
	at := env.ns.CreatedAt
	createPrincipals(t, env.store, at, "alice")
	env.cfg.authenticator = subjectAuthenticator{subject: "alice"}
	in := access.GrantInput{
		Object: identity.NamespaceObject(env.ns.Name), Role: access.RolePlanner, ExpiresAt: nil,
		Subject: access.Subject{Kind: access.SubjectPrincipal, ID: "prn-alice"},
	}
	owner := driftActor().Principal
	if _, err := grants.Grant(t.Context(), nsChange(at, env.ns.Name, "grant:alice"), owner, in); err != nil {
		t.Fatalf("grant planner: %v", err)
	}

	caller, err := env.cfg.authenticator.AuthenticateToken(t.Context(), artifactRouteToken)
	if err != nil {
		t.Fatalf("planner: %v", err)
	}
	if err := grants.Authorizer().Authorize(t.Context(), caller, identity.ActionUnitRunPlan, unit); err != nil {
		t.Fatalf("planner cannot plan: %v", err)
	}
}
