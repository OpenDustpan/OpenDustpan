package activejobs_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/activejobs"
	"opendustpan.org/opendustpan/pkg/job"
)

// sameCursor is a job list whose cursor never moves.
type sameCursor struct{}

func (sameCursor) List(context.Context, job.Filter) (job.Page, error) {
	return job.Page{Jobs: nil, Damaged: nil, After: "job-a"}, nil
}

// TestActiveJobsStopsOnARepeatedPage proves that a store whose cursor does not
// move ends the read with an error.
func TestActiveJobsStopsOnARepeatedPage(t *testing.T) {
	t.Parallel()

	active, err := activejobs.New(sameCursor{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if got, err := active.ActiveJobs(t.Context()); err == nil {
		t.Fatalf("ActiveJobs over a repeated page = %v, want an error", got)
	}
}

func TestNewNeedsAStore(t *testing.T) {
	t.Parallel()

	if _, err := activejobs.New(nil); !errors.Is(err, job.ErrInvalid) {
		t.Fatalf("New(nil) = %v, want ErrInvalid", err)
	}
}

// damagedPhase is a job list with one job whose current phase does not exist.
type damagedPhase struct{ current int }

func (d damagedPhase) List(context.Context, job.Filter) (job.Page, error) {
	var j job.Job

	j.ID, j.Current = "job-a", d.current

	return job.Page{Jobs: []job.Job{j}, Damaged: nil, After: ""}, nil
}

// TestActiveJobsCountsAnUnknownPhase proves that a job whose current phase
// does not exist counts as a change.
func TestActiveJobsCountsAnUnknownPhase(t *testing.T) {
	t.Parallel()

	for _, current := range []int{-1, 0} {
		active, err := activejobs.New(damagedPhase{current: current})
		if err != nil {
			t.Fatalf("New: %v", err)
		}

		if got, err := active.ActiveJobs(t.Context()); err != nil || len(got) != 1 {
			t.Fatalf("ActiveJobs with the phase %d = %v, %v; want the job", current, got, err)
		}
	}
}
