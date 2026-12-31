package notifystore_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/store/notifystore"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/notify"
)

// TestRedeliveryEntryValidatesTheResult proves that the entry is checked with
// the change that the store adds: an entry that the audit log does not
// accept gives an error and no entry.
func TestRedeliveryEntryValidatesTheResult(t *testing.T) {
	t.Parallel()

	var (
		e audit.Entry
		d notify.Delivery
	)

	d.Sink = "snk-1"

	got, err := notifystore.RedeliveryEntry(e, d)
	if !errors.Is(err, notify.ErrInvalid) || got.Changes != nil {
		t.Fatalf("RedeliveryEntry of an empty entry = %+v, %v; want nothing and ErrInvalid", got, err)
	}
}
