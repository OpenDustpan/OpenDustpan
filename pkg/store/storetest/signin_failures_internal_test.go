package storetest

import (
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/internal/authgate/authgatetest"
)

// TestSharedFailuresAcrossMinutes runs the case of the shared budget on a
// clock that passes the end of a minute between any two misses. The case
// must hold at each time of the day, also when a minute ends inside it.
func TestSharedFailuresAcrossMinutes(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, time.October, 13, 20, 0, 0, 0, time.UTC)

	var reads atomic.Int64

	store := authgatetest.NewMemory(func() time.Time {
		return start.Add(time.Duration(reads.Add(1)) * time.Minute)
	})

	testFailuresShared(t, SignInFailureHarness{
		Open: func(*testing.T, time.Duration) authgate.FailureCounter { return store },
	})
}
