package connectiontest

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/forge"
)

// startKind is the kind of the operations that the cases start.
const startKind durable.Kind = "git-host-event.test"

// receiptStartCases returns the cases of the operation that a receipt starts:
// the receipt and the start commit together or not at all.
func receiptStartCases() []suiteCase {
	return []suiteCase{
		{"a receipt with an operation starts it once", testReceiptStart},
		{"a receipt with an audit entry starts its operation", testReceiptStartWithAudit},
		{"a duplicate starts no operation", testReceiptStartDuplicate},
		{"a receipt whose start key exists starts no second operation", testReceiptStartKeyExists},
		{"a receipt whose operation does not start stores nothing", testReceiptStartFails},
		{"a receipt whose audit append fails starts nothing", testReceiptStartAuditFails},
		{"a receipt at the bound starts nothing", testReceiptStartAtBound},
	}
}

// withStart returns the receipt of id with an operation of the start key key.
func withStart(id, key string) forge.EventReceipt {
	r := newReceipt(id, receiptTime())

	var start durable.StartRequest

	start.Key, start.Kind, start.Input = key, startKind, []byte(`{"n":1}`)
	r.Start = &start

	return r
}

// operations returns the operations of the cases, oldest first.
func operations(t *testing.T, h Harness) []durable.Operation {
	t.Helper()

	ops, err := h.Operations.List(t.Context(), durable.Filter{Kind: startKind, States: nil, Limit: 0})
	if err != nil {
		t.Fatalf("list the operations: %v", err)
	}

	return ops
}

func wantOperations(t *testing.T, h Harness, want int) {
	t.Helper()

	if got := len(operations(t, h)); got != want {
		t.Fatalf("%d operations, want %d", got, want)
	}
}

func testReceiptStart(t *testing.T, h Harness) {
	t.Helper()

	if !record(t, h, withStart("d1", "k1")) {
		t.Fatal("receipt = false, want true")
	}

	ops := operations(t, h)
	if len(ops) != 1 || ops[0].Key != "k1" || string(ops[0].Input) != `{"n":1}` ||
		ops[0].State != durable.StatePending {
		t.Fatalf("operations = %+v, want one pending operation of the receipt", ops)
	}
}

func testReceiptStartWithAudit(t *testing.T, h Harness) {
	t.Helper()

	r := withStart("d1", "k1")
	e := entry(audit.ServerScope, actionEventAccepted)
	r.Audit = &e

	if !record(t, h, r) {
		t.Fatal("receipt = false, want true")
	}

	wantOperations(t, h, 1)

	if n := count(t, h, audit.ServerScope); n != 1 {
		t.Fatalf("%d entries, want 1", n)
	}
}

func testReceiptStartDuplicate(t *testing.T, h Harness) {
	t.Helper()

	if !record(t, h, newReceipt("d1", receiptTime())) {
		t.Fatal("first receipt = false, want true")
	}

	if record(t, h, withStart("d1", "k1")) {
		t.Fatal("same delivery ID = true, want false")
	}

	wantOperations(t, h, 0)
}

func testReceiptStartKeyExists(t *testing.T, h Harness) {
	t.Helper()

	for _, id := range []string{"d1", "d2"} {
		if !record(t, h, withStart(id, "k1")) {
			t.Fatalf("receipt %s = false, want true", id)
		}
	}

	wantOperations(t, h, 1)
}

func testReceiptStartFails(t *testing.T, h Harness) {
	t.Helper()

	if !record(t, h, withStart("d1", "k1")) {
		t.Fatal("first receipt = false, want true")
	}

	other := withStart("d2", "k1")
	other.Start.Kind = "git-host-event.other"

	if _, err := h.Store.RecordEventReceipt(t.Context(), other); !errors.Is(err, durable.ErrKeyConflict) {
		t.Fatalf("receipt with the key of another kind = %v, want ErrKeyConflict", err)
	}

	bad := withStart("d2", "")

	if _, err := h.Store.RecordEventReceipt(t.Context(), bad); !errors.Is(err, forge.ErrInvalid) {
		t.Fatalf("receipt with a start request that is not valid = %v, want ErrInvalid", err)
	}

	// The refusals stored nothing, so the keys of the receipt are free.
	if !record(t, h, newReceipt("d2", receiptTime())) {
		t.Fatal("receipt after the refusals = false, want true: the receipt and its operation commit together")
	}
}

func testReceiptStartAuditFails(t *testing.T, h Harness) {
	t.Helper()

	if h.BreakAuditAppends == nil {
		t.Skip("the harness cannot make an audit append fail")
	}

	r := withStart("d1", "k1")
	e := entry(audit.ServerScope, actionEventAccepted)
	r.Audit = &e

	h.BreakAuditAppends(t)

	if _, err := h.Store.RecordEventReceipt(t.Context(), r); err == nil {
		t.Fatal("receipt whose audit append fails = nil, want an error")
	}

	wantOperations(t, h, 0)
}

func testReceiptStartAtBound(t *testing.T, h Harness) {
	t.Helper()

	if h.SeedReceipts == nil {
		t.Skip("the harness has no SeedReceipts, so the bound cannot be reached")
	}

	h.SeedReceipts(t, receiptBound, receiptTime())

	if _, err := h.Store.RecordEventReceipt(t.Context(), withStart("over", "k1")); !errors.Is(
		err, forge.ErrReceiptsFull,
	) {
		t.Fatalf("receipt at the bound = %v, want ErrReceiptsFull", err)
	}

	wantOperations(t, h, 0)
}
