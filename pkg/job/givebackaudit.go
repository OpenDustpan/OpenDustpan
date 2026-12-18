package job

import (
	"context"
	"log/slog"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
)

// The causes of a give-back on a read error. Each is the code of the audit
// entry and part of the key of the denial limiter, so the give-backs of one job
// with different causes write one entry each.
const (
	// GiveBackJobUnread is the code of a give-back after the job cannot be read.
	GiveBackJobUnread = "job-unread"
	// GiveBackFenceUnread is the code of a give-back after the namespace of
	// the job cannot be read, so the fence is unknown.
	GiveBackFenceUnread = "fence-unread"
	// GiveBackGatesUnread is the code of a give-back after the gate guard
	// cannot read the gates of the unit.
	GiveBackGatesUnread = "gates-unread"
)

// GiveBackCounter counts the give-backs of a claimer in windows, as the shared
// denial limiter does: the first give-back of a job and a cause in a window
// writes an entry, and the later ones are counted. It is an interface so that
// package job does not link the limiter: the launcher contract links this
// package and must not.
type GiveBackCounter interface {
	// Count records one give-back of job with code, and says what to write.
	Count(code string, job ID) GiveBackDecision
	// Drain returns the counts that no entry carries yet, and clears them.
	Drain() []GiveBackCount
}

// GiveBackDecision is the answer of GiveBackCounter.Count.
type GiveBackDecision struct {
	// Write is true when the caller writes the entry of this give-back.
	Write bool
	// Count is the number of give-backs that the entry stands for: this one and
	// the ones that wrote no entry before it. It matters when Write is true.
	Count int
	// Overflow is true when the counter has no room for the key. The entry then
	// names no job, and Count is the count of the give-backs beyond the room.
	Overflow bool
	// Earlier holds the counts of windows that ended. The caller writes an
	// entry for each.
	Earlier []GiveBackCount
	// Release gives the write back, so that the next give-back of the key
	// writes an entry that carries the count of this one. It is never nil.
	Release func()
}

// GiveBackCount is the count of the give-backs of a job and a cause that no
// entry carries yet.
type GiveBackCount struct {
	Code     string
	Job      ID
	Count    int
	Overflow bool
}

// ServerDenialAuditor appends the audit entry of a denial in the installation
// scope. audit.ServerStore implements it.
type ServerDenialAuditor interface {
	AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error)
}

// giveBackAudit writes the denied audit entry of the claim give-backs on read
// errors. It goes through the shared denial limiter: the first give-back of a
// job and a cause in a window writes an entry, and the later ones are counted
// in the next entry of the key. The entries go to the installation scope: the
// read that failed (the job, the namespace) is the read that a scoped entry
// would need, so a scoped append could fail for the same cause.
type giveBackAudit struct {
	auditor ServerDenialAuditor
	counter GiveBackCounter
	log     *slog.Logger
}

// WithGiveBackAudit gives the claimer the auditor that receives the denied
// audit entry of each claim that it gives back after a read error: of the job,
// of the namespace fence, or of the gates. The counter holds the window of each
// job and cause, so the auditor gets one entry for each, and the next entry of
// the key carries the count of the give-backs that wrote no entry. A nil
// auditor or a nil counter keeps the claimer as it was: it never writes the
// entry of a give-back without a counter, so a flood cannot fill the log.
func WithGiveBackAudit(auditor ServerDenialAuditor, counter GiveBackCounter) ClaimerOption {
	return func(c *DurableClaimer) {
		if auditor == nil || counter == nil {
			return
		}

		c.giveBacks = &giveBackAudit{auditor: auditor, counter: counter, log: c.log}
	}
}

// FlushGiveBackAudit writes the entries that carry the counts of the give-backs
// that no entry carries yet, for example at shutdown. It does nothing for a
// claimer with no give-back auditor.
func (c *DurableClaimer) FlushGiveBackAudit(ctx context.Context) {
	if c.giveBacks == nil {
		return
	}

	ctx, cancel := endContext(ctx)
	defer cancel()

	for _, p := range c.giveBacks.counter.Drain() {
		c.giveBacks.writeCount(ctx, c.now(), p)
	}
}

// record writes, or counts, the denied entry of one give-back of the claim of
// job on the read error with code. A failed append is logged and the count goes
// back to the counter, so a failed write never hides a give-back.
//
// Defense in depth: the callers pass a code from the constants above, and the
// counter bounds its keys. This function does not rely on either: the entry
// carries the code only as text, and a full table of the counter counts the
// give-back in its overflow entry.
func (g *giveBackAudit) record(ctx context.Context, at time.Time, job ID, code string) {
	ctx, cancel := endContext(ctx)
	defer cancel()

	d := g.counter.Count(code, job)

	for _, p := range d.Earlier {
		g.writeCount(ctx, at, p)
	}

	if !d.Write {
		return
	}

	entryJob, entryCode := job, code
	if d.Overflow {
		// The table is full. One entry carries the count of the give-backs
		// of the keys beyond it, and it names no job.
		entryJob, entryCode = "", "overflow"
	}

	if !g.write(ctx, at, entryJob, entryCode, d.Count) && d.Release != nil {
		d.Release()
	}
}

// writeCount writes the entry of a count that no entry carried.
func (g *giveBackAudit) writeCount(ctx context.Context, at time.Time, p GiveBackCount) {
	if p.Overflow {
		g.write(ctx, at, "", "overflow", p.Count)

		return
	}

	g.write(ctx, at, p.Job, p.Code, p.Count)
}

// write appends the denied entry of count give-backs of job with code. It
// reports whether the append worked.
func (g *giveBackAudit) write(ctx context.Context, at time.Time, job ID, code string, count int) bool {
	entry := giveBackEntry(at, job, code, count)

	if _, err := g.auditor.AppendServer(ctx, entry); err != nil {
		g.log.WarnContext(
			ctx,
			"append the audit entry of a claim give-back",
			slog.String(
				"job",
				logText(string(job)),
			),
			slog.String("code", code),
			slog.String("error", logText(err.Error())),
		)

		return false
	}

	return true
}

// giveBackEntry returns the denied audit entry of count give-backs of the claim
// of job on the read error with code.
func giveBackEntry(at time.Time, job ID, code string, count int) audit.Entry {
	return audit.Entry{
		At: at.UTC(), Namespace: audit.ServerScope, Subject: history.ServerSubject, IDPSubject: "", TokenID: "",
		Action: string(ActionRunnerClaim), Object: string(job), Version: "", ValuePath: "", ValueCount: nil,
		Changes: []audit.Change{
			{Key: "code", Old: nil, New: code, Layer: "", TakesEffect: ""},
			{Key: "count", Old: nil, New: strconv.Itoa(count), Layer: "", TakesEffect: ""},
		},
		SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange,
		Outcome: audit.OutcomeDenied, RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: 0, PrincipalKind: audit.PrincipalKindService, JobID: string(job),
		Reason: "claim given back after a read error: " + code + ", " + strconv.Itoa(count) + " in the window",
		Origin: nil,
	}
}
