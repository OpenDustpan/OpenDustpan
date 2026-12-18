// Package claimdenial counts the claim give-backs of the runner claimer in the
// shared denial limiter. The claimer (package job) takes the counter as an
// interface, so that the launcher contract, which links package job, does not
// link the limiter.
package claimdenial

import (
	"time"

	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/pkg/job"
)

// kind is the kind in the key of the limiter of a give-back.
const kind = "claim-give-back"

// Counter is a job.GiveBackCounter over a denylimit.Limiter. The key of a
// give-back is its job and its code, so the give-backs of one job with
// different causes count apart. The job is the principal of the key: a job has
// at most three codes, so no job reaches the bound of keys for one principal.
type Counter struct {
	limiter *denylimit.Limiter
}

var _ job.GiveBackCounter = (*Counter)(nil)

// New returns a Counter with its own limiter. now is the clock of the limiter;
// nil means time.Now. The window is the default window of the limiter.
func New(now func() time.Time) *Counter {
	return &Counter{limiter: denylimit.New(denylimit.Config{
		Window: 0, MaxKeys: 0, MaxFlush: 0, MaxKeysPerPrincipal: 0, Now: now,
	})}
}

func keyOf(code string, id job.ID) denylimit.Key {
	return denylimit.Key{Principal: string(id), Action: kind, Kind: kind, Scope: code}
}

func countOf(p denylimit.Pending) job.GiveBackCount {
	return job.GiveBackCount{Code: p.Key.Scope, Job: job.ID(p.Key.Principal), Count: p.Suppressed, Overflow: p.Overflow}
}

// Count implements job.GiveBackCounter.
func (c *Counter) Count(code string, id job.ID) job.GiveBackDecision {
	key := keyOf(code, id)
	d := c.limiter.Allow(key)

	out := job.GiveBackDecision{
		Write:    d.Write,
		Count:    d.Suppressed + 1,
		Overflow: d.Overflow,
		Earlier:  make([]job.GiveBackCount, 0, len(d.Flush)),
		Release:  func() { c.limiter.Release(key, d) },
	}

	for _, p := range d.Flush {
		out.Earlier = append(out.Earlier, countOf(p))
	}

	return out
}

// Drain implements job.GiveBackCounter.
func (c *Counter) Drain() []job.GiveBackCount {
	pending := c.limiter.Drain()
	out := make([]job.GiveBackCount, 0, len(pending))

	for _, p := range pending {
		out = append(out, countOf(p))
	}

	return out
}
