package audittest

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
)

// swapRecord returns the record that the swap cases start from.
func swapRecord() audit.ChainRecord {
	return audit.ChainRecord{
		ChangedAt: time.Date(2026, time.October, 12, 12, 0, 0, 0, time.UTC), ChangedBy: "alice",
		State: audit.ChainStateOn, Pending: false, EnteredMaintenance: false,
		MigratingAt: time.Time{}, LogReplaced: false,
	}
}

// storedRecord reads the record of s.
func storedRecord(t *testing.T, s ChainStore) audit.ChainRecord {
	t.Helper()

	rec, err := s.ChainRecord(t.Context())
	if err != nil {
		t.Fatalf("read chain record: %v", err)
	}

	return rec
}

// testChainRecordSwapStale checks that an instance that decided from an
// earlier record cannot overwrite the decision of another instance.
func testChainRecordSwapStale(t *testing.T, ts ChainTestStore) {
	t.Helper()

	read := swapRecord()
	if err := StoreRecord(t.Context(), ts.Store, read); err != nil {
		t.Fatalf("store chain record: %v", err)
	}

	waiting, noted := read, read
	waiting.Pending = true
	noted.EnteredMaintenance = true

	if err := ts.Store.SwapChainRecord(t.Context(), read, waiting); err != nil {
		t.Fatalf("first swap: %v", err)
	}

	if err := ts.Store.SwapChainRecord(t.Context(), read, noted); !errors.Is(err, audit.ErrChainRecordChanged) {
		t.Fatalf("second swap from the same record: err = %v, want ErrChainRecordChanged", err)
	}

	if got := storedRecord(t, ts.Store); got != waiting {
		t.Fatalf("chain record after the refused swap = %+v, want %+v", got, waiting)
	}

	ts.DeleteChainState(t)

	if err := ts.Store.SwapChainRecord(t.Context(), waiting, noted); !errors.Is(err, audit.ErrChainStateMissing) {
		t.Fatalf("swap with no row: err = %v, want ErrChainStateMissing", err)
	}
}

// testChainRecordSwapFields checks that a difference in one field is enough
// to refuse a swap.
func testChainRecordSwapFields(t *testing.T, ts ChainTestStore) {
	t.Helper()

	stored := swapRecord()
	if err := StoreRecord(t.Context(), ts.Store, stored); err != nil {
		t.Fatalf("store chain record: %v", err)
	}

	next := stored
	next.ChangedBy = "mallory"

	for name, change := range map[string]func(r *audit.ChainRecord){
		"changed at":          func(r *audit.ChainRecord) { r.ChangedAt = r.ChangedAt.Add(time.Millisecond) },
		"changed by":          func(r *audit.ChainRecord) { r.ChangedBy = "bob" },
		"state":               func(r *audit.ChainRecord) { r.State = audit.ChainStateOff },
		"pending":             func(r *audit.ChainRecord) { r.Pending = true },
		"entered maintenance": func(r *audit.ChainRecord) { r.EnteredMaintenance = true },
		"migrating at":        func(r *audit.ChainRecord) { r.MigratingAt = r.ChangedAt },
		"log replaced":        func(r *audit.ChainRecord) { r.LogReplaced = true },
	} {
		old := stored
		change(&old)

		if err := ts.Store.SwapChainRecord(t.Context(), old, next); !errors.Is(err, audit.ErrChainRecordChanged) {
			t.Errorf("swap with another %s: err = %v, want ErrChainRecordChanged", name, err)
		}
	}

	if got := storedRecord(t, ts.Store); got != stored {
		t.Fatalf("chain record after the refused swaps = %+v, want %+v", got, stored)
	}
}

// testChainRecordSwapRace checks that one of several concurrent swaps from
// one record wins, and that each other one gets ErrChainRecordChanged.
func testChainRecordSwapRace(t *testing.T, ts ChainTestStore) {
	t.Helper()

	const writers = 8

	read := swapRecord()
	if err := StoreRecord(t.Context(), ts.Store, read); err != nil {
		t.Fatalf("store chain record: %v", err)
	}

	errs := make([]error, writers)

	var wg sync.WaitGroup

	for i := range writers {
		wg.Go(func() {
			next := read
			next.ChangedAt = read.ChangedAt.Add(time.Duration(i+1) * time.Second)
			errs[i] = ts.Store.SwapChainRecord(t.Context(), read, next)
		})
	}

	wg.Wait()

	winner := -1

	for i, err := range errs {
		switch {
		case err == nil && winner < 0:
			winner = i
		case err == nil:
			t.Errorf("writers %d and %d both swapped one record", winner, i)
		case !errors.Is(err, audit.ErrChainRecordChanged):
			t.Errorf("writer %d: err = %v, want ErrChainRecordChanged", i, err)
		default:
			// Another writer won, as the port requires.
		}
	}

	if winner < 0 {
		t.Fatal("no writer swapped the record")
	}

	want := read.ChangedAt.Add(time.Duration(winner+1) * time.Second)
	if got := storedRecord(t, ts.Store); !got.ChangedAt.Equal(want) {
		t.Fatalf("stored change time = %v, want %v of the winner", got.ChangedAt, want)
	}
}

// testChainRecordUpdates checks that two concurrent updates of different
// fields both stay in the record.
func testChainRecordUpdates(t *testing.T, ts ChainTestStore) {
	t.Helper()

	for range 20 {
		if err := StoreRecord(t.Context(), ts.Store, swapRecord()); err != nil {
			t.Fatalf("store chain record: %v", err)
		}

		var wg sync.WaitGroup

		for _, change := range []func(r *audit.ChainRecord){
			func(r *audit.ChainRecord) { r.Pending = true },
			func(r *audit.ChainRecord) { r.EnteredMaintenance = true },
			func(r *audit.ChainRecord) { r.LogReplaced = true },
		} {
			wg.Go(func() {
				if err := updateRecord(t.Context(), ts.Store, change); err != nil {
					t.Errorf("update chain record: %v", err)
				}
			})
		}

		wg.Wait()

		if got := storedRecord(t, ts.Store); !got.Pending || !got.EnteredMaintenance || !got.LogReplaced {
			t.Fatalf("chain record after three updates = %+v, want each change", got)
		}
	}
}

// updateRecord applies change to the stored record of s.
func updateRecord(ctx context.Context, s audit.ChainStore, change func(r *audit.ChainRecord)) error {
	_, err := audit.UpdateChainRecord(ctx, s, func(r audit.ChainRecord) (audit.ChainRecord, error) {
		change(&r)

		return r, nil
	})

	return err
}
