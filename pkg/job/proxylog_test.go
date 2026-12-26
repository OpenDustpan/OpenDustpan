package job_test

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/jobproxy/proxyrecord"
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
	first.Token, first.Session, first.Counts = 1, "rps-1", proxyrecord.RecordCounts{Allowed: 2, Refused: 0}
	second.Token, second.Session, second.Counts = 2, "rps-2", proxyrecord.RecordCounts{Allowed: 5, Refused: 0}

	var phase job.Phase
	phase.ProxyLogs = []job.ProxyLog{first}

	var j job.Job
	j.Phases = []job.Phase{phase}

	if e := job.EndProxyLogs(&j, 0, nil, at); e == nil {
		t.Fatal("no entry at the end of the phase")
	}

	if e := job.EndProxyLogs(&j, 0, nil, at.Add(time.Hour)); e != nil {
		t.Fatalf("a second end gives the entry %+v, want none", e)
	}

	j.Phases[0].ProxyLogs = append(j.Phases[0].ProxyLogs, second)

	e := job.EndProxyLogs(&j, 0, nil, at.Add(time.Hour))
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
		if e = job.EndProxyLogs(&j, phase, nil, at); e != nil {
			t.Errorf("the phase %d gives an entry, want none", phase)
		}
	}
}

// TestCountProxyRecords checks that a chunk of a proxy log with no open log is
// an error, and that a chunk of a step log counts nothing.
func TestCountProxyRecords(t *testing.T) {
	t.Parallel()

	one := proxyrecord.RecordCounts{Allowed: 1, Refused: 1}
	at := time.Date(2026, time.December, 21, 10, 0, 0, 0, time.UTC)

	for name, tt := range map[string]struct {
		key   job.StepKey
		ended time.Time
		ok    bool
		want  int64
	}{
		"the open log":     {job.StepKey{Phase: 0, Name: job.ProxyLogStep, Token: 1, LateAt: time.Time{}}, time.Time{}, true, 1},
		"a step log":       {job.StepKey{Phase: 0, Name: "init", Token: 1, LateAt: time.Time{}}, time.Time{}, true, 0},
		"another claim":    {job.StepKey{Phase: 0, Name: job.ProxyLogStep, Token: 2, LateAt: time.Time{}}, time.Time{}, false, 0},
		"a log that ended": {job.StepKey{Phase: 0, Name: job.ProxyLogStep, Token: 1, LateAt: time.Time{}}, at, false, 0},
		"another phase":    {job.StepKey{Phase: 1, Name: job.ProxyLogStep, Token: 1, LateAt: time.Time{}}, time.Time{}, false, 0},
		"no phase":         {job.StepKey{Phase: -1, Name: job.ProxyLogStep, Token: 1, LateAt: time.Time{}}, time.Time{}, false, 0},
	} {
		// The literals name no field on purpose: this test needs only the token
		// and the end.
		var log job.ProxyLog
		log.Token, log.EndedAt = 1, tt.ended

		var phase job.Phase
		phase.ProxyLogs = []job.ProxyLog{log}

		var j job.Job
		j.Phases = []job.Phase{phase}

		err := job.CountProxyRecords(&j, tt.key, one)
		if (err == nil) != tt.ok || (!tt.ok && !errors.Is(err, job.ErrInvalid)) {
			t.Errorf("%s: CountProxyRecords = %v; want ok %t", name, err, tt.ok)
		}

		if got := j.Phases[0].ProxyLogs[0].Counts; got.Allowed != tt.want || got.Refused != tt.want {
			t.Errorf("%s: counts = %+v; want %d of each", name, got, tt.want)
		}
	}
}

// TestABatchFitsAChunk checks that a valid batch never fails for its size.
func TestABatchFitsAChunk(t *testing.T) {
	t.Parallel()

	if proxyrecord.MaxBatchBytes > job.MaxLogChunk {
		t.Errorf("a batch has at most %d bytes and a chunk %d", proxyrecord.MaxBatchBytes, job.MaxLogChunk)
	}
}

// TestEndProxyLogsNamesOneClaim checks which log may take late records: the log of the
// claim that ended the phase last. A phase that runs again after a new plan ends again.
//
// Guards under test: the token of the end, and the clear of EndedPhase.
func TestEndProxyLogsNamesOneClaim(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, time.December, 21, 10, 0, 0, 0, time.UTC)

	var first, second, third job.ProxyLog

	first.Token, second.Token, third.Token = 1, 2, 3

	var j job.Job

	j.Phases = make([]job.Phase, 1)
	j.Phases[0].ProxyLogs = []job.ProxyLog{first, second}

	check := func(when string, end *job.OperationEnd, want ...bool) {
		t.Helper()

		if job.EndProxyLogs(&j, 0, end, at) == nil {
			t.Fatalf("%s: no entry", when)
		}

		for i, l := range j.Phases[0].ProxyLogs {
			if l.EndedPhase != want[i] {
				t.Errorf("%s: the log of claim %d ended the phase = %t, want %t", when, l.Token, l.EndedPhase, want[i])
			}
		}
	}

	var end job.OperationEnd

	end.Claim.Token = 2
	check("the first end", &end, false, true)

	j.Phases[0].ProxyLogs = append(j.Phases[0].ProxyLogs, third)
	end.Claim.Token = 3
	check("the end after a new plan", &end, false, false, true)

	j.Phases[0].ProxyLogs = append(j.Phases[0].ProxyLogs, first)
	check("an end with no claim", nil, false, false, false, false)
}
