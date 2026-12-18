package job

import (
	"context"
	"log/slog"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/internal/denylimit"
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

// giveBackKind is the kind in the key of the limiter of a give-back entry.
const giveBackKind = "claim-give-back"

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
	limiter *denylimit.Limiter
	log     *slog.Logger
}

// WithGiveBackAudit gives the claimer the auditor that receives the denied
// audit entry of each claim that it gives back after a read error: of the job,
// of the namespace fence, or of the gates. The entries go through the shared
// denial limiter: one entry for each job, cause and window (one minute), and
// the next entry of the key carries the count of the give-backs that wrote no
// entry. A nil auditor keeps the claimer as it was.
func WithGiveBackAudit(auditor ServerDenialAuditor) ClaimerOption {
	return func(c *DurableClaimer) {
		if auditor == nil {
			return
		}

		c.giveBacks = &giveBackAudit{
			auditor: auditor,
			limiter: denylimit.New(denylimit.Config{
				Window: 0, MaxKeys: 0, MaxFlush: 0, MaxKeysPerPrincipal: 0,
				// The clock of the claimer, read when the limiter needs it, so
				// that the order of the options does not matter.
				Now: func() time.Time { return c.now() },
			}),
			log: c.log,
		}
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

	for _, p := range c.giveBacks.limiter.Drain() {
		c.giveBacks.write(ctx, c.now(), ID(p.Key.Scope), p.Key.Principal, p.Suppressed)
	}
}

// record writes, or counts, the denied entry of one give-back of the claim of
// job on the read error with code. A failed append is logged and the count goes
// back to the limiter, so a failed write never hides a give-back.
//
// Defense in depth: the callers pass a code from the constants above, and the
// limiter bounds its keys. This function does not rely on either: the entry
// carries the code only as text, and a full table of the limiter counts the
// give-back in its overflow entry.
func (g *giveBackAudit) record(ctx context.Context, at time.Time, job ID, code string) {
	ctx, cancel := endContext(ctx)
	defer cancel()

	key := denylimit.Key{
		Principal: code, Action: string(ActionRunnerClaim), Kind: giveBackKind, Scope: string(job),
	}
	d := g.limiter.Allow(key)

	for _, p := range d.Flush {
		g.write(ctx, at, ID(p.Key.Scope), p.Key.Principal, p.Suppressed)
	}

	if !d.Write {
		return
	}

	if d.Overflow {
		// The table is full. One entry carries the count of the give-backs
		// of the keys beyond it, and it names no job.
		if !g.write(ctx, at, "", "overflow", d.Suppressed+1) {
			g.limiter.Release(key, d)
		}

		return
	}

	if !g.write(ctx, at, job, code, d.Suppressed+1) {
		g.limiter.Release(key, d)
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
