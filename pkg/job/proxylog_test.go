package job_test

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/jobproxy"
)

// TestEndProxyLogsCountsALogOnce checks that a log that ended is not in a
// second entry, also when a phase ends two times. The transitions of a job do
// not allow that, so this test calls the function itself.
//
// Guard under test: the check of EndedAt in EndProxyLogs.
func TestEndProxyLogsCountsALogOnce(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, time.December, 21, 10, 0, 0, 0, time.UTC)

	// The literals name no field on purpose: exhaustruct requires every field
	// of a struct literal, and this test needs only the counts.
	var first, second job.ProxyLog
	first.Token, first.Session, first.Counts = 1, "rps-1", jobproxy.RecordCounts{Allowed: 2, Refused: 0}
	second.Token, second.Session, second.Counts = 2, "rps-2", jobproxy.RecordCounts{Allowed: 5, Refused: 0}

	var phase job.Phase
	phase.ProxyLogs = []job.ProxyLog{first}

	var j job.Job
	j.Phases = []job.Phase{phase}

	if e := job.EndProxyLogs(&j, 0, at); e == nil {
		t.Fatal("no entry at the end of the phase")
	}

	if e := job.EndProxyLogs(&j, 0, at.Add(time.Hour)); e != nil {
		t.Fatalf("a second end gives the entry %+v, want none", e)
	}

	j.Phases[0].ProxyLogs = append(j.Phases[0].ProxyLogs, second)

	e := job.EndProxyLogs(&j, 0, at.Add(time.Hour))
	if e == nil {
		t.Fatal("no entry for the log that did not end")
	}

	for _, c := range e.Changes {
		if c.Key == "allowed" && c.New != "5" {
			t.Errorf("allowed = %v, want 5: the first log counted before", c.New)
		}
	}

	if got := j.Phases[0].ProxyLogs[0].EndedAt; !got.Equal(at) {
		t.Errorf("the end of the first log moved to %v", got)
	}

	for _, phase := range []int{-1, 1} {
		if e = job.EndProxyLogs(&j, phase, at); e != nil {
			t.Errorf("the phase %d gives an entry, want none", phase)
		}
	}
}
