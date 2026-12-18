package claimdenial_test

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/claimdenial"
)

// emitted is one entry that the counter asked to write.
type emitted struct {
	code  string
	job   string
	count int
}

// sink collects the entries. It fails the first fails appends.
type sink struct {
	got   []emitted
	fails int
}

func (s *sink) emit(code, job string, count int) bool {
	if s.fails > 0 {
		s.fails--

		return false
	}

	s.got = append(s.got, emitted{code: code, job: job, count: count})

	return true
}

func clock() (func() time.Time, func(time.Duration)) {
	now := time.Date(2031, time.March, 4, 5, 6, 7, 0, time.UTC)

	return func() time.Time { return now }, func(d time.Duration) { now = now.Add(d) }
}

// TestFirstGiveBackWritesAndTheRestCount proves that the first give-back of a
// job and a code writes, that the others in the window only count, and that
// another code or another job has its own key.
func TestFirstGiveBackWritesAndTheRestCount(t *testing.T) {
	t.Parallel()

	now, _ := clock()
	c, s := claimdenial.New(now), &sink{got: nil, fails: 0}

	c.Count("job-unread", "job-1", s.emit)
	c.Count("job-unread", "job-1", s.emit)
	c.Count("fence-unread", "job-1", s.emit)
	c.Count("job-unread", "job-2", s.emit)

	want := []emitted{
		{code: "job-unread", job: "job-1", count: 1},
		{code: "fence-unread", job: "job-1", count: 1},
		{code: "job-unread", job: "job-2", count: 1},
	}
	if len(s.got) != len(want) {
		t.Fatalf("entries = %+v, want %+v", s.got, want)
	}

	for i := range want {
		if s.got[i] != want[i] {
			t.Fatalf("entry %d = %+v, want %+v", i, s.got[i], want[i])
		}
	}

	drained := &sink{got: nil, fails: 0}
	c.Drain(drained.emit)

	if len(drained.got) != 1 || drained.got[0] != (emitted{code: "job-unread", job: "job-1", count: 1}) {
		t.Fatalf("drain = %+v, want one count of 1 for job-unread of job-1", drained.got)
	}
}

// TestFailedAppendGivesTheWriteBack proves that a failed append goes to the next
// give-back together with the count of the failed one.
func TestFailedAppendGivesTheWriteBack(t *testing.T) {
	t.Parallel()

	now, _ := clock()
	c, s := claimdenial.New(now), &sink{got: nil, fails: 1}

	c.Count("gates-unread", "job-1", s.emit)
	c.Count("gates-unread", "job-1", s.emit)

	if len(s.got) != 1 || s.got[0].count != 2 {
		t.Fatalf("entries = %+v, want one entry with count 2", s.got)
	}
}

// TestEndedWindowCountsGoOut proves that the count of a window that ended goes
// out with the next give-back of any job.
func TestEndedWindowCountsGoOut(t *testing.T) {
	t.Parallel()

	now, advance := clock()
	c, s := claimdenial.New(now), &sink{got: nil, fails: 0}

	for range 3 {
		c.Count("job-unread", "job-1", s.emit)
	}

	advance(2 * time.Minute)
	c.Count("job-unread", "job-2", s.emit)

	// The entry of job-1 (1), then the count of its window (2), then job-2 (1).
	if len(s.got) != 3 || s.got[1] != (emitted{code: "job-unread", job: "job-1", count: 2}) {
		t.Fatalf("entries = %+v, want the count 2 of job-1 as the second entry", s.got)
	}
}
