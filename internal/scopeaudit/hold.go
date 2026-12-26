package scopeaudit

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"opendustpan.org/opendustpan/pkg/audit"
)

// Held keeps the audit entries of the refusals of one store write until the
// write ended. A blob call can run inside the transaction of a store, for
// example the write of the blob of a new item key. The store holds its lock
// and its write transaction then, so an append of an entry there waits for the
// caller of the append. The store writes the entries after it released both.
// A Held is safe to use from many goroutines.
type Held struct {
	mu      sync.Mutex
	entries []heldEntry
}

// heldEntry is an entry and the store that it goes to.
type heldEntry struct {
	store audit.ServerStore
	entry audit.Entry
}

type heldKey struct{}

// Hold returns a context in which an Audit keeps its entries in the returned
// Held. The caller must call Write after the write ended, also when it failed.
func Hold(ctx context.Context) (context.Context, *Held) {
	h := &Held{mu: sync.Mutex{}, entries: nil}

	return context.WithValue(ctx, heldKey{}, h), h
}

// Holding reports whether ctx is a context of Hold.
func Holding(ctx context.Context) bool {
	_, ok := ctx.Value(heldKey{}).(*Held)

	return ok
}

// Write appends the kept entries, each at most one time. It tries each entry
// and returns the errors of those that it could not append. The context must
// not be the one that Hold returned.
func (h *Held) Write(ctx context.Context) error {
	h.mu.Lock()
	entries := h.entries
	h.entries = nil
	h.mu.Unlock()

	var errs []error

	for i := range entries {
		e := &entries[i]
		if _, err := e.store.AppendServer(ctx, e.entry); err != nil {
			errs = append(errs, fmt.Errorf("append audit entry: %w", err))
		}
	}

	return errors.Join(errs...)
}

// keep adds the entry e for store to the Held of ctx. It reports false when
// ctx has none.
func keep(ctx context.Context, store audit.ServerStore, e audit.Entry) bool {
	h, ok := ctx.Value(heldKey{}).(*Held)
	if !ok {
		return false
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	h.entries = append(h.entries, heldEntry{store: store, entry: e})

	return true
}
