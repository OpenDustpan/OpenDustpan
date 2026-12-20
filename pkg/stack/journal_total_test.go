package stack_test

import (
	"errors"
	"math"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/stack/stacktest"
)

// totalTestBound is the checkpoint bound of the total tests. The total bound
// of one update is stack.JournalTotalFactor times it.
const totalTestBound = 4096

// totalBatch returns a batch of one entry of about 3 KiB with sequence ID seq.
func totalBatch(seq int64) []byte {
	return journalBatch(successEntry(seq, seq, paddedState("r"+strconv.FormatInt(seq, 10), 3000)))
}

// TestJournalAppendRefusesPastTheTotalBound sends new batches to one update
// until the stored journal would pass the total bound. The batch that would
// pass it is refused with ErrTooLarge and its one-sentence answer, the refusal
// is recorded with status 413 so a complete with succeeded fails, and no blob
// or row is written for it.
func TestJournalAppendRefusesPastTheTotalBound(t *testing.T) {
	t.Parallel()

	blobs, rows := newFakeBlobs(), newFakeRows()
	w, err := stack.NewJournalEntries(blobs, rows, allowAll{}, totalTestBound, stacktest.NewRefusals())
	if err != nil {
		t.Fatalf("new journal writer: %v", err)
	}

	limit := int64(stack.JournalTotalFactor * totalTestBound)
	total := int64(0)

	for seq := int64(1); ; seq++ {
		body := totalBatch(seq)
		err := w.Append(t.Context(), journalBatchFor(body), fence())

		if total+int64(len(body)) <= limit {
			if err != nil {
				t.Fatalf("batch %d within the total bound: %v", seq, err)
			}
			total += int64(len(body))

			continue
		}

		checkTotalRefusal(t, err, blobs, rows, int(seq-1))

		return
	}
}

// checkTotalRefusal checks the refusal of a batch past the total bound: the
// error and its answer, one refusal record with status 413, and no blob or row
// beyond the stored ones.
func checkTotalRefusal(t *testing.T, err error, blobs *fakeBlobs, rows *fakeRows, stored int) {
	t.Helper()

	if !errors.Is(err, stack.ErrTooLarge) {
		t.Fatalf("batch past the total bound = %v, want ErrTooLarge", err)
	}
	msg, ok := stack.TooLargeMessage(err)
	if !ok || !strings.HasPrefix(msg, "The journal of this update has ") {
		t.Fatalf("answer = %q, %v; want the one-sentence total refusal", msg, ok)
	}
	if len(rows.refusals) != 1 || rows.refusals[0].Status != 413 {
		t.Fatalf("refusals = %+v, want one with status 413", rows.refusals)
	}
	if len(rows.rows) != stored || len(blobs.objects) != stored {
		t.Fatalf("refused batch wrote rows %d and blobs %d, want %d", len(rows.rows), len(blobs.objects), stored)
	}
}

// TestJournalBatchesRefusesPastTheTotalBound reads a journal whose stored rows
// hold more than the total bound, as after two appends that passed the check
// at the same time or after a restore. Batches refuses with ErrTooLarge before
// it reads a body.
func TestJournalBatchesRefusesPastTheTotalBound(t *testing.T) {
	t.Parallel()

	blobs, rows := newFakeBlobs(), newFakeRows()

	// A writer with a larger bound stores more than the small bound allows.
	large, err := stack.NewJournalEntries(blobs, rows, allowAll{}, 4*totalTestBound, stacktest.NewRefusals())
	if err != nil {
		t.Fatalf("new journal writer: %v", err)
	}
	stored := 0
	for seq := int64(1); stored <= stack.JournalTotalFactor*totalTestBound; seq++ {
		body := totalBatch(seq)
		if appendErr := large.Append(t.Context(), journalBatchFor(body), fence()); appendErr != nil {
			t.Fatalf("store batch %d: %v", seq, appendErr)
		}
		stored += len(body)
	}

	small, err := stack.NewJournalEntries(blobs, rows, allowAll{}, totalTestBound, stacktest.NewRefusals())
	if err != nil {
		t.Fatalf("new journal writer: %v", err)
	}

	got, err := small.Batches(t.Context(), journalNS, "stack-1", "upd-1")
	if !errors.Is(err, stack.ErrTooLarge) || got != nil {
		t.Fatalf("Batches = %d bodies, %v; want none and ErrTooLarge", len(got), err)
	}

	if _, err := large.Batches(t.Context(), journalNS, "stack-1", "upd-1"); err != nil {
		t.Fatalf("Batches within the bound: %v", err)
	}
}

// TestJournalBatchesRefusesAnOverflowingSize reads rows whose sizes, as from
// a corrupt or restored row, overflow an int64 sum. Batches refuses with
// ErrTooLarge and reads no body.
func TestJournalBatchesRefusesAnOverflowingSize(t *testing.T) {
	t.Parallel()

	rows := newFakeRows()
	var small, huge stack.JournalRow
	small.Size, huge.Size = 1, math.MaxInt64
	rows.rows = []stack.JournalRow{small, huge}

	w, err := stack.NewJournalEntries(newFakeBlobs(), rows, allowAll{}, totalTestBound, stacktest.NewRefusals())
	if err != nil {
		t.Fatalf("new journal writer: %v", err)
	}

	got, err := w.Batches(t.Context(), journalNS, "stack-1", "upd-1")
	if !errors.Is(err, stack.ErrTooLarge) || got != nil {
		t.Fatalf("Batches = %d bodies, %v; want none and ErrTooLarge", len(got), err)
	}
}

// TestJournalAppendCountsARetryOnce fills the journal close to the total bound
// and sends the last stored batch again. The retry adds no bytes, so it is
// accepted, while a new batch of the same size is refused.
func TestJournalAppendCountsARetryOnce(t *testing.T) {
	t.Parallel()

	blobs, rows := newFakeBlobs(), newFakeRows()
	w, err := stack.NewJournalEntries(blobs, rows, allowAll{}, totalTestBound, stacktest.NewRefusals())
	if err != nil {
		t.Fatalf("new journal writer: %v", err)
	}

	limit := int64(stack.JournalTotalFactor * totalTestBound)
	total, seq := int64(0), int64(1)
	for ; total+int64(len(totalBatch(seq))) <= limit; seq++ {
		if appendErr := w.Append(t.Context(), journalBatchFor(totalBatch(seq)), fence()); appendErr != nil {
			t.Fatalf("batch %d: %v", seq, appendErr)
		}
		total += int64(len(totalBatch(seq)))
	}

	if retryErr := w.Append(t.Context(), journalBatchFor(totalBatch(seq-1)), fence()); retryErr != nil {
		t.Fatalf("retry of stored batch %d near the bound: %v", seq-1, retryErr)
	}

	if newErr := w.Append(
		t.Context(),
		journalBatchFor(totalBatch(seq)),
		fence(),
	); !errors.Is(
		newErr,
		stack.ErrTooLarge,
	) {
		t.Fatalf("new batch %d past the bound = %v, want ErrTooLarge", seq, newErr)
	}
}
