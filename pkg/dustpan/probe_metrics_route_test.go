package dustpan_test

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestProbeMetricsRouteListsTheCounter(t *testing.T) {
	t.Parallel()

	srv, _ := newBuiltinSQLiteServer(t, filepath.Join(t.TempDir(), "dustpan.db"))

	t.Cleanup(func() {
		if closeErr := srv.Close(); closeErr != nil {
			t.Errorf("close server: %v", closeErr)
		}
	})

	h := startedHandler(t, srv)
	checkClaimSkipSample(t, h, "0")
	srv.Metrics().AddClaimPollSkipped(5)
	checkClaimSkipSample(t, h, "5")
}

func checkClaimSkipSample(t *testing.T, h http.Handler, want string) {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/server/metrics", http.NoBody)
	req.Header.Set("Authorization", "Bearer "+adminToken)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("metrics = %d, want 200", rec.Code)
	}

	if !strings.Contains(rec.Body.String(), "\ndustpan_job_claim_poll_skipped_total "+want+"\n") {
		t.Fatalf("metrics route lacks an exact claim skip sample of %s", want)
	}
}
