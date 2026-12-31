// Package activejobs lists the jobs that run a phase that changes resources,
// state or the code in git, for maintenance mode. It implements
// maintenance.Jobs over a job store. The conformance cases are in package
// job/jobtest.
package activejobs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/maintenance"
)

// Lister reads pages of jobs. job.Store implements it.
type Lister interface {
	List(ctx context.Context, f job.Filter) (job.Page, error)
}

// Reader is the maintenance.Jobs of a job store. The zero value is not usable:
// call New.
type Reader struct {
	jobs Lister
}

// New returns the maintenance.Jobs over jobs. It returns an error that wraps
// job.ErrInvalid for a nil jobs.
func New(jobs Lister) (*Reader, error) {
	if jobs == nil {
		return nil, fmt.Errorf("%w: the active jobs need a job store", job.ErrInvalid)
	}

	return &Reader{jobs: jobs}, nil
}

// errPageRepeats reports a job list whose next page starts where the page
// before started.
var errPageRepeats = errors.New("the job list gave the same page again")

// ActiveJobs implements maintenance.Jobs. A dispatched job is not in the list:
// no executor has its phase. The executor gets the phase only when the job is
// running, and maintenance mode refuses the write that makes it running.
func (a *Reader) ActiveJobs(ctx context.Context) ([]maintenance.ActiveJob, error) {
	f := job.Filter{
		Namespace: "", UnitID: "", States: []job.State{job.StateRunning, job.StateCanceling},
		Limit: 0, After: "",
		StateChangedBefore: time.Time{}, StateChangedAfter: time.Time{},
	}

	var out []maintenance.ActiveJob

	for {
		page, err := a.jobs.List(ctx, f)
		if err != nil {
			return nil, fmt.Errorf("list the active jobs: %w", err)
		}

		for i := range page.Jobs {
			if j := &page.Jobs[i]; changesNow(j) {
				out = append(
					out,
					maintenance.ActiveJob{ID: string(j.ID), Unit: j.Spec.Unit.String(), Phase: phaseOf(j)},
				)
			}
		}

		for i := range page.Damaged {
			out = append(out, maintenance.ActiveJob{ID: string(page.Damaged[i].ID), Unit: "", Phase: ""})
		}

		if page.After == "" {
			return out, nil
		}

		// Defense in depth: each store moves the cursor; this check stays so
		// that a store that does not cannot hold the enter without end.
		if page.After == f.After {
			return nil, errPageRepeats
		}

		f.After = page.After
	}
}

// changesNow reports whether the current phase of j changes resources, state
// or the code in git.
//
// Defense in depth: the store refuses a job whose current phase does not
// exist. This function counts such a job as a change, so that a damaged row
// never hides an apply.
func changesNow(j *job.Job) bool {
	if j.Current < 0 || j.Current >= len(j.Phases) {
		return true
	}

	return j.Phases[j.Current].Kind.Changes()
}

// phaseOf returns the kind of the current phase of j, or an empty text for a
// phase that does not exist.
func phaseOf(j *job.Job) string {
	if j.Current < 0 || j.Current >= len(j.Phases) {
		return ""
	}

	return string(j.Phases[j.Current].Kind)
}
