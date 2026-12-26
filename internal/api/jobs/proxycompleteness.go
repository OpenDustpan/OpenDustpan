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

	var (
		missing int64
		unknown = stepWithNoLog(p)
	)

	pending := !j.State.Terminal() && p.FinishedAt.IsZero()

	for i := range p.ProxyLogs {
		l := &p.ProxyLogs[i]

		switch {
		case l.Mark != nil:
			missing += l.Mark.Missing
		case i < len(p.ProxyLogs)-1:
			// A later claim replaced this one, so nothing more comes.
			unknown = true
		case l.EndedAt.IsZero() || !now.After(l.EndedAt.Add(job.LateProxyRecords)):
			pending = true
		default:
			unknown = true
		}
	}

	switch {
	case unknown:
		return &recordsCompleteness{State: recordsNotComplete, Missing: nil}
	case missing > 0 && pending:
		// More can be missing at the end, so the number is not known yet.
		return &recordsCompleteness{State: recordsNotComplete, Missing: nil}
	case missing > 0:
		return &recordsCompleteness{State: recordsNotComplete, Missing: &missing}
	case pending:
		return &recordsCompleteness{State: recordsPending, Missing: nil}
	default:
		return &recordsCompleteness{State: recordsComplete, Missing: &missing}
	}
}
