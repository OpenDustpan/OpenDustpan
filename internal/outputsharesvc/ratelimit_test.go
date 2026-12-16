package outputsharesvc_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/outputsharesvc"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/outputshare"
)

func TestCheckerDeniedReadFlood(t *testing.T) {
	t.Parallel()
	f := newJobReadFixture(t)
	f.rules.missing = true
	_, err := f.checker.CheckRead(t.Context(), f.request)
	wantDenial(t, err, outputshare.CheckRule, identity.ErrDenied)
	for range 100 {
		if _, err := f.checker.CheckRead(t.Context(), f.request); !errors.Is(err, outputsharesvc.ErrJobReadLimited) {
			t.Fatalf("denied job read over the limit = %v", err)
		}
	}
	if len(f.audit.entries) != 1 {
		t.Fatalf("wrote %d denials, want one", len(f.audit.entries))
	}
	f.rules.missing = false
	if _, err := f.checker.CheckRead(t.Context(), f.request); err != nil {
		t.Fatalf("read after grant = %v", err)
	}
}
