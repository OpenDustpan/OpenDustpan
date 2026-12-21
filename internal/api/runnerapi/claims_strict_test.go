package runnerapi_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
	"opendustpan.org/opendustpan/pkg/workspace"
	"opendustpan.org/opendustpan/pkg/workspace/workspacetest"
)

// worldPlans is the plan reader of the claims route tests. A job that a test
// did not set has a plan of managed resources.
type worldPlans struct {
	mu   sync.Mutex
	data map[string]bool
	gone map[string]bool
}

func (p *worldPlans) ReadClaimPlan(
	ctx context.Context, ns namespace.Name, ws workspace.ID, jobID string,
) (workspace.ClaimPlan, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.gone[jobID] {
		return workspace.ClaimPlan{ID: "", ReadsDataSource: false}, workspace.ErrClaimPlanUnproven
	}

	plan, err := workspacetest.ManagedPlans().ReadClaimPlan(ctx, ns, ws, jobID)
	plan.ReadsDataSource = p.data[jobID]

	return plan, err
}

// TestRegisterStrictClaimHostile proves that the route refuses each pair of
// claims with a strict case, although their addresses are disjoint: the answer
// is 409 and names the blocker and the case, the job is blocked, and the audit
// entry of the refusal has the outcome denied. A caller cannot set the case.
func TestRegisterStrictClaimHostile(t *testing.T) {
	t.Parallel()

	const holder, newcomer = "job-1", "job-2"

	for name, tc := range map[string]struct {
		set  func(p *worldPlans)
		want workspace.StrictCase
	}{
		"strict newcomer":   {func(p *worldPlans) { p.data[newcomer] = true }, workspace.StrictDataSource},
		"strict holder":     {func(p *worldPlans) { p.data[holder] = true }, workspace.StrictDataSource},
		"unproven newcomer": {func(p *worldPlans) { p.gone[newcomer] = true }, workspace.StrictDataSourceUnproven},
		"unproven holder":   {func(p *worldPlans) { p.gone[holder] = true }, workspace.StrictDataSourceUnproven},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newClaimWorld(t, allowAllAuthorizer{})
			tc.set(w.plans)

			first := w.registerClaim(t, holder, "aws_instance.a")
			refusal := w.refuseOverlap(t, "aws_instance.z")

			if refusal.Code != protocol.ErrorClaimOverlap || !strings.Contains(refusal.Message, first.ID) ||
				!strings.Contains(refusal.Message, string(tc.want)) {
				t.Fatalf("refusal = %+v, want the blocker %s and the case %s", refusal, first.ID, tc.want)
			}

			stored := w.listClaims(t).Claims[1]
			if stored.State != "refused" || stored.Blocker != first.ID || stored.RefusalCase != string(tc.want) ||
				stored.Overlap != "" {
				t.Fatalf("stored refusal = %+v, want the case %s", stored, tc.want)
			}

			reason := job.BlockReason(job.ClaimBlock{Claim: first.ID, Address: "", Case: string(tc.want)})
			if got := w.jobOf(t, newcomer); got.State != job.StateBlocked || got.Reason != reason {
				t.Fatalf("job = %s, reason %q; want blocked with %q", got.State, got.Reason, reason)
			}

			w.wantDeniedCase(t, stored.ID, tc.want)
		})
	}

	t.Run("the body names a case", func(t *testing.T) {
		t.Parallel()

		w := newClaimWorld(t, allowAllAuthorizer{})
		w.plans.data[holder] = true

		body := registerBody(w, holder, "aws_instance.a")
		body["strictCase"] = ""

		status, raw := w.call(t, http.MethodPost, claimPath(w.wsID), w.bearer(holder), body)
		if status != http.StatusBadRequest {
			t.Fatalf("body with a case = %d %s, want 400", status, raw)
		}

		if got := w.registerClaim(t, holder, "aws_instance.a"); got.StrictCase != string(workspace.StrictDataSource) {
			t.Fatalf("claim = %+v, want the case of the plan", got)
		}
	})
}

// wantDeniedCase fails the test unless the entry of the refused claim id names
// the case want, and the audit log holds one denied entry of the job job-2 whose
// reason names the case.
func (w *claimWorld) wantDeniedCase(t *testing.T, id string, want workspace.StrictCase) {
	t.Helper()

	refusals := 0

	for _, e := range w.store.Entries() {
		if e.ObjectID == id && slices.ContainsFunc(e.Changes, func(c audit.Change) bool {
			return c.Key == "refusalCase" && c.New == string(want)
		}) {
			refusals++
		}
	}

	listing, err := w.env.store.audit.List(t.Context(), "acme", audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the audit entries: %v", err)
	}

	denied := 0

	for _, e := range listing.Entries {
		if e.JobID == "job-2" && e.Outcome == audit.OutcomeDenied && strings.Contains(e.Reason, string(want)) {
			denied++
		}
	}

	if refusals != 1 || denied != 1 {
		t.Fatalf("%d refusal entries with the case and %d denied entries of the job, want 1 and 1", refusals, denied)
	}
}
