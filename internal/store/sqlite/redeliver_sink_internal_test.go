package sqlite

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
)

// redeliverSinkCase is a stored state of the sink of a stopped delivery.
type redeliverSinkCase struct {
	name    string
	contact string
	stmt    string
	fails   bool
}

// TestRedeliverWithoutAUsableSink sends a delivery again whose sink is gone, fails its
// checks, or does not apply. The delivery is pending again and no sink comes back. A
// sink that cannot be read refuses the redelivery and changes nothing.
func TestRedeliverWithoutAUsableSink(t *testing.T) {
	t.Parallel()

	cases := []redeliverSinkCase{
		{"the sink is gone", "", `DELETE FROM notification_sinks`, false},
		{"the sink fails its checks", "", `UPDATE notification_sinks SET kind = 'pager'`, false},
		{
			"the delivery goes to a contact",
			"al@example.com",
			`UPDATE notification_deliveries SET subscription_id = ''`,
			false,
		},
		{"the sink cannot be read", "", `ALTER TABLE notification_sinks RENAME COLUMN target TO other`, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkRedeliverSink(t, tc)
		})
	}
}

func checkRedeliverSink(t *testing.T, tc redeliverSinkCase) {
	t.Helper()

	s := openInternalTemplated(t)
	seedSink(t, s)

	for _, stmt := range []string{
		`INSERT INTO notification_subscriptions ` + subscriptionColumns + `
			VALUES ('sub-1', 'ns-acme', 'snk-aaaaaaaa', '[]', '[]', '[]', 0, 'active', '', 'prn-alice', 1)`,
		`INSERT INTO notification_deliveries ` + deliveryColumns + `
			VALUES ('dlv-1', 'ns-acme', 'ntf-1', 'sub-1', 'snk-aaaaaaaa', '` + tc.contact + `', 'prn-alice', 'abandoned',
			1, 1, 0, 1, 'permanent', 1, '', 0, 1)`,
		tc.stmt,
	} {
		if _, err := s.conn.ExecContext(t.Context(), stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}

	entry := sinkEntry()
	entry.Action = "delivery:redeliver"

	d, sink, err := s.Notifications().Redeliver(t.Context(), "dlv-1", time.UnixMilli(1).Add(time.Hour).UTC(),
		namespace.Fence{Namespace: "acme", FailoverVersion: 1}, entry)

	var none notify.Sink
	if !reflect.DeepEqual(sink, none) {
		t.Errorf("Redeliver returned the sink %+v, want none", sink)
	}

	if (err != nil) != tc.fails || errors.Is(err, notify.ErrPermanent) {
		t.Fatalf("Redeliver: err = %v, want an error: %v", err, tc.fails)
	}

	if !tc.fails && (d.ID != "dlv-1" || d.State != notify.DeliveryPending) {
		t.Errorf("Redeliver returned %+v, want dlv-1 pending", d)
	}

	want := map[bool]string{true: "abandoned", false: "pending"}[tc.fails]
	if row, getErr := s.queries.GetNotificationDelivery(t.Context(), "dlv-1"); getErr != nil || row.State != want {
		t.Errorf("stored state = %q (%v), want %q", row.State, getErr, want)
	}
}
