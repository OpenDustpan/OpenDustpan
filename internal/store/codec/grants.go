package codec

import (
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
)

// ExpiryToMs returns the expiry as Unix milliseconds in UTC. The second result
// is false when the grant has no expiry.
func ExpiryToMs(t *time.Time) (int64, bool, error) {
	if t == nil {
		return 0, false, nil
	}
	ms := Millis(t.UTC().Truncate(time.Millisecond))
	if ms < 0 {
		return 0, false, fmt.Errorf("%w: grant expiry is before the Unix epoch", access.ErrInvalid)
	}
	return ms, true, nil
}

// ExpiryFromMs returns the expiry of a nullable column as a UTC time. The
// second result is false when the column is NULL.
func ExpiryFromMs(ms *int64) (time.Time, bool, error) {
	if ms == nil {
		return time.Time{}, false, nil
	}
	if *ms < 0 {
		return time.Time{}, false, fmt.Errorf("%w: grant expiry is negative", access.ErrInvalid)
	}
	return FromMillis(*ms), true, nil
}
