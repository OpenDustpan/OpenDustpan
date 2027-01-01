package job

import (
	"context"
	"log/slog"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
)

// The causes of a give-back. Each is the code of the audit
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
	// GiveBackRevisionUnread is the code of a give-back after the server cannot
	// read the profile revision that the job fixed.
	GiveBackRevisionUnread = "revision-unread"
	// GiveBackStarterUnread is the code of a give-back after the
	// classification of the starter of the job cannot be read.
	GiveBackStarterUnread = "starter-unread"
	// GiveBackJobUnwritten is the code of a give-back after the server cannot
	// write the claim or the end of the phase, or the end of an operation whose
	// job does not run it.
	GiveBackJobUnwritten = "job-unwritten"
)

const (
	// giveBackTimeout bounds all the give-backs of one poll together.
	giveBackTimeout = 5 * time.Second
	// giveBackAuditTimeout bounds all the entries of one poll together. The
	// claims are already given back when the first append starts.
	giveBackAuditTimeout = 5 * time.Second
)

// giveBackAudit writes the denied audit entry of the claim give-backs on read
// errors. It goes through a denial limiter (the counter): the first give-back of a
// job and a cause in a window writes an entry, and the later ones are counted
// in the next entry of the key. The entries go to the installation scope: the
// read that failed (the job, the namespace) is the read that a scoped entry
// would need, so a scoped append could fail for the same cause.
type giveBackAudit struct {
	auditor audit.ServerStore
	count   func(code, job string, emit func(code, job string, count int) bool)
	drain   func(emit func(code, job string, count int) bool)
	log     *slog.Logger
}

// WithGiveBackAudit gives the claimer the store that receives the denied audit
// entry of each claim that it gives back after an error: a read of the job, of
// the namespace fence, of the gates, of the starter or of the profile revision, or a write of the
// job. The counter holds the window of each job and cause, as the shared denial limiter does:
//
//   - count records one give-back of the job with the code. It calls emit for
//     each entry to write: the counts of windows that ended, and this give-back
//     when it opens a window, with the count that the entry stands for. A
//     counter that has no room for the key calls emit with the code "overflow"
//     and no job. When emit returns false, the append failed, and the counter
//     gives the write back, so that the next entry carries the count.
//   - drain calls emit for the counts that no entry carries yet.
//
// The counter is a pair of functions and not a type of this package: the
// launcher contract links this package and must not link the limiter. The
// claimer never writes the entry of a give-back without a counter, so a flood
// cannot fill the log. A nil store or a nil function keeps the claimer as it
// was.
func WithGiveBackAudit(
	auditor audit.ServerStore,
	count func(code, job string, emit func(code, job string, count int) bool),
	drain func(emit func(code, job string, count int) bool),
) ClaimerOption {
	return func(c *DurableClaimer) {
		if auditor == nil || count == nil || drain == nil {
			return
		}

		c.giveBacks = &giveBackAudit{auditor: auditor, count: count, drain: drain, log: c.log}
	}
}

// FlushGiveBackAudit writes the entries that carry the counts of the give-backs
// that no entry carries yet, for example at shutdown. It does nothing for a
// claimer with no give-back auditor. A server that does not keep the claimer
// at shutdown uses FlushGiveBacks with the same counter.
func (c *DurableClaimer) FlushGiveBackAudit(ctx context.Context) {
	if c.giveBacks == nil {
		return
	}

	ctx, cancel := endContext(ctx)
	defer cancel()

	c.giveBacks.drain(c.giveBacks.emitter(ctx, c.now()))
}

// FlushGiveBacks writes to auditor the entries that carry the counts of the
// give-backs that no entry carries yet: drain is the drain function of the
// counter that WithGiveBackAudit got. The server calls it once at shutdown, so
// that no give-back leaves the count. A nil store or a nil drain does nothing.
func FlushGiveBacks(
	ctx context.Context, auditor audit.ServerStore,
	drain func(emit func(code, job string, count int) bool), at time.Time, logger *slog.Logger,
) {
	if auditor == nil || drain == nil {
		return
	}

	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}

	g := &giveBackAudit{auditor: auditor, count: nil, drain: drain, log: logger}

	ctx, cancel := endContext(ctx)
	defer cancel()

	drain(g.emitter(ctx, at))
}

// record writes, or counts, the denied entry of one give-back of the claim of
// job on the error with code. A failed append is logged and the count goes
// back to the counter, so a failed write never hides a give-back. ctx has the
// deadline of all the entries of the poll.
//
// Defense in depth: the callers pass a code from the constants above, and the
// counter bounds its keys. This function does not rely on either: the entry
// carries the code only as text, and a full table of the counter counts the
// give-back in its overflow entry.
func (g *giveBackAudit) record(ctx context.Context, at time.Time, job ID, code string) {
	g.count(code, string(job), g.emitter(ctx, at))
}

// emitter returns the function that writes the entry of one count, for the
// counter. It reports whether the append worked.
func (g *giveBackAudit) emitter(ctx context.Context, at time.Time) func(code, job string, count int) bool {
	return func(code, job string, count int) bool {
		return g.write(ctx, at, ID(job), code, count)
	}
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
// of job on the error with code.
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
		Reason: "claim given back after an error: " + code + ", " + strconv.Itoa(count) + " in the window",
		Origin: nil,
	}
}
