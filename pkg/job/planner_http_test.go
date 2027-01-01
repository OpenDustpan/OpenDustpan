package job_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/jobs"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

type plannerLogin struct{}

func (plannerLogin) AuthenticateToken(_ context.Context, token string) (identity.Principal, error) {
	if token != "planner-canary" {
		return identity.Principal{}, identity.ErrUnauthenticated
	}
	return actorOf("ada").Principal, nil
}

type plannerStarter struct {
	job.Starter

	calls int
}

func (s *plannerStarter) StartOnce(ctx context.Context, a job.Actor, req job.StartRequest) (job.Job, bool, error) {
	s.calls++
	return s.Starter.StartOnce(ctx, a, req)
}

func plannerHandler(t *testing.T, w *housekeepingWorld, r *rig, starter job.Starter) http.Handler {
	t.Helper()
	return makePlannerHandler(t, plannerConfig(t, w, r, starter))
}

func plannerConfig(t *testing.T, w *housekeepingWorld, r *rig, starter job.Starter) jobs.Config {
	t.Helper()
	ns, err := namespace.NewService(namespace.Config{Store: w.store, Now: nil, Installation: "test-region"})
	if err != nil {
		t.Fatal(err)
	}
	return jobs.Config{
		Idempotency: nil,

		Edits:      nil,
		Decisions:  nil,
		Namespaces: ns,
		Jobs:       r.store,
		Units:      nil,
		Artifacts:  nil, PlanReaders: nil, PlanRevealers: nil,
		Starter:           starter,
		Principals:        nil,
		Freezes:           nil,
		Workers:           nil,
		Pools:             nil,
		Runners:           nil,
		Authenticator:     plannerLogin{},
		Authorizer:        w.authz,
		Audit:             w.store,
		OnAuditFailure:    nil,
		DenialLimiter:     nil,
		Sessions:          nil,
		Logger:            slog.New(slog.DiscardHandler),
		Logs:              nil,
		Cursors:           nil,
		Approvers:         gate.ApproverPolicy{Production: false, IsDev: nil},
		Now:               nil,
		FreshPolicy:       nil,
		AddressGate:       nil,
		Unstored:          nil,
		UnstoredInstaller: nil,
		LastDurable:       nil,
		StateGuard:        nil,
	}
}

func makePlannerHandler(t *testing.T, cfg jobs.Config) http.Handler {
	t.Helper()
	h, err := jobs.NewHandler(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestPlannerStartHTTP(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		op     string
		status int
		action string
	}{
		{"plan", http.StatusCreated, ""},
		{"apply", http.StatusForbidden, "unit:run-apply"},
		{"destroy", http.StatusForbidden, "unit:run-destroy"},
		{"refresh", http.StatusForbidden, "unit:run-apply"},
		{"operation-canary", http.StatusBadRequest, ""},
	} {
		t.Run(tc.op, func(t *testing.T) {
			t.Parallel()
			w := plannerWorld(t)
			r := newRig(t, func(cfg *job.ServiceConfig, _ *rig) {
				cfg.Authorizer = w.authz
				cfg.Principals = dustpan.NewJobApprovalReaders(w.store).Principals
			})
			starter := &plannerStarter{Starter: r.svc, calls: 0}
			h := plannerHandler(t, w, r, starter)
			rec := plannerPost(t, h, tc.op)
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d", rec.Code, tc.status)
			}
			if tc.status == http.StatusCreated {
				checkHTTPPlan(t, starter, r)
				return
			}
			if starter.calls != 0 || len(r.store.creates) != 0 || r.planner.calls != 0 {
				t.Fatal("refusal reached the service")
			}
			checkPlannerResponse(t, rec, tc.action)
			checkPlannerAudit(t, w, tc.action)
		})
	}
}

func checkHTTPPlan(t *testing.T, starter *plannerStarter, r *rig) {
	t.Helper()
	if starter.calls != 1 || len(r.store.creates) != 1 || r.store.creates[0].job.StartedBy != "ada" {
		t.Fatal("missing plan of ada")
	}
	checkPlanStored(t, &r.store.creates[0])
}

