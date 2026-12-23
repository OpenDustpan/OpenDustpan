package postgres

import (
	"errors"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/gatestore"
	"opendustpan.org/opendustpan/pkg/gate"
)

// White-box: only a transaction that this test holds open makes the order of
// the two writes the same in every run.
//
// TestNamespaceLimitWaitsForAnInstallationLimit proves that the save of an
// access limit of a namespace waits for a save at the installation that runs,
// and then sees its limit. Without the common lock, the save would compare the
// limits before the other one commits, and store its own.
func TestNamespaceLimitWaitsForAnInstallationLimit(t *testing.T) {
	t.Parallel()

	const policy = `forbid (principal, action, resource) when { context.principal.kind == "service" };`

	s, ns := createLockSetup(t, "acme")
	written, held, wide := make(chan struct{}), make(chan struct{}), make(chan error, 1)

	// The cleanup of the store waits for each connection, so a failed test must
	// end the open transaction too.
	release := sync.OnceFunc(func() { close(held) })
	t.Cleanup(release)

	go func() {
		wide <- s.inServerAuditTx(t.Context(), func(tx serverAuditTx) error {
			row := gatestore.Row{Kind: gatestore.KindAccessLimit, ID: "wide", Version: 1, Body: "{}"}
			err := newGateTx(tx.q).Insert(t.Context(), gate.InstallationScope(), row, time.UnixMilli(1))

			close(written)
			<-held

			return err
		})
	}()

	<-written

	narrow := make(chan error, 1)

	go func() {
		limit := gate.AccessLimit{Scope: gate.NamespaceScope(ns.Name), ID: "narrow", Version: 0, Policy: policy}
		_, err := s.AccessLimits().PutChecked(
			t.Context(), limit, gate.CheckedWrite{Prev: 0, Others: nil}, ns.Fence(),
			createLockEntry(ns.Name, "namespace:manage-gates"),
		)
		narrow <- err
	}()

	assertCreateBlocked(t, narrow, "the save of a namespace limit")
	release()
	assertCreateDone(t, wide, "the save of the installation limit")

	if err := <-narrow; !errors.Is(err, gate.ErrConflict) {
		t.Fatalf("the save of the namespace limit = %v, want gate.ErrConflict", err)
	}
}
