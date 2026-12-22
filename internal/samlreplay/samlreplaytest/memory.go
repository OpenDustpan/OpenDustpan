package samlreplaytest

import (
	"context"
	"sync"
	"time"

	"opendustpan.org/opendustpan/internal/samlreplay"
	"opendustpan.org/opendustpan/pkg/session"
)

// MemoryStore is the reference samlreplay.Store for tests. It keeps
// the records in memory, so it is not shared across processes. Production
// code uses the SQL stores.
type MemoryStore struct {
	used map[memoryKey]time.Time
	mu   sync.Mutex
}

var _ samlreplay.Store = (*MemoryStore)(nil)

// memoryKey is the key of a record of MemoryStore.
type memoryKey struct {
	providerID string
	digest     samlreplay.Digest
}

// NewMemoryStore returns an empty MemoryStore.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{used: map[memoryKey]time.Time{}, mu: sync.Mutex{}}
}

// UseAssertion implements samlreplay.Store.
func (m *MemoryStore) UseAssertion(
	_ context.Context, providerID string, d samlreplay.Digest, at, until time.Time,
) error {
	if err := samlreplay.Validate(providerID, d, at, until); err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	key := memoryKey{providerID: providerID, digest: d}
	if end, ok := m.used[key]; ok && end.After(at) {
		return session.ErrReplay
	}

	m.used[key] = until

	return nil
}

// PruneAssertions implements samlreplay.Store.
func (m *MemoryStore) PruneAssertions(_ context.Context, at time.Time) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	var n int64

	for k, end := range m.used {
		if !end.After(at.Add(-samlreplay.PruneDelay)) {
			delete(m.used, k)

			n++
		}
	}

	return n, nil
}
