package dustpan

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// TestJobServiceRefusesAutomaticStart sends an automatic start to the job
// service that the server builds. The caller holds the grant to plan, so only
// the refusal of the source stops the start.
func TestJobServiceRefusesAutomaticStart(t *testing.T) {
	t.Parallel()

	env := artifactWiring(t)
	unit := seedUnit(t, env.store, env.ns, "opentofu", "net")
	createJobPool(t, env.cfg.runners, env.ns, env.ns.CreatedAt)
	env.cfg.settingsConfig = settingsConfig{
		store: env.store.SettingStore(), declarations: access.SettingDeclarations(), static: nil,
	}
	grantApplyTestPlanner(t, &env, wireAccess(t, env.cfg), unit)

	starter, err := newJobService(env.svc, env.cfg)
	if err != nil || starter == nil {
		t.Fatalf("job service: %v", err)
	}

	caller, err := env.cfg.authenticator.AuthenticateToken(t.Context(), artifactRouteToken)
	if err != nil {
		t.Fatal(err)
	}

	var (
		a   job.Actor
		req job.StartRequest
	)

	a.Principal = caller
	req.Unit, req.Operation, req.Executor = unit.WithUnitID(""), job.OperationPlan, job.ExecutorRunner

	for name, ref := range map[string]*job.TriggerRef{
		"no trigger": nil,
		"trigger":    {ID: "trg-follow", Saver: "alice"},
	} {
		req.Source, req.Trigger, req.IdempotencyKey = job.SourceTrigger, ref, "key-1"

		_, created, err := starter.StartOnce(t.Context(), a, req)
		if !errors.Is(err, job.ErrInvalid) || errors.Is(err, identity.ErrDenied) || created {
			t.Errorf("%s: StartOnce = created %v, %v, want ErrInvalid", name, created, err)
		}
	}

	// The same request with an allowed source reaches the planner, which finds
	// no code for the unit. So the source is what the service refused.
	req.Source, req.Trigger = job.SourceAPI, nil

	if _, _, err := starter.StartOnce(t.Context(), a, req); !errors.Is(err, job.ErrUnsupported) {
		t.Fatalf("StartOnce with the source api = %v, want the error of the planner", err)
	}
}
