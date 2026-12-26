package sqlite_test

import (
	"path/filepath"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/samlreplay"
	"opendustpan.org/opendustpan/internal/samlreplay/samlreplaytest"
	"opendustpan.org/opendustpan/internal/store/sqlite"
)

var _ samlreplay.Store = (*sqlite.Store)(nil)

// TestUsedAssertionConformance runs the suite of the records of used SAML
// assertions. One file allows one store, so each Open gives that store. A reopen
// closes it and opens a new one on the same file.
func TestUsedAssertionConformance(t *testing.T) {
	t.Parallel()

	samlreplaytest.Run(t, func(t *testing.T) samlreplaytest.Harness {
		t.Helper()

		path := filepath.Join(t.TempDir(), "dustpan.db")

		copyTemplate(t, path)

		var (
			mu      sync.Mutex
			current *sqlite.Store
		)

		return samlreplaytest.Harness{
			Open: func(t *testing.T) samlreplay.Store {
				t.Helper()

				mu.Lock()
				defer mu.Unlock()

				if current == nil {
					current = openPath(t, path)
				}

				return current
			},
			Reopen: func(t *testing.T, old samlreplay.Store) samlreplay.Store {
				t.Helper()

				mu.Lock()
				defer mu.Unlock()

				if old != samlreplay.Store(current) {
					t.Fatal("reopen: store is not the open store")
				}

				if err := current.Close(); err != nil {
					t.Fatalf("close store: %v", err)
				}

				current = openPath(t, path)

				return current
			},
		}
	})
}
