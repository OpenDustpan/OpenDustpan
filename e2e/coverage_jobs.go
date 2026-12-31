//go:build e2e

package e2e

import (
	"log/slog"
	"net/http"
	"testing"
	"time"

	jobsapi "opendustpan.org/opendustpan/internal/api/jobs"
	"opendustpan.org/opendustpan/internal/plansummary"
	"opendustpan.org/opendustpan/internal/tofuplan"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// coverageJobRoutes returns the jobs adapter's route table.
func coverageJobRoutes(tb testing.TB, namespaces *namespace.Service) []RouteRef {
	tb.Helper()

	handler, err := jobsapi.NewHandler(jobsapi.Config{
		AddressGate:       nil,
		Principals:        nil,
		Namespaces:        namespaces,
		Workers:           nil,
		Jobs:              struct{ job.Store }{nil},
		Units:             nil,
		Edits:             struct{ jobsapi.EditViewer }{nil},
		Decisions:         nil,
		Artifacts:         struct{ job.ArtifactReader }{nil},
		Unstored:          nil,
		UnstoredInstaller: nil,
		LastDurable:       nil,
		StateGuard:        nil,
		PlanReaders:       []plansummary.PlanReader{tofuplan.SummaryReader{}},
		PlanRevealers:     []plansummary.PlanRevealer{tofuplan.SummaryRevealer{}},
		Logs:              nil,
		Cursors:           nil,
		Approvers:         gate.ApproverPolicy{Production: false, IsDev: nil},
		Starter:           struct{ job.Starter }{nil},
		Freezes:           struct{ job.FreezeStore }{nil},
		Now:               func() time.Time { return time.Unix(0, 0) },
		Pools:             nil,
		Runners:           nil,
		Authenticator:     coverageAuthenticator{},
		Authorizer:        coverageAuthorizer{},
		Audit:             coverageAuditStore{},
		OnAuditFailure:    nil,
		DenialLimiter:     nil,
		Sessions:          nil,
		Logger:            slog.New(slog.DiscardHandler),
		FreshPolicy:       nil,
		Idempotency:       nil,
	})
	if err != nil {
		tb.Fatalf("jobs handler: %v", err)
	}

	routes := handler.Routes()
	out := make([]RouteRef, 0, len(routes))

	for i := range routes {
		out = append(out, RouteRef{Method: routes[i].Method, Path: routes[i].Path})
	}

	return out
}

// jobProxyAllowEntry covers the route that reads the records of the job proxy.
func jobProxyAllowEntry() AllowEntry {
	return AllowEntry{
		Method: http.MethodGet, Path: "/api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/proxy-records",
		CoveringTest: "TestJobProxyRecords",
		Reason: "Console and client route: no CLI calls it. The steps of TestJobProxyRecords call it " +
			"through the API after a phase with a proxy session.",
	}
}

// jobAllowEntries covers the routes that start, list and read a job, record the
// approvals of a job, and read its log. No CLI calls
// them: the console and the clients of the API do. The harness steps of
// TestJobsAPI start a plan job, start it again with the same key, refuse
// starts that are not valid, and read a job, a job that the caller may not
// read and a job that does not exist through the API.
func jobAllowEntries() []AllowEntry {
	const (
		test = "TestJobsAPI"
		why  = "Console and client route: no CLI calls it. The harness steps of TestJobsAPI call it through the API."
	)

	const (
		freezeTest = "TestJobFreezeRoutes"
		freezeWhy  = "Console and client route: no CLI calls it. The steps of TestJobFreezeRoutes call it through the API."
	)

	return []AllowEntry{
		{Method: http.MethodPost, Path: "/api/dustpan/v1/namespaces/{namespace}/jobs", CoveringTest: test, Reason: why},
		{Method: http.MethodGet, Path: "/api/dustpan/v1/namespaces/{namespace}/jobs", CoveringTest: test, Reason: why},
		{
			Method: http.MethodPost, Path: "/api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/approvals",
			CoveringTest: test,
			Reason: "Console and client route: no CLI calls it. The steps of TestJobsAPI call it through the API " +
				"for a job that waits for no approval and for requests that are not valid.",
		},
		{
			Method: http.MethodGet, Path: "/api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/logs/{phase}",
			CoveringTest: test, Reason: why,
		},
		jobProxyAllowEntry(),
		{
			Method: http.MethodGet, Path: "/api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}",
			CoveringTest: test, Reason: why,
		},
		{
			Method: http.MethodGet, Path: "/api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/plan/summary",
			CoveringTest: test, Reason: why,
		},
		{
			Method: http.MethodPost, Path: "/api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/plan/reveal",
			CoveringTest: test, Reason: why,
		},
		{
			Method: http.MethodGet, Path: "/api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/edits",
			CoveringTest: test, Reason: why + " Their job has no edits.",
		},
		{
			Method: http.MethodPost, Path: "/api/dustpan/v1/namespaces/{namespace}/freezes",
			CoveringTest: freezeTest, Reason: freezeWhy,
		},
		{
			Method: http.MethodGet, Path: "/api/dustpan/v1/namespaces/{namespace}/freezes",
			CoveringTest: freezeTest, Reason: freezeWhy,
		},
		{
			Method: http.MethodPost, Path: "/api/dustpan/v1/namespaces/{namespace}/freezes/current/end",
			CoveringTest: freezeTest, Reason: freezeWhy,
		},
	}
}

// jobActionAllowEntries covers the routes with which a caller acts on one job.
func jobActionAllowEntries() []AllowEntry {
	const (
		actionsTest = "TestJobActions"
		actionsWhy  = "Console and client route: no CLI calls it. The steps of TestJobActions call it through the API."
	)

	return []AllowEntry{
		{
			Method: http.MethodPost, Path: "/api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/apply-starts",
			CoveringTest: actionsTest, Reason: actionsWhy,
		},
		{
			Method: http.MethodPost, Path: "/api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/cancel",
			CoveringTest: actionsTest, Reason: actionsWhy,
		},
		{
			Method: http.MethodPost, Path: "/api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/confirmations",
			CoveringTest: actionsTest, Reason: actionsWhy,
		},
		{
			Method: http.MethodPost, Path: "/api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/log-redactions",
			CoveringTest: actionsTest, Reason: actionsWhy,
		},
	}
}
