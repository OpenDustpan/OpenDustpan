//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package job

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// walkNow returns the fixed time of the walk cases. The walk deletes nothing
// in them, so the time does not matter.
func walkNow() time.Time {
	return time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
}

// errNoNamespace fails the namespace read of each job of the walk cases, so a
// case counts the jobs that the walk reads and deletes nothing.
var errNoNamespace = errors.New("no namespace in this case")

// noNamespaces is a NamespaceReader that knows no namespace.
type noNamespaces struct{}

func (noNamespaces) GetNamespace(context.Context, namespace.Name) (namespace.Namespace, error) {
	return namespace.Namespace{}, errNoNamespace
}

// listedJobs is a Store that lists n jobs, newest first, one page of at most
// f.Limit jobs from f.After. The ID of job i is job-<i>, padded so that the
// IDs sort as the jobs do. Each other method panics.
type listedJobs struct {
	Store

	n int
}

// jobIDAt returns the ID of the job at position i of the list, newest first.
func jobIDAt(i int) ID {
	return ID(fmt.Sprintf("%s%06d", IDPrefix, i))
}

func (l listedJobs) List(_ context.Context, f Filter) (Page, error) {
	start := 0

	if f.After != "" {
		start = l.n

		for i := range l.n {
			if jobIDAt(i) == f.After {
				start = i + 1

				break
			}
		}
	}

	end := min(start+f.Limit, l.n)

	var page Page

	for i := start; i < end; i++ {
		var j Job

		j.ID = jobIDAt(i)
		page.Jobs = append(page.Jobs, j)
	}

	if end < l.n {
		page.After = jobIDAt(end - 1)
	}

	return page, nil
}

// cursorBox keeps the place of the walk in memory. It names no blob. A set err fails each
// read with it.
type cursorBox struct {
	mu    sync.Mutex
	after ID
	err   error
}

func (c *cursorBox) ArtifactSweepCursor(context.Context) (ID, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.after, c.err
}

func (*cursorBox) ArtifactNames(context.Context, namespace.Name, ID) (ArtifactNames, error) {
	return ArtifactNames{Plans: nil, Parts: nil, ChunkKeys: nil}, ErrNotFound
}

func (c *cursorBox) SetArtifactSweepCursor(_ context.Context, after ID) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.after = after

	return nil
}

// walkSweeper returns a sweeper whose walk reads n listed jobs and keeps its
// place in c. The read of the namespace of each job fails, so the walk deletes
// nothing and counts each job that it reads.
func walkSweeper(n int, c *cursorBox) *ArtifactSweeper {
	var nobody identity.Principal

	return &ArtifactSweeper{
		jobs: listedJobs{Store: nil, n: n}, names: c, blobs: nil, namespaces: noNamespaces{},
		guard: nil, onDeleteWait: nil, clock: nil, operations: nil, audit: nil,
		principal: nobody, authorizer: nil,
		logger: slog.New(slog.DiscardHandler), now: walkNow,
	}
}

// TestSweepWalkContinuesFromItsPlace shows that the walk of one run reads at
// most maxArtifactSweepPages pages, stores where it stopped, and that the walk
// of the next run starts there, until it reaches the oldest job and stores an
// empty place.
func TestSweepWalkContinuesFromItsPlace(t *testing.T) {
	t.Parallel()

	perRun := maxArtifactSweepPages * artifactSweepBatch
	total := 2*perRun + 3
	c := &cursorBox{mu: sync.Mutex{}, after: "", err: nil}
	s := walkSweeper(total, c)

	want := []struct {
		from, next ID
		jobs       int
	}{
		{from: "", next: jobIDAt(perRun - 1), jobs: perRun},
		{from: jobIDAt(perRun - 1), next: jobIDAt(2*perRun - 1), jobs: perRun},
		{from: jobIDAt(2*perRun - 1), next: "", jobs: 3},
		{from: "", next: jobIDAt(perRun - 1), jobs: perRun},
	}

	for i, w := range want {
		var res ArtifactSweepResult

		if err := s.walk(t.Context(), walkNow(), &res); err != nil {
			t.Fatalf("walk %d = %v", i, err)
		}

		if res.WalkFrom != w.from || res.WalkNext != w.next || res.Jobs != w.jobs || res.Failed != w.jobs {
			t.Fatalf("walk %d = from %q, next %q, %d jobs, %d failed; want from %q, next %q, %d jobs", i,
				res.WalkFrom, res.WalkNext, res.Jobs, res.Failed, w.from, w.next, w.jobs)
		}

		if c.after != w.next {
			t.Fatalf("walk %d stored %q, want %q", i, c.after, w.next)
		}
	}
}

// TestHostileSweepWalkPlaceIsNotAJobID gives the walk a stored place that is
// not a job ID, as if the check of the store failed. The walk starts at the
// newest job, gives the reason, and never lists from the bad place.
func TestHostileSweepWalkPlaceIsNotAJobID(t *testing.T) {
	t.Parallel()

	for _, bad := range []ID{"../job-1", "job-", "JOB-1", "job-1/x", "job-1\n"} {
		t.Run(string(bad), func(t *testing.T) {
			t.Parallel()

			c := &cursorBox{mu: sync.Mutex{}, after: bad, err: nil}

			var res ArtifactSweepResult

			if err := walkSweeper(3, c).walk(t.Context(), walkNow(), &res); err != nil {
				t.Fatalf("walk = %v", err)
			}

			if res.WalkRestarted != walkRestartDamaged || res.WalkFrom != "" || res.Jobs != 3 || c.after != "" {
				t.Fatalf("walk = %+v, stored %q; want a restart at the newest job over 3 jobs", res, c.after)
			}
		})
	}
}

// TestSweepWalkStartsAgainAfterADamagedPlace shows that a store that reads a
// damaged place starts the walk at the newest job and gives the reason, and
// that any other read error stops the walk and stores nothing.
func TestSweepWalkStartsAgainAfterADamagedPlace(t *testing.T) {
	t.Parallel()

	c := &cursorBox{mu: sync.Mutex{}, after: "", err: fmt.Errorf("%w: cursor", ErrDamaged)}

	var res ArtifactSweepResult

	if err := walkSweeper(3, c).walk(t.Context(), walkNow(), &res); err != nil {
		t.Fatalf("walk = %v", err)
	}

	if res.WalkRestarted != walkRestartDamaged || res.Jobs != 3 {
		t.Fatalf("walk = %+v, want a restart over 3 jobs", res)
	}

	failing := &cursorBox{mu: sync.Mutex{}, after: jobIDAt(1), err: errNoNamespace}

	var failed ArtifactSweepResult

	if err := walkSweeper(3, failing).walk(t.Context(), walkNow(), &failed); !errors.Is(err, errNoNamespace) {
		t.Fatalf("walk = %v, want the read error", err)
	}

	if failed.Jobs != 0 || failing.after != jobIDAt(1) {
		t.Fatalf("walk = %+v, stored %q; want no job and the place kept", failed, failing.after)
	}
}
