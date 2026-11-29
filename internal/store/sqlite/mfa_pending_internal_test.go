package sqlite

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/mfa"
)

// TestValidStoredPendingRefusesAFailureCountOutOfRange sends a stored pending
// sign-in with a failure count out of range straight to the check of the read
// path, as if the CHECK clause of the table had failed. The table refuses a
// negative count, so no raw row can reach the check through the store. The
// check alone must refuse it with mfa.ErrInvalid. The test fails when the
// range check of the failure count in validStoredPending (p.Failures < 0 or
// above mfa.PendingMaxFailures) is removed.
func TestValidStoredPendingRefusesAFailureCountOutOfRange(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.November, 25, 9, 0, 0, 0, time.UTC)
	good := mfa.Pending{
		CreatedAt: now, ExpiresAt: now.Add(mfa.PendingLifetime), FirstAt: now, ID: "psi-1", PersonID: "prn-1",
		Method: mfa.FirstPassword, SourceIP: "192.0.2.1", UserAgent: "agent", Failures: 0, EnrollsOnly: false,
	}

	if err := validStoredPending(good); err != nil {
		t.Fatalf("validStoredPending of a good row: %v", err)
	}

	cases := []struct {
		name     string
		failures int
	}{
		{name: "a negative failure count", failures: -1},
		{name: "a failure count above the limit", failures: mfa.PendingMaxFailures + 1},
	}

	for _, c := range cases {
		p := good
		p.Failures = c.failures

		if err := validStoredPending(p); !errors.Is(err, mfa.ErrInvalid) {
			t.Fatalf("%s: err = %v, want ErrInvalid", c.name, err)
		}
	}
}
