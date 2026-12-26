package scopeaudit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
)

// heldWriteLimit is the longest time of the appends of one HoldDuring. It is
// longer than the busy timeout of SQLite.
const heldWriteLimit = 15 * time.Second

// held keeps the audit entries of the refusals of one store write.
type held struct {
	mu      sync.Mutex
	entries []heldEntry
}

// heldEntry is an entry and the store that it goes to.
type heldEntry struct {
	store audit.ServerStore
	entry audit.Entry
}

type heldKey struct{}

// HoldDuring runs write, a store write that can call a blob store inside its
// transaction, for example for the blob of a new item key. The store holds its
// lock and its write transaction there, so an append of an audit entry would
// wait for its own caller. An Audit that gets the context of write keeps its
// entries. HoldDuring appends them after write returned, also when write
// failed or panicked and when ctx ended: a refusal always leaves its entry.
//
// It returns the error of write, joined with the error of an append that
// failed. When write passed, its change is stored, so a failed append is not
// an error of the call: it goes to logger, which can be nil.
func HoldDuring(ctx context.Context, logger *slog.Logger, write func(ctx context.Context) error) (err error) {
	h := &held{mu: sync.Mutex{}, entries: nil}

	defer func() {
		appendErr := h.write(ctx)

		switch {
		case err != nil:
			err = errors.Join(err, appendErr)
		case appendErr != nil && logger != nil:
			logger.LogAttrs(ctx, slog.LevelError, "the audit entry of a refused blob is lost",
				slog.String("error", appendErr.Error()))
		default:
		}
	}()

	return write(context.WithValue(ctx, heldKey{}, h))
}

// Holding reports whether ctx is the context of a write of HoldDuring.
func Holding(ctx context.Context) bool {
	_, ok := ctx.Value(heldKey{}).(*held)

	return ok
}

// write appends the kept entries. It tries each entry and returns the errors
// of those that it could not append.
func (h *held) write(ctx context.Context) error {
	h.mu.Lock()
	entries := h.entries
	h.entries = nil
	h.mu.Unlock()

	if len(entries) == 0 {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), heldWriteLimit)
	defer cancel()

	var errs []error

	for i := range entries {
		e := &entries[i]
		if _, err := e.store.AppendServer(ctx, e.entry); err != nil {
			errs = append(
				errs,
				fmt.Errorf("append audit entry %s of namespace %s: %w", e.entry.Action, e.entry.Object, err),
			)
		}
	}

	return errors.Join(errs...)
}

// keep adds the entry e for store to the entries that the write of ctx holds.
// It reports false when ctx is not the context of such a write.
func keep(ctx context.Context, store audit.ServerStore, e audit.Entry) bool {
	h, ok := ctx.Value(heldKey{}).(*held)
	if !ok {
		return false
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	h.entries = append(h.entries, heldEntry{store: store, entry: e})

	return true
}
