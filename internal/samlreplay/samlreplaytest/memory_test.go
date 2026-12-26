package samlreplaytest_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/samlreplay"
	"opendustpan.org/opendustpan/internal/samlreplay/samlreplaytest"
)

// TestMemoryStore runs the conformance suite on the store in memory.
func TestMemoryStore(t *testing.T) {
	t.Parallel()

	samlreplaytest.Run(t, func(*testing.T) samlreplaytest.Harness {
		store := samlreplaytest.NewMemoryStore()

		return samlreplaytest.Harness{
			Open:   func(*testing.T) samlreplay.Store { return store },
			Reopen: func(_ *testing.T, old samlreplay.Store) samlreplay.Store { return old },
		}
	})
}
