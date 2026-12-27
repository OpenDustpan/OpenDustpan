package runnerapi_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/internal/claimplan"
	"opendustpan.org/opendustpan/internal/claimplan/claimplantest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// worldPlans is the plan reader of the claims route tests. A job that a test
// did not set has a plan of managed resources.
type worldPlans struct {
	mu   sync.Mutex
	data map[string]bool
	gone map[string]bool
	down map[string]bool
}

func (p *worldPlans) ReadClaimPlan(
	_ context.Context, _ namespace.Name, _ workspace.ID, jobID string,
) (string, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.down[jobID] {
		return "", false, namespace.ErrUnavailable
	}

	if p.gone[jobID] {
		return "", false, claimplan.ErrUnproven
	}

	return claimplantest.ManagedID(jobID), p.data[jobID], nil
}

// TestRegisterStrictClaimHostile proves that the route refuses each pair of
// claims with a strict case, although their addresses are disjoint: the answer
// is 409 and names the blocker and the case, the job is blocked, and the audit
// entry of the blocked job has the outcome denied.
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

			w.wantTurns(t, tc.want)
		})
	}
}

// TestRegisterTriesAgain proves that a job store that does not answer, and a job
// that is planning again, give 503. The claim of the job stays, and the job is
// not blocked.
func TestRegisterTriesAgain(t *testing.T) {
	t.Parallel()

	const holder = "job-1"

	for name, set := range map[string]func(p *worldPlans){
		"the job store does not answer": func(p *worldPlans) { p.down[holder] = true },
		"the job is planning again":     func(p *worldPlans) { p.gone[holder] = true },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newClaimWorld(t, allowAllAuthorizer{})
			first := w.registerClaim(t, holder, "aws_instance.a")
			before := w.jobOf(t, holder).State

			set(w.plans)

			status, raw := w.call(t, http.MethodPost, claimPath(w.wsID), w.bearer(holder),
				registerBody(w, holder, "aws_instance.a"))
			if status != http.StatusServiceUnavailable || !strings.Contains(string(raw), protocol.ErrorUnavailable) {
				t.Fatalf("register = %d %s, want 503 %s", status, raw, protocol.ErrorUnavailable)
			}

			if got := w.jobOf(t, holder).State; got != before {
				t.Fatalf("job after the answer = %s, want %s", got, before)
			}

			list, err := w.registry.List(t.Context(), workspace.ID(w.wsID))
			if err != nil || len(list) != 1 || list[0].ID != first.ID || list[0].State != workspace.ClaimAccepted {
				t.Fatalf("claims = %+v, %v; want the first claim alone", list, err)
			}
		})
	}
}

// TestStrictClaimNeedsAnApplyPhase proves that a job with no apply phase registers no
// strict claim, neither when only the handler refuses the job nor when only the
// registry does. The answer is 403 and not a refusal behind another claim, no claim is
// stored, and the refusal has one denied entry.
func TestStrictClaimNeedsAnApplyPhase(t *testing.T) {
	t.Parallel()

	const planJob = "job-2"

	for layer, handler := range map[string]bool{"handler": true, "registry": false} {
		for plan, set := range map[string]func(p *worldPlans){
			"data source": func(p *worldPlans) { p.data[planJob] = true },
			"unproven":    func(p *worldPlans) { p.gone[planJob] = true },
		} {
			t.Run(layer+"/"+plan, func(t *testing.T) {
				t.Parallel()

				log := newTestAudit()
				w := newClaimWorldWith(t, allowAllAuthorizer{},
					func(b runnerapi.JobBlocker) runnerapi.JobBlocker { return b },
					func(cfg *runnerapi.Config) {
						cfg.Audit = log
						if handler {
							cfg.Jobs = planOnlyJobs{JobReader: cfg.Jobs}
						}
					})
				w.applies.refuse.Store(!handler)
				set(w.plans)

				w.wantNoApply(t, log, planJob)
			})
		}
	}
}

// wantNoApply registers a claim of the job planJob, and fails the test unless the
// server refuses it for its missing apply phase, stores no claim and writes one denied
// entry.
func (w *claimWorld) wantNoApply(t *testing.T, log *testAudit, planJob string) {
	t.Helper()

	const reason = "the job has no apply phase"

	status, raw := w.call(t, http.MethodPost, claimPath(w.wsID), w.bearer(planJob),
		registerBody(w, planJob, "aws_instance.a"))
	if status != http.StatusForbidden || !strings.Contains(string(raw), reason) {
		t.Fatalf("register = %d %s, want 403 that says why", status, raw)
	}

	claims, err := w.registry.List(t.Context(), workspace.ID(w.wsID))
	if err != nil || len(claims) != 0 {
		t.Errorf("claims = %+v, %v, want none", claims, err)
	}

	checkClaimDenial(t, w, log, reason)
}

