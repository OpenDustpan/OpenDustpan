package job_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/plansummary"
	"opendustpan.org/opendustpan/internal/tofuplan"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

type plannerParts struct {
	job.ArtifactReader

	onOpen func()
	opens  int
}

func (p *plannerParts) OpenPlanPart(
	_ context.Context, _ namespace.Name, _ string, _ job.OutputKind,
) (io.ReadCloser, error) {
	p.opens++
	if p.onOpen != nil {
		p.onOpen()
	}
	file, err := os.Open("../../internal/tofuplan/testdata/summary/plan.json")
	if err != nil {
		return nil, fmt.Errorf("open plan fixture: %w", err)
	}
	return file, nil
}

func TestPlannerSummaryAfterQueue(t *testing.T) {
	t.Parallel()
	w := plannerWorld(t)
	grantPlannerViewer(t, w)
	checkSummaryRemoval(t, w, revokePlannerGrant, http.StatusForbidden)
	checkSummaryRemoval(t, groupPlannerWorld(t), removePlannerMember, http.StatusNotFound)
}

func checkSummaryRemoval(t *testing.T, w *housekeepingWorld, remove plannerRemoval, want int) {
	t.Helper()
	r := newRig(t, func(cfg *job.ServiceConfig, fixture *rig) {
		cfg.Authorizer = w.authz
		fixture.store.createErrs = []error{job.ErrLocked}
	})
	j, err := r.svc.Start(t.Context(), actorOf("ada"), r.plan("summary"))
	if err != nil || j.State != job.StateQueued {
		t.Fatalf("queue = %s, %v", j.State, err)
	}

	// Supply the finished phase and its display part in the recording store.
	plan := r.storedPlan()
	j.Phases[0].Plan = &plan
	j.Current, j.State = 1, job.StateSucceeded
	r.store.jobs[j.ID] = j
	parts := new(plannerParts)
	cfg := plannerConfig(t, w, r, r.svc)
	cfg.Artifacts, cfg.PlanReaders = parts, []plansummary.PlanReader{tofuplan.SummaryReader{}}
	h := makePlannerHandler(t, cfg)
	read := func() *httptest.ResponseRecorder { return plannerSummary(t, h, j.ID) }
	if rec := read(); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "terraform_data") {
		t.Fatalf("summary before removal = %d", rec.Code)
	}
	parts.onOpen = func() { remove(t, w) }
	for range 2 {
		rec := read()
		if want == http.StatusForbidden && !strings.Contains(rec.Body.String(), "access.denied") {
			t.Error("missing access.denied")
		}
		if rec.Code != want || strings.Contains(rec.Body.String(), "terraform_data") || parts.opens != 2 {
			t.Errorf("summary after removal = %d, opens %d, want %d and two opens", rec.Code, parts.opens, want)
		}
	}
}

func plannerSummary(t *testing.T, h http.Handler, id job.ID) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(access.WithRequestCache(t.Context()), http.MethodGet,
		"/api/dustpan/v1/namespaces/acme/jobs/"+string(id)+"/plan/summary", nil)
	req.Header.Set("Authorization", "Bearer planner-canary")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func grantPlannerViewer(t *testing.T, w *housekeepingWorld) {
	t.Helper()
	_, err := w.svc.Grant(t.Context(), grantEntry(), bootstrapAdmin(), access.GrantInput{
		ExpiresAt: nil, Object: identity.NamespaceObject("acme"), Role: access.RoleViewer,
		Subject: access.Subject{Kind: access.SubjectPrincipal, ID: "prn-ada"},
	})
	if err != nil {
		t.Fatal(err)
	}
}

// The policy must refuse the read before the handler checks for a plan part.
func checkQueuedSummary(t *testing.T, w *housekeepingWorld, r *rig, id job.ID) {
	t.Helper()
	parts := new(plannerParts)
	cfg := plannerConfig(t, w, r, r.svc)
	cfg.Jobs = w.store.Jobs()
	cfg.Artifacts, cfg.PlanReaders = parts, []plansummary.PlanReader{tofuplan.SummaryReader{}}
	h := makePlannerHandler(t, cfg)
	if rec := plannerSummary(t, h, id); rec.Code != http.StatusNotFound {
		t.Fatalf("hidden job = %d", rec.Code)
	}
	grantPlannerViewer(t, w)
	rec := plannerSummary(t, h, id)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "access.denied") || parts.opens != 0 {
		t.Fatalf("queued plan as viewer = %d, opens %d", rec.Code, parts.opens)
	}
}
