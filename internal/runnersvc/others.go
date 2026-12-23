// Package runnersvc holds the services of the runners of a pool that other
// domains use through their own ports.
package runnersvc

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/runner"
)

// Members reads the runners of a pool. A runner.MemberStore is one.
type Members interface {
	Runner(ctx context.Context, id string) (runner.Runner, error)
	Runners(ctx context.Context, pool string) ([]runner.Runner, error)
}

// OtherRunners tells a job.DurableClaimer whether another runner can take a phase, over the runners of a pool.
type OtherRunners struct {
	members Members
	now     func() time.Time
}

// NewOtherRunners returns the reader over members. A nil now is time.Now.
func NewOtherRunners(members Members, now func() time.Time) *OtherRunners {
	if now == nil {
		now = time.Now
	}

	return &OtherRunners{members: members, now: now}
}

// OtherRunner reports whether a runner of the pool of the runner id can take a phase of
// spec: a runner other than id and each one of refused. A runner that is offline, draining
// or retired, or whose key expired, cannot take a phase. The answer does not
// look at the work that a runner has now.
func (o *OtherRunners) OtherRunner(ctx context.Context, id string, refused []string, spec *job.Spec) (bool, error) {
	own, err := o.members.Runner(ctx, id)
	if errors.Is(err, runner.ErrNotFound) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("read runner %s: %w", id, err)
	}

	peers, err := o.members.Runners(ctx, own.Pool)
	if err != nil {
		return false, fmt.Errorf("read the runners of pool %s: %w", own.Pool, err)
	}

	now := o.now()

	return slices.ContainsFunc(peers, func(r runner.Runner) bool {
		return r.ID != id && !slices.Contains(refused, r.ID) && r.StatusAt(now) == runner.StatusOnline &&
			len(spec.MissingLabels([]map[string]string{r.Labels})) == 0
	}), nil
}
