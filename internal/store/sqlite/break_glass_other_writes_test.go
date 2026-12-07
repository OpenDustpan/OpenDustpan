package sqlite_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/store/storetest"
)

func TestBreakGlassOtherWritesConformance(t *testing.T) {
	t.Parallel()

	storetest.RunBreakGlassOtherWrites(t, func(t *testing.T) storetest.BreakGlassWriteStore {
		t.Helper()

		return open(t)
	})
}