// TestRegisterCannotNameACase proves that a caller cannot set the case of its
// claim: the server ignores the field, and takes the case from the stored plan alone.
func TestRegisterCannotNameACase(t *testing.T) {
	t.Parallel()

	const holder = "job-1"

	for name, tc := range map[string]struct {
		data bool
		sent string
		want workspace.StrictCase
	}{
		"hide the case":   {data: true, sent: "", want: workspace.StrictDataSource},
		"change the case": {data: true, sent: string(workspace.StrictDataSourceUnproven), want: workspace.StrictDataSource},
		"invent a case":   {data: false, sent: string(workspace.StrictDataSource), want: workspace.StrictNone},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newClaimWorld(t, allowAllAuthorizer{})
			w.plans.data[holder] = tc.data

			body := registerBody(w, holder, "aws_instance.a")
			body["strictCase"] = tc.sent

			status, raw := w.call(t, http.MethodPost, claimPath(w.wsID), w.bearer(holder), body)
			if status != http.StatusCreated {
				t.Fatalf("body with a case = %d %s, want 201", status, raw)
			}

			claims := w.listClaims(t).Claims
			if len(claims) != 1 || claims[0].StrictCase != string(tc.want) {
				t.Fatalf("claims = %+v, want one with the case %q of the plan", claims, tc.want)
			}
		})
	}
}

// swapAuthorizer is an authorizer that a test replaces between two requests.
type swapAuthorizer struct{ identity.Authorizer }

// TestReaderSeesTheHolderOfAStrictClaim proves that a person with only unit:read
// sees who holds the workspace. The answer to a refused upload names no claim, so
// this list is where the person finds the claim, its job and its case. A person
// with no action on the workspace sees none of them.
func TestReaderSeesTheHolderOfAStrictClaim(t *testing.T) {
	t.Parallel()

	const holder = "job-1"

	authz := &swapAuthorizer{Authorizer: allowAllAuthorizer{}}
	w := newClaimWorld(t, authz)
	w.plans.data[holder] = true

	claim := w.registerClaim(t, holder, "aws_instance.a")
	names := []string{claim.ID, holder, string(workspace.StrictDataSource)}

	authz.Authorizer = onlyAuthorizer{allowed: identity.ActionUnitRead}

	status, raw := w.call(t, http.MethodGet, claimPath(w.wsID), "token "+adminToken, nil)
	if status != http.StatusOK {
		t.Fatalf("list with unit:read = %d %s, want 200", status, raw)
	}

	for _, want := range names {
		if !strings.Contains(string(raw), want) {
			t.Errorf("list %s holds no %q", raw, want)
		}
	}

	authz.Authorizer = denyAllAuthorizer{}

	status, raw = w.call(t, http.MethodGet, claimPath(w.wsID), "token "+adminToken, nil)
	if status != http.StatusNotFound {
		t.Fatalf("list with no action = %d %s, want 404", status, raw)
	}

	for _, hidden := range names {
		if strings.Contains(string(raw), hidden) {
			t.Errorf("answer %s holds %q", raw, hidden)
		}
	}
}

// wantTurns registers disjoint claims of job-1 and job-2, and fails the test
// unless the second is refused for the case want at each layer.
func (w *claimWorld) wantTurns(t *testing.T, want workspace.StrictCase) {
	t.Helper()

	first := w.registerClaim(t, "job-1", "aws_instance.a")
	refusal := w.refuseOverlap(t, "aws_instance.z")

	if refusal.Code != protocol.ErrorClaimOverlap || !strings.Contains(refusal.Message, first.ID) ||
		!strings.Contains(refusal.Message, string(want)) {
		t.Fatalf("refusal = %+v, want the blocker %s and the case %s", refusal, first.ID, want)
	}

	stored := w.listClaims(t).Claims[1]
	if stored.State != "refused" || stored.Blocker != first.ID || stored.RefusalCase != string(want) ||
		stored.Overlap != "" {
		t.Fatalf("stored refusal = %+v, want the case %s", stored, want)
	}

	reason := job.BlockCaseReason(first.ID, string(want))
	if got := w.jobOf(t, "job-2"); got.State != job.StateBlocked || got.Reason != reason {
		t.Fatalf("job = %s, reason %q; want blocked with %q", got.State, got.Reason, reason)
	}

	w.wantDeniedCase(t, stored.ID, want)
}

// wantDeniedCase fails the test unless the entry of the refused claim id names
// the case want, and the audit log holds one denied entry of the job job-2 whose
// reason names the case.
func (w *claimWorld) wantDeniedCase(t *testing.T, id string, want workspace.StrictCase) {
	t.Helper()

	refusals := 0

	entries := w.store.Entries()
	for i := range entries {
		e := &entries[i]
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

	for i := range listing.Entries {
		e := &listing.Entries[i]
		if e.JobID == "job-2" && e.Outcome == audit.OutcomeDenied && strings.Contains(e.Reason, string(want)) {
			denied++
		}
	}

	if refusals != 1 || denied != 1 {
		t.Fatalf("%d refusal entries with the case and %d denied entries of the job, want 1 and 1", refusals, denied)
	}
}
