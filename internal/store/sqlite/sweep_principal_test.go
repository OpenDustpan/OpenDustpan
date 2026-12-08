package sqlite_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// TestSweepPrincipalConformance proves that the SQLite store keeps the
// subject of each housekeeping sweep in its audit entry and its run record.
func TestSweepPrincipalConformance(t *testing.T) {
	t.Parallel()

	storetest.RunSweepPrincipal(t, func(t *testing.T) storetest.SweepPrincipalStore {
		t.Helper()

		return open(t)
	})
}
