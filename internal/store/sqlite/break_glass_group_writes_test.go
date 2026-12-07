package sqlite_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/store/storetest"
)

func TestBreakGlassGroupWritesConformance(t *testing.T) {
	t.Parallel()

	storetest.RunBreakGlassGroupWrites(t, func(t *testing.T) storetest.BreakGlassWriteStore {
		t.Helper()

		return open(t)
	})
}
