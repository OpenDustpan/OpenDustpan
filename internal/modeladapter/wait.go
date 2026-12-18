package modeladapter

import (
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// maxWaitValue bounds a parsed wait so that the arithmetic cannot overflow.
const maxWaitValue = 24 * time.Hour

// ParseWait returns the wait that the headers ask for. It reads the headers
// in order and uses the first value that parses. With no list it reads
// retry-after. The wait is 0 when no header gives one.
func ParseWait(h http.Header, names []string, now time.Time) time.Duration {
	if len(names) == 0 {
		names = []string{"retry-after"}
	}

	for _, name := range names {
		v := strings.TrimSpace(h.Get(name))
		if v == "" {
			continue
		}

		if d, ok := parseWaitValue(name, v, now); ok {
			return d
		}
	}

	return 0
}

// parseWaitValue parses one value in the four forms: a decimal number
// (seconds, or milliseconds for a header name that ends in -ms), a duration,
// an HTTP date and an RFC 3339 time.
func parseWaitValue(name, v string, now time.Time) (time.Duration, bool) {
	if f, err := strconv.ParseFloat(v, 64); err == nil {
		if math.IsNaN(f) || math.IsInf(f, 0) || f < 0 {
			return 0, false
		}

		unit := float64(time.Second)
		if strings.HasSuffix(strings.ToLower(name), "-ms") {
			unit = float64(time.Millisecond)
		}

		return clampWait(f * unit), true
	}

	if d, err := time.ParseDuration(v); err == nil && d >= 0 {
		return clampWait(float64(d)), true
	}

	if t, err := http.ParseTime(v); err == nil {
		return clampWait(float64(max(t.Sub(now), 0))), true
	}

	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return clampWait(float64(max(t.Sub(now), 0))), true
	}

	return 0, false
}

func clampWait(ns float64) time.Duration {
	if ns > float64(maxWaitValue) {
		return maxWaitValue
	}

	return time.Duration(ns)
}
