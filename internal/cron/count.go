package cron

import (
	"math/bits"
	"time"
)

const (
	dayLength = hoursPerDay * time.Hour
	// A Gregorian cycle has 400 years with 97 leap days and whole weeks.
	// Unlike the shorter search window in Next, it spans century exceptions.
	calendarDays = 146097
)

// Count returns the number of runs in [from, until). It counts matching
// dates over at most one calendar cycle, regardless of the number of runs.
func (s Schedule) Count(from, until time.Time) int64 {
	if !from.Before(until) || s.minutes == 0 {
		return 0
	}

	first := from.UTC().Truncate(dayLength)
	end := until.UTC().Truncate(dayLength)
	// Sub saturates after about 292 years. Unix seconds cover the entire
	// range of millisecond timestamps in the store.
	days := (end.Unix() - first.Unix()) / int64(dayLength/time.Second)
	perDay := int64(bits.OnesCount64(s.hours) * bits.OnesCount64(s.minutes))

	return s.matchingDays(first, days)*perDay + s.before(until.UTC()) - s.before(from.UTC())
}

func (s Schedule) matchingDays(first time.Time, days int64) int64 {
	cycles, tail := days/calendarDays, days%calendarDays

	var count int64

	// Convert to calendar fields once per month. Each of the first tail
	// dates occurs once more than the number of complete cycles.
	for left := min(days, calendarDays); left > 0; {
		year, month, day := first.Date()
		next := time.Date(year, month+1, 1, 0, 0, 0, 0, time.UTC)
		n := min(left, int64(next.Sub(first)/dayLength))
		weekday := first.Weekday()

		for i := range n {
			if s.matchesDate(month, day, weekday) {
				count += cycles
				if i < tail {
					count++
				}
			}

			day++
			weekday = (weekday + 1) % daysPerWeek
		}

		first = next
		left -= n
		tail -= n
	}

	return count
}

// before counts runs on the UTC date of t strictly before t.
func (s Schedule) before(t time.Time) int64 {
	if !s.matchesDay(t) {
		return 0
	}

	var count int64

	for floor := 0; ; {
		minute, ok := s.firstTimeOfDay(floor)
		if !ok || time.Duration(minute)*time.Minute >= t.Sub(t.Truncate(dayLength)) {
			return count
		}

		count++
		floor = minute + 1
	}
}
