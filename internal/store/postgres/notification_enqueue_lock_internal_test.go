package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
)

// enqueueLockCase is a scope in which a write changes the subscription while
// Enqueue runs.
type enqueueLockCase struct {
	name  string
	scope notify.Scope
	fence namespace.Fence
}

// TestEnqueueWaitsForAWriteOfItsSubscription holds the locks of a write that
// changes a subscription, and starts Enqueue with the version from before it.
// Enqueue waits for the write and is then notify.ErrConflict.
//
// Removal test: read the version with no FOR SHARE, and Enqueue ends with no wait.
func TestEnqueueWaitsForAWriteOfItsSubscription(t *testing.T) {
	t.Parallel()

	ns := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: time.UnixMilli(1).UTC(), Name: "enqueue-lock",
		PrimaryInstallation: "eu-west", FailoverVersion: 1,
		Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}

	tests := []enqueueLockCase{
		{"the scope @server", notify.ServerScope(), namespace.Fence{Namespace: "", FailoverVersion: 0}},
		{"a namespace", notify.NewNamespaceScope(ns.ID, ns.Name), ns.Fence()},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkEnqueueWaits(t, ns, tc)
		})
	}
}

func checkEnqueueWaits(t *testing.T, ns namespace.Namespace, tc enqueueLockCase) {
	t.Helper()

	ctx := t.Context()
	s := openKeepLockStore(t, testPostgresURL(t))

	if err := s.CreateNamespace(ctx, ns); err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	_, err := s.pool.Exec(ctx, `INSERT INTO notification_subscriptions `+subscriptionColumns+`
		VALUES ('sub-1', $1, 'snk-1', '[]', '[]', '[]', 0, 'active', '', 'prn-alice', 1)`, tc.scope.ID().String())
	if err != nil {
		t.Fatalf("plant the subscription: %v", err)
	}

	routed, err := s.Notifications().Subscriptions(ctx, tc.scope)
	if err != nil || len(routed) != 1 {
		t.Fatalf("Subscriptions = %v (%v), want one", routed, err)
	}

	write := beginWrite(ctx, t, s)
	execAll(ctx, t, write, `UPDATE notification_subscriptions SET version = version + 1 WHERE id = 'sub-1'`)

	done := make(chan error, 1)

	go func() { done <- s.Notifications().Enqueue(ctx, tc.fence, lateDelivery(tc.scope), routed) }()

	waitForEnqueueLock(ctx, t, s, done)

	if err := write.Commit(ctx); err != nil {
		t.Fatalf("commit the write: %v", err)
	}

	if err := <-done; !errors.Is(err, notify.ErrConflict) {
		t.Fatalf("Enqueue after the write: err = %v, want ErrConflict", err)
	}
}

// beginWrite starts a transaction that the test holds open. It ends with the
// test at the latest.
func beginWrite(ctx context.Context, t *testing.T, s *Store) pgx.Tx {
	t.Helper()

	write, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write: %v", err)
	}

	t.Cleanup(func() {
		endErr := write.Rollback(context.WithoutCancel(ctx))
		if endErr != nil && !errors.Is(endErr, pgx.ErrTxClosed) {
			t.Errorf("roll back the write: %v", endErr)
		}
	})

	return write
}

func lateDelivery(scope notify.Scope) []notify.Delivery {
	at := time.UnixMilli(1).UTC()

	return []notify.Delivery{{
		ID: "dlv-1", Notification: "ntf-1", Scope: scope, Subscription: "sub-1", Sink: "snk-1", Contact: "",
		Principal: "prn-alice", State: notify.DeliveryPending, Attempts: 0, CreatedAt: at, Redeliveries: 0,
		NextAt: at, LastError: "", DeliveredAt: time.Time{}, Owner: "", LeaseUntil: time.Time{}, Version: 0,
	}}
}

// waitForEnqueueLock waits until a session of the database of s waits for a
// lock. It fails when Enqueue ends first.
func waitForEnqueueLock(ctx context.Context, t *testing.T, s *Store, done <-chan error) {
	t.Helper()

	for {
		var waiters int64
		if err := s.pool.QueryRow(ctx, quotaSettleWaitersSQL).Scan(&waiters); err != nil {
			t.Fatalf("read the lock waiters: %v", err)
		}

		if waiters > 0 {
			return
		}

		select {
		case err := <-done:
			t.Fatalf("Enqueue ended before it waited for the write: %v", err)
		default:
		}
	}
}
