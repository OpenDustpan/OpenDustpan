package dustpan

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// TestJobServiceRefusesAPrincipalThatThePoliciesCannotName proves, with no access
// limit stored and with grants that allow each action, that the job service refuses a
// principal that the policies cannot name or that may not act. The check of the limits
// does not do it, because no limit covers the unit.
func TestJobServiceRefusesAPrincipalThatThePoliciesCannotName(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		mod  func(p *identity.Principal)
		want error
	}{
		"a person":        {func(*identity.Principal) {}, nil},
		"the first token": {func(p *identity.Principal) { p.Subject, p.Kind = "admin", "" }, nil},
		"an agent": {
			func(p *identity.Principal) { p.Kind = identity.KindAgent }, identity.ErrDenied,
		},
		"a service of the server": {
			func(p *identity.Principal) {
				p.Kind, p.Credential = identity.KindService, identity.CredentialServer
			}, nil,
		},
		"a person with the credential of the server": {
			func(p *identity.Principal) {
				p.Credential = identity.CredentialServer
			}, identity.ErrDenied,
		},
		"an unknown kind": {
			func(p *identity.Principal) { p.Kind = "robot" }, identity.ErrDenied,
		},
		"an unknown credential": {
			func(p *identity.Principal) { p.Credential = "badge" }, identity.ErrDenied,
		},
		"a job token of no job": {
			func(p *identity.Principal) { p.Credential, p.JobID = identity.CredentialJobToken, "job-gone" }, identity.ErrDenied,
		},
		"a person with no record": {
			func(p *identity.Principal) { p.Subject = "nobody" }, identity.ErrDenied,
		},
		"a disabled person": {
			func(p *identity.Principal) { p.Subject = "eve" }, identity.ErrDenied,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			env, unitID := limitedNetwork(t, "", "")
			env.cfg.authorizer = &recordAuthorizer{calls: nil, err: nil}
			createPersons(t, &env)

			p := adaPrincipal()
			tc.mod(&p)

			unit, err := (jobUnits{facts: newInventoryFacts(env.cfg)}).UnitByID(t.Context(), env.ns.Name, unitID)
			if err != nil {
				t.Fatalf("UnitByID: %v", err)
			}

			err = newUnitLimits(env.cfg, env.svc.gates).Authorize(t.Context(), p, identity.ActionUnitRunPlan, unit)
			if !errors.Is(err, tc.want) {
				t.Errorf("Authorize on a live unit = %v, want %v", err, tc.want)
			}

			deleteNetwork(t, &env)

			limits := newDeletedUnitLimits(env.cfg, env.svc.gates, env.store)

			err = limits.checkDeletedUnit(t.Context(), p, job.ActionJobCancel, env.ns.Name, unitID)
			if !errors.Is(err, tc.want) {
				t.Errorf("checkDeletedUnit = %v, want %v", err, tc.want)
			}
		})
	}
}

// TestPrincipalCheckNeedsAStoreOfPrincipals proves that a server that keeps no
// principals refuses each one.
func TestPrincipalCheckNeedsAStoreOfPrincipals(t *testing.T) {
	t.Parallel()

	err := newPrincipalCheck(new(settings))(t.Context(), adaPrincipal())
	if !errors.Is(err, identity.ErrDenied) {
		t.Errorf("principal check = %v, want %v", err, identity.ErrDenied)
	}
}

// createPersons stores ada, and eve who is disabled.
func createPersons(t *testing.T, env *artifactEnv) {
	t.Helper()

	at := time.Date(2026, time.December, 27, 0, 0, 0, 0, time.UTC)

	for _, subject := range []string{"ada", "eve"} {
		p := principal.Principal{
			CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: "prn-" + subject, Subject: subject,
			DisplayName: "", Kind: principal.KindPerson, Source: principal.SourceLocal, Namespace: "",
			GroupCount: 0, BreakGlass: false,
		}

		err := env.store.CreatePrincipal(t.Context(), p, storetest.ServerChange(at, principal.Ref(p.ID)))
		if err != nil {
			t.Fatalf("create principal %q: %v", subject, err)
		}
	}

	err := env.store.DisablePrincipal(t.Context(), "prn-eve", storetest.ServerChange(at, principal.Ref("prn-eve")))
	if err != nil {
		t.Fatalf("disable eve: %v", err)
	}
}

// knowsAll is a principalCheck that accepts each principal.
func knowsAll(context.Context, identity.Principal) error { return nil }
