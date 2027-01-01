package workspace_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/claimplan"
	"opendustpan.org/opendustpan/internal/claimplan/claimplantest"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// errPlanStore is the error of a plan store that does not answer.
var errPlanStore = errors.New("the plan store does not answer")

// planFunc is a ClaimPlans of one function.
type planFunc func(ctx context.Context) (string, bool, error)

func (f planFunc) ReadClaimPlan(
	ctx context.Context, _ namespace.Name, _ workspace.ID, _ string,
) (string, bool, error) {
	return f(ctx)
}

// planAnswer returns a ClaimPlans that always gives the same answer.
func planAnswer(id string, data bool, err error) planFunc {
	return func(context.Context) (string, bool, error) {
		return id, data, err
	}
}

// registryWith returns a registry over the store of the fixture that reads
// plans, for jobs that apply. The current state version is the base of the fixture.
func (f *claimFixture) registryWith(t *testing.T, plans claimplantest.Plans) *workspace.ClaimRegistry {
	t.Helper()

	return f.registryFor(t, plans, answerApplyJob(nil))
}

// registryFor is registryWith with the check checkApplyJob of a job.
func (f *claimFixture) registryFor(
	t *testing.T, plans claimplantest.Plans, checkApplyJob func(context.Context, string, workspace.ID) error,
) *workspace.ClaimRegistry {
	t.Helper()

	if f.store == nil {
		f.store = workspace.NewMemoryClaimStore(f.workspaces)
		f.store.SetCurrentVersions(func(context.Context, workspace.ID) workspace.StateVersionID { return f.base })
	}

	r, err := workspace.NewClaimRegistry(workspace.ClaimRegistryConfig{
		Workspaces: f.workspaces, Versions: f.versions, Deleted: f.deleted, Manual: nil, Plans: plans, Store: f.store,
		CheckApplyJob: checkApplyJob,
		Clock:         nil,
		Now:           func() time.Time { return time.UnixMilli(1_700_000_000_000).UTC() }, Lease: 0,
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
		plans claimplantest.Plans
		plan  string
		want  workspace.StrictCase
	}{
		"managed plan":            {planAnswer("pln-1", false, nil), "pln-1", workspace.StrictNone},
		"data source":             {planAnswer("pln-1", true, nil), "pln-1", workspace.StrictDataSource},
		"no reader":               {nil, "", workspace.StrictDataSourceUnproven},
		"unproven plan":           {planAnswer("", false, claimplan.ErrUnproven), "", workspace.StrictDataSourceUnproven},
		"plan store down":         {planAnswer("", false, errPlanStore), "", workspace.StrictDataSourceUnproven},
		"error with a plan":       {planAnswer("pln-1", false, errPlanStore), "pln-1", workspace.StrictDataSourceUnproven},
		"plan with no ID":         {planAnswer("", false, nil), "", workspace.StrictDataSourceUnproven},
		"data source with no ID":  {planAnswer("", true, nil), "", workspace.StrictDataSourceUnproven},
		"canceled by the storage": {planAnswer("pln-1", false, context.Canceled), "pln-1", workspace.StrictDataSourceUnproven},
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
	r := f.registryWith(t, planFunc(func(context.Context) (string, bool, error) {
		cancel()

		return "pln-1", false, nil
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
		plans  claimplantest.Plans
		newest string
		want   error
	}{
		"the plan of the claim":            {planAnswer(planned, false, nil), planned, nil},
		"a newer plan":                     {planAnswer(planned, false, nil), "pln-2", workspace.ErrClaimRequired},
		"no plan any more":                 {planAnswer(planned, false, nil), "", workspace.ErrClaimRequired},
		"a newer plan after a data source": {planAnswer(planned, true, nil), "pln-2", workspace.ErrClaimRequired},
		"the plan of a data source claim":  {planAnswer(planned, true, nil), planned, nil},
		"a newer plan after an unread one": {
			planAnswer(planned, false, claimplan.ErrUnproven), "pln-2", workspace.ErrClaimRequired,
		},
		"the unread plan of the claim":         {planAnswer(planned, false, claimplan.ErrUnproven), planned, nil},
		"a first plan after a claim with none": {nil, planned, workspace.ErrClaimRequired},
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

// TestRegisterAfterAnotherPlan proves that a job that planned again gets a new
// claim, also on the addresses of its old claim, and that the old claim ends.
func TestRegisterAfterAnotherPlan(t *testing.T) {
	t.Parallel()

	f := newClaimFixture()
	first := f.register(t, f.registryWith(t, claimplantest.Managed), "job-1", "aws_instance.a")
	r := f.registryWith(t, planAnswer("pln-2", false, nil))
	newest := "pln-2"

	f.store.SetNewestPlans(func(namespace.Name, string) string { return newest })

	second := f.register(t, r, "job-1", "aws_instance.a")
	if second.ID == first.ID || second.PlanID != "pln-2" {
		t.Fatalf("second claim = %+v, want a new claim of pln-2", second)
	}

	list := f.list(t, r)
	if len(list) != 2 || list[0].State != workspace.ClaimEnded || list[0].EndedAt.IsZero() ||
		list[1].State != workspace.ClaimAccepted {
		t.Fatalf("claims = %+v, want the first ended and the second accepted", list)
	}

	// The claim of another job never ends this way.
	if overlap := f.refuse(t, r, "job-2", "aws_instance.a"); overlap.Blocker != second.ID {
		t.Fatalf("refusal of job-2 = %+v, want the blocker %s", overlap, second.ID)
	}

	// A third plan ends the second claim alone: the first one ended before.
	newest = "pln-3"
	third := f.register(t, f.registryWith(t, planAnswer("pln-3", false, nil)), "job-1", "aws_instance.a")

	list = f.list(t, r)
	if list[1].State != workspace.ClaimEnded || list[len(list)-1].ID != third.ID {
		t.Fatalf("claims = %+v, want the second ended and the third accepted", list)
	}
}

// TestRefusedJobKeepsItsStrictClaim proves that the check of the job comes before a
// new plan ends the old claim: a job with no apply phase changes no claim, although
// its new plan would end its strict claim, and its plan is not read.
func TestRefusedJobKeepsItsStrictClaim(t *testing.T) {
	t.Parallel()

	f := newClaimFixture()
	first := f.register(t, f.registryWith(t, planAnswer("pln-1", true, nil)), "job-1", "aws_instance.a")

	f.store.SetNewestPlans(func(namespace.Name, string) string { return "pln-2" })

	r := f.registryFor(t, planFunc(func(context.Context) (string, bool, error) {
		t.Error("the registry read the plan of a job with no apply phase")

		return "pln-2", true, nil
	}), answerApplyJob(workspace.ErrClaimNoApply))

	_, err := r.Register(t.Context(), &workspace.RegisterClaimRequest{
		ViaJobToken: true, Audit: claimAudit(), WorkspaceID: f.ws, Base: f.base,
		Addresses: []string{"aws_instance.a"}, Principal: "ada", JobID: "job-1", Replace: false, Trigger: "",
	}, f.fence)
	if !errors.Is(err, workspace.ErrClaimNoApply) {
		t.Fatalf("register = %v, want ErrClaimNoApply", err)
	}

	list := f.list(t, r)
	if len(list) != 1 || list[0].ID != first.ID || list[0].State != workspace.ClaimAccepted ||
		list[0].StrictCase != workspace.StrictDataSource {
		t.Fatalf("claims = %+v, want the first strict claim alone", list)
	}
}

// laxStore is a claim store that ends an old claim without its own checks.
type laxStore struct{ workspace.ClaimStore }

func (s laxStore) WithClaims(
	ctx context.Context, ws workspace.ID, fence namespace.Fence, fn func(tx workspace.ClaimTx) error,
) error {
	return s.ClaimStore.WithClaims(ctx, ws, fence, func(tx workspace.ClaimTx) error { return fn(laxTx{tx}) })
}

type laxTx struct{ workspace.ClaimTx }

func (laxTx) EndSuperseded(context.Context, string, string, time.Time) error { return nil }

func (laxTx) EndExpired(context.Context, string, time.Time) error { return nil }

// TestRegisterWithNoPlanDoesNotRelyOnTheStore proves that the registry alone
// keeps the claim of a job that is planning again.
func TestRegisterWithNoPlanDoesNotRelyOnTheStore(t *testing.T) {
	t.Parallel()

	f := newClaimFixture()
	f.register(t, f.registryWith(t, claimplantest.Managed), "job-1", "aws_instance.a")

	r, err := workspace.NewClaimRegistry(workspace.ClaimRegistryConfig{
		Workspaces: f.workspaces, Versions: f.versions, Deleted: f.deleted, Manual: nil,
		Plans: planAnswer("", false, claimplan.ErrUnproven), Store: laxStore{f.store},
		CheckApplyJob: answerApplyJob(nil),
		Clock:         nil,
		Now:           func() time.Time { return time.UnixMilli(1_700_000_000_000).UTC() }, Lease: 0,
	})
	if err != nil {
		t.Fatalf("registry: %v", err)
	}

	_, err = r.Register(t.Context(), &workspace.RegisterClaimRequest{
		ViaJobToken: false, Audit: claimAudit(), WorkspaceID: f.ws, Base: f.base,
		Addresses: []string{"aws_instance.a"}, Principal: "ada", JobID: "job-1", Replace: false, Trigger: "",
	}, f.fence)
	if !errors.Is(err, workspace.ErrClaimPlanChanged) {
		t.Fatalf("register = %v, want ErrClaimPlanChanged", err)
	}
}

// TestRegisterRetryReadsThePlanAgain proves that a retry gets the stored claim
// when the server reads the same plan better or worse than the first time, and
// that no answer about the plan is an error that stores and ends nothing.
func TestRegisterRetryReadsThePlanAgain(t *testing.T) {
	t.Parallel()

	good, bad := planAnswer("pln-1", false, nil), planAnswer("pln-1", false, claimplan.ErrUnproven)

	for name, tc := range map[string][2]claimplantest.Plans{
		"worse":  {good, bad},
		"better": {bad, good},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newClaimFixture()
			first := f.register(t, f.registryWith(t, tc[0]), "job-1", "aws_instance.a")

			again := f.register(t, f.registryWith(t, tc[1]), "job-1", "aws_instance.a")
			if again.ID != first.ID || again.StrictCase != first.StrictCase {
				t.Fatalf("retry = %+v, want the stored claim %+v", again, first)
			}

			down := f.registryWith(t, planAnswer("", false, namespace.ErrUnavailable))

			_, err := down.Register(t.Context(), &workspace.RegisterClaimRequest{
				ViaJobToken: false, Audit: claimAudit(), WorkspaceID: f.ws, Base: f.base,
				Addresses: []string{"aws_instance.a"}, Principal: "ada", JobID: "job-1", Replace: false, Trigger: "",
			}, f.fence)
			if !errors.Is(err, namespace.ErrUnavailable) {
				t.Fatalf("register with no answer = %v, want ErrUnavailable", err)
			}

			if list := f.list(t, down); len(list) != 1 || list[0].State != workspace.ClaimAccepted {
				t.Fatalf("claims = %+v, want the first claim alone", list)
			}
		})
	}
}

// TestHoldsWhole proves that a claim of the whole workspace passes only for its own
// job and its own plan while it is accepted.
func TestHoldsWhole(t *testing.T) {
	t.Parallel()

	held := func(mod func(c *workspace.Claim)) *workspace.Claim {
		var c workspace.Claim

		c.JobID, c.PlanID = "job-1", "pln-1"
		c.State, c.StrictCase = workspace.ClaimAccepted, workspace.StrictWholeWorkspace
		mod(&c)

		return &c
	}

	for name, tt := range map[string]struct {
		mod  func(c *workspace.Claim)
		want bool
	}{
		"the claim":      {func(*workspace.Claim) {}, true},
		"another job":    {func(c *workspace.Claim) { c.JobID = "job-2" }, false},
		"another plan":   {func(c *workspace.Claim) { c.PlanID = "pln-0" }, false},
		"an ended claim": {func(c *workspace.Claim) { c.State = workspace.ClaimEnded }, false},
		"another case":   {func(c *workspace.Claim) { c.StrictCase = workspace.StrictDataSource }, false},
	} {
		if got := held(tt.mod).HoldsWhole("job-1", "pln-1"); got != tt.want {
			t.Errorf("%s: HoldsWhole = %v, want %v", name, got, tt.want)
		}
	}

	if held(func(c *workspace.Claim) { c.JobID = "" }).HoldsWhole("", "pln-1") {
		t.Error("a claim with no job holds the workspace for no job")
	}
}

// TestLeaseEnded proves that only an accepted claim with a lease ends by its lease,
// from the end of the lease on.
func TestLeaseEnded(t *testing.T) {
	t.Parallel()

	end := time.UnixMilli(1_700_000_000_000)

	for name, tt := range map[string]struct {
		state workspace.ClaimState
		lease time.Time
		at    time.Time
		want  bool
	}{
		"before the end": {workspace.ClaimAccepted, end, end.Add(-time.Millisecond), false},
		"at the end":     {workspace.ClaimAccepted, end, end, true},
		"after the end":  {workspace.ClaimAccepted, end, end.Add(time.Hour), true},
		"no lease":       {workspace.ClaimAccepted, time.Time{}, end, false},
		"ended already":  {workspace.ClaimEnded, end, end.Add(time.Hour), false},
	} {
		var c workspace.Claim

		c.State, c.LeaseEndsAt = tt.state, tt.lease
		if got := c.LeaseEnded(tt.at); got != tt.want {
			t.Errorf("%s: LeaseEnded = %v, want %v", name, got, tt.want)
		}
	}
}
