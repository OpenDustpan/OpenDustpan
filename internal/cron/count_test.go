package cron_test

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/cron"
)

func TestCountCalendarCycles(t *testing.T) {
	t.Parallel()

	const cycles = 500000

	start := utc(2000, 1, 1, 0, 0)
	end := start.AddDate(400*cycles, 0, 1)

	for _, tc := range []struct {
		expr string
		want int64
	}{
		{"0 * * * *", (146097*cycles + 1) * 24},
		{"0 0 29 2 *", 97 * cycles},
		{"0 0 * * 6", 20871*cycles + 1},
	} {
		s, err := cron.Parse(tc.expr)
		if err != nil {
			t.Fatal(err)
		}

		if got := s.Count(start, end); got != tc.want {
			t.Errorf("%s: count = %d, want %d", tc.expr, got, tc.want)
		}
	}
}

func TestCountAgreesWithNext(t *testing.T) {
	t.Parallel()

	from := utc(2096, 2, 29, 1, 30)
	for _, expr := range []string{"30 1,8,22 * * *", "0 0 29 2 *", "0 1 1,15 * 7", "30 1 */2 2-4 1-5"} {
		s, err := cron.Parse(expr)
		if err != nil {
			t.Fatal(err)
		}

		for _, start := range []time.Time{from, from.Add(time.Millisecond)} {
			for _, end := range []time.Time{from, from.Add(time.Hour), from.AddDate(8, 0, 0)} {
				want := countWithNext(s, start, end)
				if got := s.Count(start, end); got != want {
					t.Errorf("%s [%v, %v): count = %d, want %d", expr, start, end, got, want)
				}
			}
		}
	}
}

func countWithNext(s cron.Schedule, start, end time.Time) int64 {
	var count int64

	for run, ok := s.Next(start.Add(-time.Nanosecond)); ok && run.Before(end); run, ok = s.Next(run) {
		count++
	}

	return count
}
