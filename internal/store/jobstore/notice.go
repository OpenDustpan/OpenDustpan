package jobstore

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/notify"
)

// The attributes of the notification of a job.
const (
	attrJobID        = "job.id"
	attrJobOperation = "job.operation"
	attrJobPurpose   = "job.purpose"
	attrJobState     = "job.state"
	attrJobStartedBy = "job.started-by"
	attrJobAgent     = "job.agent"
)

// transition is one stored change of the state of a job. from is empty for a
// new job. by is the subject that caused the change, or empty for the server.
type transition struct {
	from job.State
	next *job.Job
	at   time.Time
	by   string
}

// noticeText is the type, the severity and the end of the summary of the
// notification of one state.
type noticeText struct {
	kind     notify.Type
	severity notify.Severity
	what     string
}

// noticeTextOf returns the text of the notification of a job that enters s,
// and false for a state that no person acts on: queued, dispatched, canceling
// and awaiting-state.
func noticeTextOf(s job.State) (noticeText, bool) {
	text, ok := map[job.State]noticeText{
		job.StateRunning:          {notify.JobStarted, notify.SeverityInfo, "started"},
		job.StateAwaitingApproval: {notify.JobAwaitingApproval, notify.SeverityWarning, "waits for approval"},
		job.StateSucceeded:        {notify.JobSucceeded, notify.SeverityInfo, "succeeded"},
		job.StateFailed:           {notify.JobFailed, notify.SeverityWarning, "failed"},
		job.StateCanceled:         {notify.JobCanceled, notify.SeverityInfo, "was canceled"},
		job.StateRejected:         {notify.JobRejected, notify.SeverityWarning, "was rejected"},
		job.StateExpired:          {notify.JobExpired, notify.SeverityWarning, "expired"},
		job.StateBlocked:          {notify.JobBlocked, notify.SeverityWarning, "was blocked"},
	}[s]

	return text, ok
}

// appendNotice appends the notification of t in the transaction of the change,
// so a change that rolls back leaves none. It appends nothing for a change
// that keeps the state, and for a state that no person acts on.
func appendNotice(ctx context.Context, tx CloseTx, t transition) error {
	if t.from == t.next.State {
		return nil
	}

	text, ok := noticeTextOf(t.next.State)
	if !ok {
		return nil
	}

	if err := tx.AppendNotice(ctx, t.next.Spec.Unit.Namespace(), noticeOf(t, text)); err != nil {
		return fmt.Errorf("append the notification of job %s: %w", t.next.ID, err)
	}

	return nil
}

// noticeOf returns the notification of t, with no scope: the adapter sets the
// scope from the live namespace in its transaction.
//
// It holds names, IDs and states only. It never holds Job.Reason: a reason can
// carry the text of a tool, a runner or a person, and that text can hold a
// secret. A reader opens the job to read it.
func noticeOf(t transition, text noticeText) notify.Notification {
	j := t.next
	unit := j.Spec.Unit

	attrs := map[string]string{
		attrJobID: string(j.ID), attrJobOperation: string(j.Spec.Operation), attrJobState: string(j.State),
		attrJobStartedBy: j.StartedBy,
	}
	if j.Spec.Purpose != "" {
		attrs[attrJobPurpose] = string(j.Spec.Purpose)
	}

	if j.Agent != "" {
		attrs[attrJobAgent] = j.Agent
	}

	by := t.by
	if by == "" {
		by = history.ServerSubject
	}

	return notify.Notification{
		ID: ident.NewID(notify.IDPrefix), Type: text.kind, Scope: notify.Scope{}, Object: unit.String(),
		ObjectID: unit.UnitID(), Subject: by, Agent: "", Severity: text.severity,
		Summary: "The " + string(j.Spec.Operation) + " job " + string(j.ID) + " on " + unit.String() + " " +
			text.what + ".",
		Links: nil, Attributes: attrs, Recipients: nil, DedupeKey: noticeKey(j), At: t.at, Sequence: 0,
	}.Fit()
}

// noticeKey returns the dedupe key of the notification of the state of j. A
// job starts once and ends once, so a later phase or a takeover gives no second
// start. A job can wait for approval more than once, for example after a new
// plan, so the key of a wait also holds the version of the job.
func noticeKey(j *job.Job) string {
	key := string(j.ID) + "/" + string(j.State)
	if j.State == job.StateAwaitingApproval {
		return key + "/" + strconv.FormatInt(j.Version, 10)
	}

	return key
}

// actorOf returns the subject of the first of the audit entries of a change,
// or empty when the change has none.
func actorOf(e []audit.Entry) string {
	if len(e) == 0 {
		return ""
	}

	return e[0].Subject
}
