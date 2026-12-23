// Package runnercarry holds the rule of a restore swap for the runners and the
// join tokens of the backup, and the SQL text that both dialects run for it.
//
// The runners and the join tokens come from the backup. A runner that was
// retired after the backup must not become active again, a join token that was
// used or revoked after it must not work again, and a runner key that was
// replaced after it must not authenticate again, and a runner that was drained
// after it must not take new jobs. So the swap compares each
// restored row with the row of the same ID in the data before the swap, and
// that data only takes access away.
//
// A restored row with no such row comes back ended too: the delete of a pool
// deletes its runners and its join tokens, so a missing row can be exactly a
// runner that a person shut off. The one exception is an empty installation,
// which never held a runner: see Input.Fresh.
package runnercarry

import (
	"opendustpan.org/opendustpan/pkg/backup"
)

// The reasons of the audit entries.
const (
	reasonRetired = "the runner was retired after the backup"
	reasonNoRow   = "the data before the restore does not hold it"
	reasonKey     = "the data before the restore has another key"
	reasonDrain   = "the runner was drained after the backup"
	reasonUsed    = "the join token was used after the backup"
	reasonRevoked = "the join token was revoked after the backup"
	reasonActive  = "the installation was empty, so it cannot know what ended after the backup"
)

// Runner is one runner that the backup holds active, with its state in the
// data before the swap.
type Runner struct {
	ID, Pool string
	// Held is false when the data before the swap has no row of the ID.
	Held bool
	// RetiredAtMs is the time of the retire before the swap, or 0.
	RetiredAtMs int64
	// NewKey is true when the row before the swap has another key. That key
	// always wins. The creation times of the two keys come from the clocks of
	// the servers that stored them, so they do not say which key is newer.
	NewKey bool
	// Drained is true when the row before the swap drains and the row of the
	// backup does not.
	Drained bool
}

// Token is one join token that the backup holds neither used nor revoked, with its state in the data
// before the swap.
type Token struct {
	ID, Pool string
	// ExpiresAtMs is the end of the token.
	ExpiresAtMs int64
	// Held is false when the data before the swap has no row of the ID.
	Held bool
	// UsedAtMs and RevokedAtMs are times before the swap, or 0.
	UsedAtMs int64
	UsedBy   string

	RevokedAtMs int64
}

// Input is what the swap reads.
type Input struct {
	// Runners and Tokens hold only the rows that the backup holds active.
	Runners []Runner
	Tokens  []Token
	// Fresh is true when the installation before the swap never held a
	// namespace: it has none now, and no earlier restore swapped its data. No
	// route deletes a namespace, and each runner and join token belongs to
	// one, so such an installation cannot have lost a row.
	Fresh bool
	// NowMs is the time of the database.
	NowMs int64
}

// Retire is the retire of one restored runner.
type Retire struct {
	ID   string
	AtMs int64
}

// End is the end of one restored join token: a use when UsedAtMs is set, else
// a revoke.
type End struct {
	ID          string
	UsedAtMs    int64
	UsedBy      string
	RevokedAtMs int64
}

// Plan is what the swap writes.
type Plan struct {
	Retire []Retire
	// Rekey holds the IDs of the runners that keep the key of the row before
	// the swap.
	Rekey []string
	// Drain holds the IDs of the runners that stay drained.
	Drain []string
	End   []End
	// Changes holds one record for each write, for the audit log, and one for
	// all rows that an empty installation got back active.
	Changes []Change
	Counts  backup.RunnerChanges
}

// Decide returns the plan of in.
func Decide(in Input) Plan {
	var p Plan

	for _, r := range in.Runners {
		p.runner(r, in)
	}

	for _, t := range in.Tokens {
		p.token(t, in)
	}

	// The restore changes none of these rows, but they give access. One record
	// tells the operator, also when the restore ends with no report.
	if p.Counts.ActiveRunners > 0 || p.Counts.OpenJoinTokens > 0 {
		p.change(backup.ActionKeptRunnersActive, "", "", reasonActive)
	}

	return p
}

func (p *Plan) runner(r Runner, in Input) {
	switch {
	case !r.Held && in.Fresh:
		p.Counts.ActiveRunners++
	case !r.Held:
		p.retire(r, in.NowMs, reasonNoRow)
	case r.RetiredAtMs != 0:
		p.retire(r, r.RetiredAtMs, reasonRetired)
	default:
		p.keep(r)
	}
}

// keep keeps the key and the drain of the active runner r of the data before
// the swap.
func (p *Plan) keep(r Runner) {
	if r.NewKey {
		p.Rekey = append(p.Rekey, r.ID)
		p.Counts.KeptRunnerKeys++
		p.change(backup.ActionKeptRunnerKey, r.ID, r.Pool, reasonKey)
	}

	if r.Drained {
		p.Drain = append(p.Drain, r.ID)
		p.Counts.DrainingRunners++
		p.change(backup.ActionKeptRunnerDraining, r.ID, r.Pool, reasonDrain)
	}
}

func (p *Plan) retire(r Runner, atMs int64, reason string) {
	p.Retire = append(p.Retire, Retire{ID: r.ID, AtMs: atMs})
	p.Counts.RetiredRunners++
	p.change(backup.ActionKeptRunnerRetired, r.ID, r.Pool, reason)
}

func (p *Plan) token(t Token, in Input) {
	switch {
	case !t.Held && in.Fresh:
		// An expired token joins no runner, so an operator has nothing to
		// revoke.
		if t.ExpiresAtMs > in.NowMs {
			p.Counts.OpenJoinTokens++
		}
	case !t.Held:
		p.end(t, End{ID: t.ID, UsedAtMs: 0, UsedBy: "", RevokedAtMs: in.NowMs}, reasonNoRow)
	case t.UsedAtMs != 0:
		p.end(t, End{ID: t.ID, UsedAtMs: t.UsedAtMs, UsedBy: t.UsedBy, RevokedAtMs: 0}, reasonUsed)
	case t.RevokedAtMs != 0:
		p.end(t, End{ID: t.ID, UsedAtMs: 0, UsedBy: "", RevokedAtMs: t.RevokedAtMs}, reasonRevoked)
	default:
	}
}

func (p *Plan) end(t Token, e End, reason string) {
	p.End = append(p.End, e)
	p.Counts.EndedJoinTokens++
	p.change(backup.ActionKeptJoinTokenEnded, t.ID, t.Pool, reason)
}

func (p *Plan) change(action, id, pool, reason string) {
	p.Changes = append(p.Changes, Change{Action: action, ID: id, Pool: pool, Reason: reason})
}
