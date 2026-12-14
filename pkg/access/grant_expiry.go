package access

import (
	"fmt"
	"time"
)

// grantMaxExpiry is the longest life of a grant: one year and one day.
const grantMaxExpiry = 366 * 24 * time.Hour

// grantMaxExpiryDays is the life of grantMaxExpiry in days, for the message.
const grantMaxExpiryDays = 366

func validateGrantExpiry(expiresAt *time.Time, now time.Time) error {
	if expiresAt == nil {
		return nil
	}
	expiry := expiresAt.UTC().Truncate(time.Millisecond)
	now = now.UTC().Truncate(time.Millisecond)
	if !expiry.After(now) {
		return fmt.Errorf("%w: expiresAt must be after the server time", ErrInvalid)
	}
	if expiry.After(now.Add(grantMaxExpiry)) {
		return fmt.Errorf("%w: expiresAt must be at most %d days after the server time", ErrInvalid, grantMaxExpiryDays)
	}
	return nil
}

func normalizeGrantExpiry(expiresAt *time.Time) *time.Time {
	if expiresAt == nil {
		return nil
	}
	t := expiresAt.UTC().Truncate(time.Millisecond)
	return &t
}

func liveGrants(grants []Grant, now time.Time) []Grant {
	if len(grants) == 0 {
		return grants
	}
	out := make([]Grant, 0, len(grants))
	for i := range grants {
		if grants[i].ExpiresAt != nil && !grants[i].ExpiresAt.After(now) {
			continue
		}
		out = append(out, grants[i])
	}
	return out
}
