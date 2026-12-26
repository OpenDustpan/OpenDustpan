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
		var (
			j job.Job
			p job.Phase
		)

		j.State, p.FinishedAt, p.ProxyLogs = job.StateRunning, end, tt.logs

		got := proxyRecordsCompleteness(&j, &p, tt.now)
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

// TestCompletenessNeedsALogForEachStep checks that the mark of one claim does not make the
// records complete when another claim ran a step and opened no log.
//
// Guard under test: stepWithNoLog.
func TestCompletenessNeedsALogForEachStep(t *testing.T) {
	t.Parallel()

	end := time.Date(2026, time.December, 21, 10, 0, 0, 0, time.UTC)

	for name, tt := range map[string]struct {
		tokens []int64
		state  string
	}{
		"each step has a log":                {[]int64{1, 1}, recordsComplete},
		"a later claim ran with no log":      {[]int64{1, 2}, recordsNotComplete},
		"an earlier claim ran with no log":   {[]int64{0, 1}, recordsNotComplete},
		"no claim ran a step before the end": {nil, recordsComplete},
	} {
		var (
			j job.Job
			p job.Phase
			l job.ProxyLog
		)

		l.Token, l.EndedAt, l.Mark = 1, end, &job.ProxyLogMark{Batches: 1, Missing: 0}
		j.State, p.FinishedAt, p.ProxyLogs = job.StateSucceeded, end, []job.ProxyLog{l}

		for _, token := range tt.tokens {
			var s job.StepRecord

			s.Name, s.Token = "plan", token
			p.Steps = append(p.Steps, s)
		}

		if got := proxyRecordsCompleteness(&j, &p, end); got == nil || got.State != tt.state {
			t.Errorf("%s: %+v, want %s", name, got, tt.state)
		}
	}
}

// TestCompletenessWaitsForTheEnd checks that a mark of a claim says nothing about a phase
// that runs on: another claim can take the phase over.
//
// Guard under test: the state of the job and the end of the phase in
// proxyRecordsCompleteness.
func TestCompletenessWaitsForTheEnd(t *testing.T) {
	t.Parallel()

	end := time.Date(2026, time.December, 21, 10, 0, 0, 0, time.UTC)

	for name, tt := range map[string]struct {
		job      job.State
		finished time.Time
		missing  int64
		state    string
		number   bool
	}{
		"the phase runs":                  {job.StateRunning, time.Time{}, 0, recordsPending, false},
		"the phase runs, 12 are missing":  {job.StateRunning, time.Time{}, 12, recordsNotComplete, false},
		"the phase ended, the job runs":   {job.StateRunning, end, 0, recordsComplete, true},
		"the job ended with no phase end": {job.StateFailed, time.Time{}, 12, recordsNotComplete, true},
	} {
		var (
			j job.Job
			p job.Phase
			l job.ProxyLog
		)

		l.Token, l.Mark = 1, &job.ProxyLogMark{Batches: 1, Missing: tt.missing}
		j.State, p.FinishedAt, p.ProxyLogs = tt.job, tt.finished, []job.ProxyLog{l}

		got := proxyRecordsCompleteness(&j, &p, end)
		if got == nil || got.State != tt.state || (got.Missing != nil) != tt.number {
			t.Errorf("%s: %+v, want %s with a number %t", name, got, tt.state, tt.number)
		}
	}
}
