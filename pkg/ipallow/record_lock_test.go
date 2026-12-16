package ipallow_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
)

func TestRecordLock(t *testing.T) {
	t.Parallel()
	f := namespace.Fence{Namespace: "alpha", FailoverVersion: 1}
	if err := ipallow.RecordLock(t.Context(), nil, f, false); err == nil {
		t.Fatal("nil appender accepted")
	}
	var missing audit.Entry
	off := ipallow.LockEntry(false, f.Namespace)
	on := ipallow.LockEntry(true, f.Namespace)
	if on.Differs(missing, false) || !off.Differs(missing, false) || off.Differs(off.Entry, true) ||
		on.Differs(on.Entry, true) ||
		!on.Differs(off.Entry, true) ||
		!off.Differs(on.Entry, true) {
		t.Fatal("incorrect lock transition")
	}
}
