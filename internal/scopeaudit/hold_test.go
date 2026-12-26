package scopeaudit_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/scopeaudit"
	"opendustpan.org/opendustpan/pkg/audit"
)

var errWriteFailed = errors.New("the write failed")

// liveStore is a fakeServerStore that refuses an append with an ended context.
type liveStore struct{ fakeServerStore }

func (s *liveStore) AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error) {
	if err := ctx.Err(); err != nil {
		return audit.Entry{}, fmt.Errorf("append: %w", err)
	}

	return s.fakeServerStore.AppendServer(ctx, e)
}

// TestHoldDuringKeepsTheEntriesUntilTheEnd proves that a refusal in the
// context of the write reaches the store only after the write, one time, for
// each end of the write, and that a refusal in another context reaches it at
// once.
func TestHoldDuringKeepsTheEntriesUntilTheEnd(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name string
		end  func(cancel context.CancelFunc) error
		want error
	}{
		{"the write passes", func(context.CancelFunc) error { return nil }, nil},
		{"the write fails", func(context.CancelFunc) error { return errWriteFailed }, errWriteFailed},
		{"the context ends", func(cancel context.CancelFunc) error { cancel(); return errWriteFailed }, errWriteFailed},
		{"the write panics", func(context.CancelFunc) error { panic("the write panics") }, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			checkHold(t, tt.end, tt.want)
		})
	}
}

// checkHold records one refusal in a write that ends with end.
func checkHold(t *testing.T, end func(cancel context.CancelFunc) error, want error) {
	t.Helper()

	at := time.Date(2026, time.October, 20, 12, 0, 0, 0, time.UTC)
	store := &liveStore{fakeServerStore{err: nil, entries: nil}}

	rec, err := scopeaudit.New(store, itemFamily(), func() time.Time { return at })
	if err != nil {
		t.Fatalf("new: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	func() {
		defer func() {
			if v := recover(); v != nil {
				t.Logf("recovered: %v", v)
			}
		}()

		err = scopeaudit.HoldDuring(ctx, nil, func(ctx context.Context) error {
			recErr := rec.RecordOutOfScope(ctx, nsA, "put", scopeaudit.OutsideNamespace)
			if recErr != nil || len(store.entries) != 0 || !scopeaudit.Holding(ctx) {
				t.Errorf("record = %v with %d entries in the write, want none", recErr, len(store.entries))
			}

			return end(cancel)
		})
	}()

	if !errors.Is(err, want) {
		t.Errorf("HoldDuring = %v, want %v", err, want)
	}

	if n := len(store.entries); n != 1 {
		t.Fatalf("%d entries after the write, want 1", n)
	}

	checkSecurityEntry(t, &store.entries[0], at)

	if err = rec.RecordOutOfScope(t.Context(), nsA, "put", scopeaudit.OutsideNamespace); err != nil {
		t.Fatalf("record: %v", err)
	}

	if n := len(store.entries); n != 2 {
		t.Errorf("%d entries after a refusal outside a write, want 2", n)
	}
}

// lostEntryWords counts the words of the lost entry and its error in log.
func lostEntryWords(log string) int {
	n := 0

	for _, want := range []string{errAppendFailed.Error(), scopeaudit.ActionOutOfScope, nsA.String()} {
		if strings.Contains(log, want) {
			n++
		}
	}

	return n
}

// TestHoldDuringReportsAFailedAppend proves that a lost entry is not silent:
// it is in the error of a write that failed, and in the log of a write that
// passed, whose change is stored.
func TestHoldDuringReportsAFailedAppend(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name     string
		writeErr error
		words    int
	}{{"the write failed", errWriteFailed, 0}, {"the write passed", nil, 3}} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			rec, err := scopeaudit.New(&fakeServerStore{err: errAppendFailed, entries: nil}, itemFamily(), nil)
			if err != nil {
				t.Fatalf("new: %v", err)
			}

			var log bytes.Buffer

			err = scopeaudit.HoldDuring(t.Context(), slog.New(slog.NewTextHandler(&log, nil)),
				func(ctx context.Context) error {
					if recErr := rec.RecordOutOfScope(ctx, nsA, "put", scopeaudit.OutsideNamespace); recErr != nil {
						t.Errorf("record: %v", recErr)
					}

					return tt.writeErr
				})

			if !errors.Is(err, tt.writeErr) || errors.Is(err, errAppendFailed) != (tt.writeErr != nil) {
				t.Errorf("HoldDuring = %v, want %v and the append error only when the write failed", err, tt.writeErr)
			}

			if got := lostEntryWords(log.String()); got != tt.words {
				t.Errorf("log %q names %d words of the lost entry, want %d", log.String(), got, tt.words)
			}
		})
	}
}
