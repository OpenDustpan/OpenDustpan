package jobs

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
)

// TestProxyRecordsCompleteness checks that nothing but the word of each job proxy makes
// the records complete.
func TestProxyRecordsCompleteness(t *testing.T) {
	t.Parallel()

	end := time.Date(2026, time.December, 21, 10, 0, 0, 0, time.UTC)
	log := func(token int64, ended time.Time, m *job.ProxyLogMark) job.ProxyLog {
		var l job.ProxyLog

		l.Token, l.EndedAt, l.Mark = token, ended, m

		return l
	}
	none, some := &job.ProxyLogMark{Batches: 1, Missing: 0}, &job.ProxyLogMark{Batches: 1, Missing: 12}
	limit := end.Add(30 * time.Second)

	for name, tt := range map[string]struct {
		logs    []job.ProxyLog
		now     time.Time
		state   string
		missing int64
	}{
		"no job proxy":                         {nil, end, "", -1},
		"it runs":                              {[]job.ProxyLog{log(1, time.Time{}, nil)}, end, recordsPending, -1},
		"it ended now":                         {[]job.ProxyLog{log(1, end, nil)}, limit, recordsPending, -1},
		"it ended with no mark":                {[]job.ProxyLog{log(1, end, nil)}, limit.Add(1), recordsNotComplete, -1},
		"complete":                             {[]job.ProxyLog{log(1, end, none)}, end, recordsComplete, 0},
		"12 are missing":                       {[]job.ProxyLog{log(1, end, some)}, end, recordsNotComplete, 12},
		"the first claim gave no mark":         {[]job.ProxyLog{log(1, end, nil), log(2, end, none)}, end, recordsNotComplete, -1},
		"the first claim misses 12":            {[]job.ProxyLog{log(1, end, some), log(2, end, none)}, end, recordsNotComplete, 12},
		"the first misses 12, the second runs": {[]job.ProxyLog{log(1, end, some), log(2, end, nil)}, end, recordsNotComplete, -1},
	} {
		var p job.Phase

		p.ProxyLogs = tt.logs

		got := proxyRecordsCompleteness(&p, tt.now)
		if got == nil {
			got = &recordsCompleteness{State: "", Missing: nil}
		}

		missing := int64(-1)
		if got.Missing != nil {
			missing = *got.Missing
		}

		if got.State != tt.state || missing != tt.missing {
			t.Errorf("%s: %s with %d missing, want %s with %d", name, got.State, missing, tt.state, tt.missing)
		}
	}
}
