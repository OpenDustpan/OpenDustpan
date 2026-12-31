package gatestore_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/store/gatestore"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// TestIssueRefusesAZeroPass sends a zero pass with the fence and the entry of
// its empty namespace, so that no other check refuses it.
func TestIssueRefusesAZeroPass(t *testing.T) {
	t.Parallel()

	var (
		pass  gate.BreakGlassPass
		fence namespace.Fence
		entry audit.Entry
	)

	err := gatestore.New(nil).IssueBreakGlassPass(t.Context(), pass, fence, entry)
	if !errors.Is(err, gate.ErrInvalid) {
		t.Errorf("IssueBreakGlassPass(zero pass) = %v, want ErrInvalid before a transaction", err)
	}
}
