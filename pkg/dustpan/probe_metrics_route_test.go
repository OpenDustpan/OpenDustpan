package dustpan_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/sqlitetest"
)

func TestProbeMetricsRouteListsTheCounter(t *testing.T) {
	t.Parallel()

	srv, _ := newBuiltinSQLiteServer(t, sqlitetest.Path(t))

	t.Cleanup(func() {
		if closeErr := srv.Close(); closeErr != nil {
			t.Errorf("close server: %v", closeErr)
		}
	})

	h := startedHandler(t, srv)
	checkClaimSkipSample(t, h, "0", "0")
	srv.Metrics().AddRunnerPollSkippedJobs(6)
	srv.Metrics().AddClaimPollSkipped(5)
	checkClaimSkipSample(t, h, "5", "6")
}

func checkClaimSkipSample(t *testing.T, h http.Handler, want, jobs string) {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/server/metrics", http.NoBody)
	req.Header.Set("Authorization", "Bearer "+adminToken)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("metrics = %d, want 200", rec.Code)
	}

	if !strings.Contains(rec.Body.String(), "\ndustpan_runner_poll_skipped_jobs_total "+jobs+"\n") {
		t.Fatalf("metrics route lacks an exact skipped job sample of %s", jobs)
	}

	if !strings.Contains(rec.Body.String(), "\ndustpan_job_claim_poll_skipped_total "+want+"\n") {
		t.Fatalf("metrics route lacks an exact claim skip sample of %s", want)
	}
}
