package jobs_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
)

func TestJobDocumentWaitsForLateRecordsAfterReplan(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.December, 21, 10, 0, 0, 0, time.UTC)

	for name, tt := range map[string]struct {
		endedPhase bool
		age        time.Duration
		want       string
	}{
		"the first run can still send its mark": {true, time.Second, "pending"},
		"the first run is at the time limit":    {true, job.LateProxyRecords, "pending"},
		"the late window ended":                 {true, job.LateProxyRecords + time.Nanosecond, "not-complete"},
		"a replaced claim cannot send late records": {
			false, time.Second, "not-complete",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			stored := runningJob(t, testJob)
			stored.State, stored.Current = job.StateQueued, 0

			p := &stored.Phases[0]
			p.Operation, p.FinishedAt, p.Steps = "", time.Time{}, nil

			var firstLog, secondLog job.ProxyLog
			firstLog.Token, firstLog.EndedAt, firstLog.EndedPhase = 1, now.Add(-tt.age), tt.endedPhase
			secondLog.Token = 2
			p.ProxyLogs = []job.ProxyLog{firstLog, secondLog}

			cfg := handlerConfig(t, newAuthorizer(holdsBoth()...), handlerDeps{
				jobs: newFakeJobs(stored), units: nil, starter: nil, entries: nil, artifacts: nil,
				planReaders: nil, logs: nil, cursors: nil,
			})
			cfg.Now = func() time.Time { return now }
			h := serveConfig(t, cfg)

			rec := serve(t, h, request{method: http.MethodGet, path: jobPath("acme", testJob), token: testToken})
			want := `"proxyRecords":{"state":"` + tt.want + `","missing":null}`
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) {
				t.Fatalf("answer = %d %s, want %s", rec.Code, rec.Body.String(), want)
			}
		})
	}
}
