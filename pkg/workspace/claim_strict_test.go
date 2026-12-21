package workspace_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
	"opendustpan.org/opendustpan/pkg/workspace/workspacetest"
)

// errPlanStore is the error of a plan store that does not answer.
var errPlanStore = errors.New("the plan store does not answer")

// planFunc is a ClaimPlans of one function.
type planFunc func(ctx context.Context) (workspace.ClaimPlan, error)

func (f planFunc) ReadClaimPlan(
	ctx context.Context, _ namespace.Name, _ workspace.ID, _ string,
) (workspace.ClaimPlan, error) {
	return f(ctx)
}

// planAnswer returns a ClaimPlans that always gives the same answer.
//
//nolint:ireturn // The table holds the port, also with no reader.
func planAnswer(id string, data bool, err error) workspace.ClaimPlans {
	return planFunc(func(context.Context) (workspace.ClaimPlan, error) {
		return workspace.ClaimPlan{ID: id, ReadsDataSource: data}, err
	})
}

// registryWith returns a registry over the store of the fixture that reads
// plans. The current state version is the base of the fixture.
func (f *claimFixture) registryWith(t *testing.T, plans workspace.ClaimPlans) *workspace.ClaimRegistry {
	t.Helper()

	if f.store == nil {
		f.store = workspace.NewMemoryClaimStore(f.workspaces)
		f.store.SetCurrentVersions(func(context.Context, workspace.ID) workspace.StateVersionID { return f.base })
	}

	r, err := workspace.NewClaimRegistry(workspace.ClaimRegistryConfig{
		Workspaces: f.workspaces, Versions: f.versions, Deleted: f.deleted, Manual: nil, Plans: plans, Store: f.store,
		Now: func() time.Time { return time.UnixMilli(1_700_000_000_000).UTC() }, Lease: 0,
	})
	if err != nil {
		t.Fatalf("registry: %v", err)
	}

	return r
}

// TestRegisterStrictHostile sends each answer of a plan reader that proves
// nothing. Every one gives a claim that takes turns, never a claim that is
// compared by its addresses.
func TestRegisterStrictHostile(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		plans workspace.ClaimPlans
		plan  string
		want  workspace.StrictCase
	}{
		"managed plan":            {planAnswer("pln-1", false, nil), "pln-1", workspace.StrictNone},
		"data source":             {planAnswer("pln-1", true, nil), "pln-1", workspace.StrictDataSource},
		"no reader":               {nil, "", workspace.StrictDataSourceUnproven},
		"unproven plan":           {planAnswer("", false, workspace.ErrClaimPlanUnproven), "", workspace.StrictDataSourceUnproven},
		"plan store down":         {planAnswer("", false, errPlanStore), "", workspace.StrictDataSourceUnproven},
		"error with a plan":       {planAnswer("pln-1", false, errPlanStore), "", workspace.StrictDataSourceUnproven},
		"plan with no ID":         {planAnswer("", false, nil), "", workspace.StrictDataSourceUnproven},
		"data source with no ID":  {planAnswer("", true, nil), "", workspace.StrictDataSourceUnproven},
		"canceled by the storage": {planAnswer("pln-1", false, context.Canceled), "", workspace.StrictDataSourceUnproven},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newClaimFixture()
			r := f.registryWith(t, tc.plans)

			got := f.register(t, r, "job-1", "aws_instance.a")
			if got.StrictCase != tc.want || got.PlanID != tc.plan {
				t.Fatalf(
					"claim = case %q, plan %q; want case %q, plan %q",
					got.StrictCase,
					got.PlanID,
					tc.want,
					tc.plan,
				)
			}
		})
	}
}

// TestRegisterStrictEndsWithTheContext proves that the end of the request is
// an error, and that it stores no claim.
func TestRegisterStrictEndsWithTheContext(t *testing.T) {
	t.Parallel()

	f := newClaimFixture()
	ctx, cancel := context.WithCancel(t.Context())
	r := f.registryWith(t, planFunc(func(context.Context) (workspace.ClaimPlan, error) {
		cancel()

		return workspace.ClaimPlan{ID: "pln-1", ReadsDataSource: false}, nil
	}))

	_, err := r.Register(ctx, &workspace.RegisterClaimRequest{
		ViaJobToken: false, Audit: claimAudit(), WorkspaceID: f.ws, Base: f.base,
		Addresses: []string{"aws_instance.a"}, Principal: "ada", JobID: "job-1", Replace: false, Trigger: "",
	}, f.fence)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("register = %v, want context.Canceled", err)
	}

	if got := f.list(t, r); len(got) != 0 {
		t.Fatalf("claims = %+v, want none", got)
	}
}

// TestApplyClaimOfAnotherPlan proves that an accepted claim passes the apply of
// its own plan alone: a job that planned again needs a new claim.
func TestApplyClaimOfAnotherPlan(t *testing.T) {
	t.Parallel()

	const planned = "pln-1"

	for name, tc := range map[string]struct {
		plans  workspace.ClaimPlans
		newest string
		want   error
	}{
		"the plan of the claim":              {planAnswer(planned, false, nil), planned, nil},
		"a newer plan":                       {planAnswer(planned, false, nil), "pln-2", workspace.ErrClaimRequired},
		"no plan any more":                   {planAnswer(planned, false, nil), "", workspace.ErrClaimRequired},
		"a newer plan after a data source":   {planAnswer(planned, true, nil), "pln-2", workspace.ErrClaimRequired},
		"the plan of a data source claim":    {planAnswer(planned, true, nil), planned, nil},
		"a plan that the server cannot read": {nil, planned, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newClaimFixture()
			r := f.registryWith(t, tc.plans)
			f.register(t, r, "job-1", "aws_instance.a")

			got := r.ApplyClaim(t.Context(), f.ws, "job-1", tc.newest)
			if !errors.Is(got, tc.want) || (tc.want == nil && got != nil) {
				t.Fatalf("apply claim = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestRegisterAfterAnotherPlan proves that a job that planned again does not
// get its old claim back as a retry.
func TestRegisterAfterAnotherPlan(t *testing.T) {
	t.Parallel()

	f := newClaimFixture()
	first := f.register(t, f.registryWith(t, workspacetest.ManagedPlans()), "job-1", "aws_instance.a")

	overlap := f.refuse(t, f.registryWith(t, planAnswer("pln-2", false, nil)), "job-1", "aws_instance.a")
	if overlap.Blocker != first.ID || overlap.Refused.PlanID != "pln-2" {
		t.Fatalf("second plan = %+v, want a refusal behind the claim %s of the first plan", overlap, first.ID)
	}
}
