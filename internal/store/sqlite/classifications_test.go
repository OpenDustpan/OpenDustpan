package sqlite_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/principal/principaltest"
)

// TestExternalKeyConformance runs the suite of the external accounts.
func TestExternalKeyConformance(t *testing.T) {
	t.Parallel()

	principaltest.RunExternalKey(t, func(t *testing.T) *sqlite.Store {
		t.Helper()

		return open(t)
	})
}

// TestClassificationConformance runs the suite of the service classification
// rules.
func TestClassificationConformance(t *testing.T) {
	t.Parallel()

	principaltest.RunClassification(t, func(t *testing.T) *sqlite.Store {
		t.Helper()

		return open(t)
	})
}
