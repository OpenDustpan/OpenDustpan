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

// twoPages is a job list with one apply on each of two pages.
type twoPages struct{}

func (twoPages) List(_ context.Context, f job.Filter) (job.Page, error) {
	var j job.Job

	j.ID, j.Phases = "job-a", make([]job.Phase, 1)
	j.Phases[0].Kind = job.PhaseApply

	if f.After == "" {
		return job.Page{Jobs: []job.Job{j}, Damaged: nil, After: "job-a"}, nil
	}

	j.ID = "job-b"

	return job.Page{Jobs: []job.Job{j}, Damaged: nil, After: ""}, nil
}

// TestActiveJobsReadsEachPage proves that a job after the first page counts.
func TestActiveJobsReadsEachPage(t *testing.T) {
	t.Parallel()

	active, err := activejobs.New(twoPages{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	got, err := active.ActiveJobs(t.Context())
	if err != nil || len(got) != 2 || got[0].ID != "job-a" || got[1].ID != "job-b" {
		t.Fatalf("ActiveJobs over two pages = %v, %v; want the job of each page", got, err)
	}
}
