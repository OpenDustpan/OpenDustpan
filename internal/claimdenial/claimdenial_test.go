package claimdenial_test

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/claimdenial"
	"opendustpan.org/opendustpan/pkg/job"
)

func at() func() time.Time {
	now := time.Date(2031, time.March, 4, 5, 6, 7, 0, time.UTC)

	return func() time.Time { return now }
}

// TestFirstGiveBackWritesAndTheRestCount proves that the first give-back of a
// job and a code writes, that the others in the window only count, and that
// another code or another job has its own key.
func TestFirstGiveBackWritesAndTheRestCount(t *testing.T) {
	t.Parallel()

	c := claimdenial.New(at())

	if d := c.Count("job-unread", "job-1"); !d.Write || d.Count != 1 {
		t.Fatalf("first = %+v, want a write with count 1", d)
	}

	if d := c.Count("job-unread", "job-1"); d.Write {
		t.Fatalf("second give-back in the window wrote an entry: %+v", d)
	}

	for _, other := range []struct {
		code string
		id   job.ID
	}{{"fence-unread", "job-1"}, {"job-unread", "job-2"}} {
		if d := c.Count(other.code, other.id); !d.Write {
			t.Fatalf("%v shares the key of another give-back: %+v", other, d)
		}
	}

	pending := c.Drain()
	if len(pending) != 1 || pending[0].Count != 1 || pending[0].Code != "job-unread" || pending[0].Job != "job-1" {
		t.Fatalf("drain = %+v, want one count of 1 for job-unread of job-1", pending)
	}
}

// TestReleaseGivesTheWriteBack proves that a released write goes to the next
// give-back together with the count of the released one.
func TestReleaseGivesTheWriteBack(t *testing.T) {
	t.Parallel()

	c := claimdenial.New(at())

	first := c.Count("gates-unread", "job-1")
	first.Release()

	d := c.Count("gates-unread", "job-1")
	if !d.Write || d.Count != 2 {
		t.Fatalf("after release = %+v, want a write with count 2", d)
	}
}

// TestEndedWindowCountsGoOut proves that the count of a window that ended goes
// out as an earlier count with the next give-back of any job.
func TestEndedWindowCountsGoOut(t *testing.T) {
	t.Parallel()

	now := at()()
	c := claimdenial.New(func() time.Time { return now })

	c.Count("job-unread", "job-1")
	c.Count("job-unread", "job-1")
	c.Count("job-unread", "job-1")

	now = now.Add(2 * time.Minute)

	d := c.Count("job-unread", "job-2")
	if len(d.Earlier) != 1 || d.Earlier[0].Count != 2 || d.Earlier[0].Job != "job-1" {
		t.Fatalf("earlier = %+v, want one count of 2 for job-1", d.Earlier)
	}
}
