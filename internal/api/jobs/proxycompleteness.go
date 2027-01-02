package jobs

import (
	"slices"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
)

// The states of the connection records of a phase.
const (
	// recordsPending is the state while a job proxy can still send records.
	recordsPending = "pending"
	// recordsComplete is the state when each job proxy said that no record is missing.
	recordsComplete = "complete"
	// recordsNotComplete is the state when records are missing, or when a job proxy did
	// not say that it sent them all.
	recordsNotComplete = "not-complete"
)

// stepWithNoLog reports whether a claim ran a step of p and has no proxy log. A log of
// another claim says nothing about the requests of that step.
func stepWithNoLog(p *job.Phase) bool {
	return slices.ContainsFunc(p.Steps, func(s job.StepRecord) bool {
		return !slices.ContainsFunc(p.ProxyLogs, func(l job.ProxyLog) bool { return l.Token == s.Token })
	})
}

// proxyRecordsCompleteness returns the completeness of the records of the phase p at the
// time now, or nil for a phase with no job proxy. p is a phase of j. The worst log of the
// phase decides. The records are never complete while the phase can run on: a later claim
// can open another log. They are not complete when a claim ran a step and opened no log.
func proxyRecordsCompleteness(j *job.Job, p *job.Phase, now time.Time) *recordsCompleteness {
	if len(p.ProxyLogs) == 0 {
		return nil
	}

	c := countLogs(p.ProxyLogs, now)
	pending := c.pending || (!j.State.Terminal() && p.FinishedAt.IsZero())

	switch {
	case c.unknown || stepWithNoLog(p):
		return &recordsCompleteness{State: recordsNotComplete, Missing: nil}
	case c.missing > 0 && pending:
		// More can be missing at the end, so the number is not known yet.
		return &recordsCompleteness{State: recordsNotComplete, Missing: nil}
	case c.missing > 0:
		return &recordsCompleteness{State: recordsNotComplete, Missing: &c.missing}
	case pending:
		return &recordsCompleteness{State: recordsPending, Missing: nil}
	default:
		return &recordsCompleteness{State: recordsComplete, Missing: &c.missing}
	}
}

// logsCount is what the end marks of the logs of a phase say: the number of the missing
// records, whether a log never gets its mark, and whether the mark of the last log can
// still come.
type logsCount struct {
	missing int64
	unknown bool
	pending bool
}

// countLogs returns the count of logs, in the order of their claims, at the time now.
func countLogs(logs []job.ProxyLog, now time.Time) logsCount {
	c := logsCount{missing: 0, unknown: false, pending: false}

	for i := range logs {
		l := &logs[i]

		switch {
		case l.Mark != nil:
			c.missing += l.Mark.Missing
		case i < len(logs)-1:
			if l.EndedPhase && !l.EndedAt.IsZero() && !now.After(l.EndedAt.Add(job.LateProxyRecords)) {
				c.pending = true
			} else {
				c.unknown = true
			}
		case l.EndedAt.IsZero() || !now.After(l.EndedAt.Add(job.LateProxyRecords)):
			c.pending = true
		default:
			c.unknown = true
		}
	}

	return c
}