func checkPlannerResponse(t *testing.T, rec *httptest.ResponseRecorder, action string) {
	t.Helper()
	for _, header := range []string{"Location", "ETag", "Idempotent-Replayed"} {
		if rec.Header().Get(header) != "" {
			t.Errorf("refusal has %s", header)
		}
	}
	var result struct {
		Code string `json:"errorCode"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if action == "" {
		if result.Code != "job.invalid" {
			t.Error("wrong invalid operation code")
		}
	} else if result.Code != "access.denied" || !strings.Contains(rec.Body.String(), action) {
		t.Errorf("missing access denial for %s", action)
	}
	for _, value := range []string{"canary", "web", "unt-web", "job-fixed", "pool-1"} {
		if strings.Contains(rec.Body.String(), value) {
			t.Error("refusal disclosed request or job data")
		}
	}
}

func checkPlannerAudit(t *testing.T, w *housekeepingWorld, action string) {
	t.Helper()
	page, err := w.store.List(t.Context(), "acme", audit.Page{Size: 0, Before: 0})
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for i := range page.Entries {
		e := &page.Entries[i]
		if e.Outcome != audit.OutcomeDenied {
			continue
		}
		count++
		checkPlannerDenial(t, e, action)
	}
	want := 1
	if action == "" {
		want = 0
	}
	if count != want {
		t.Errorf("denials %d, want %d", count, want)
	}
}

func checkPlannerDenial(t *testing.T, e *audit.Entry, action string) {
	t.Helper()
	if e.Subject != "ada" || e.Namespace != "acme" || e.Object != "opentofu:acme/web" || e.Action != action ||
		e.Reason != "denied by policy on POST /api/dustpan/v1/namespaces/{namespace}/jobs" {
		t.Errorf("wrong scope or reason for %s", action)
	}
	if strings.Contains(fmt.Sprintf("%+v", e), "canary") {
		t.Error("audit entry leaked request data")
	}
}

func plannerPost(t *testing.T, h http.Handler, op string) *httptest.ResponseRecorder {
	t.Helper()
	body := `{"unit":{"tool":"opentofu","name":"web"},"operation":"` + op + `","reason":"reason-canary"}`
	req := httptest.NewRequestWithContext(
		access.WithRequestCache(t.Context()),
		http.MethodPost,
		"/api/dustpan/v1/namespaces/acme/jobs",
		strings.NewReader(body),
	)
	req.Header.Set("Authorization", "Bearer planner-canary")
	req.Header.Set("Idempotency-Key", "key-canary")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	return rec
}

// The namespace check already read the caller. A disabled principal must
// not keep that authority while the service prepares the write.
func TestPlannerDisabledBeforeCreate(t *testing.T) {
	t.Parallel()
	w := plannerWorld(t)
	r := newRig(t, func(cfg *job.ServiceConfig, fixture *rig) {
		cfg.Authorizer = w.authz
		cfg.Principals = dustpan.NewJobApprovalReaders(w.store).Principals
		cfg.Fences = revokeAtFence{FenceSource: cfg.Fences, revoke: func() {
			entry := storetest.ServerChange(fixture.now, "principal:prn-ada")
			if err := w.store.DisablePrincipal(t.Context(), "prn-ada", entry); err != nil {
				t.Fatal(err)
			}
		}}
	})
	rec := plannerPost(t, plannerHandler(t, w, r, r.svc), "plan")
	if rec.Code != http.StatusForbidden || r.planner.calls != 1 || len(r.store.creates) != 0 {
		t.Fatalf("status %d, plans %d, writes %d", rec.Code, r.planner.calls, len(r.store.creates))
	}
	checkPlannerResponse(t, rec, "unit:run-plan")
	checkPlannerAudit(t, w, "unit:run-plan")
}
