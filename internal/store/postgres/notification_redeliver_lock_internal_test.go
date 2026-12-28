package postgres

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
)

// TestRedeliverWaitsForAWriteOfItsSink holds the locks of a write that changes the
// place of a sink: the write stopped the subscription and found no pending delivery to
// skip. Redeliver waits for it and is then notify.ErrConflict. With no wait, the
// answer names the old host, and the message can go to the new one.
//
// Removal test: do not lock the subscription, and Redeliver ends with no wait.
func TestRedeliverWaitsForAWriteOfItsSink(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	s := openForSavedViews(t)
	seedSink(t, s)

	for _, stmt := range []string{
		`INSERT INTO notification_subscriptions ` + subscriptionColumns + `
			VALUES ('sub-1', 'ns-acme', 'snk-aaaaaaaa', '[]', '[]', '[]', 0, 'active', '', 'prn-alice', 1)`,
		`INSERT INTO notification_deliveries ` + deliveryColumns + `
			VALUES ('dlv-1', 'ns-acme', 'ntf-1', 'sub-1', 'snk-aaaaaaaa', '', 'prn-alice', 'abandoned',
			1, 1, 0, 1, 'permanent', 1, '', 0, 1)`,
	} {
		if _, err := s.pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("plant the rows: %v", err)
		}
	}

	write := beginWrite(ctx, t, s)
	execAll(ctx, t, write,
		`UPDATE notification_sinks SET target = 'mm.example.com' WHERE id = 'snk-aaaaaaaa'`,
		`UPDATE notification_subscriptions SET state = 'suspended', version = version + 1 WHERE id = 'sub-1'`,
		`UPDATE notification_deliveries SET state = 'skipped' WHERE sink_id = 'snk-aaaaaaaa' AND state = 'pending'`)

	entry := sinkEntry()
	entry.Action = "delivery:redeliver"

	done := make(chan error, 1)

	go func() {
		_, _, err := s.Notifications().Redeliver(ctx, "dlv-1", time.UnixMilli(1).Add(time.Hour).UTC(),
			namespace.Fence{Namespace: "acme", FailoverVersion: 1}, entry)
		done <- err
	}()

	waitForEnqueueLock(ctx, t, s, done)

	if err := write.Commit(ctx); err != nil {
		t.Fatalf("commit the write: %v", err)
	}

	if err := <-done; !errors.Is(err, notify.ErrConflict) {
		t.Fatalf("Redeliver after the write: err = %v, want ErrConflict", err)
	}
}
