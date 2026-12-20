package dustpan

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/stack"
)

// journalRowsStore is an update store that also holds the journal rows. The
// test calls none of its methods.
type journalRowsStore struct {
	stack.UpdateStore
	stack.JournalStore
}

// TestJournalWriterReturnsConstructorError gives journalWriter a store with
// the journal rows but no blob store, so that stack.NewJournalEntries
// refuses its arguments. journalWriter must return that error and no writer.
func TestJournalWriterReturnsConstructorError(t *testing.T) {
	t.Parallel()

	cfg := defaultSettings()
	cfg.updateStore = journalRowsStore{UpdateStore: nil, JournalStore: nil}

	journal, err := journalWriter(cfg)
	if !errors.Is(err, stack.ErrMissingDependency) {
		t.Fatalf("journalWriter error = %v, want ErrMissingDependency", err)
	}

	if !strings.Contains(err.Error(), "journal writer") {
		t.Fatalf("journalWriter error = %q, want it to name the journal writer", err)
	}

	if journal != nil {
		t.Fatalf("journalWriter returned a writer with the error: %+v", journal)
	}
}
