package postgres

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/pgtest"
	"opendustpan.org/opendustpan/internal/store/notifystore"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
)

const (
	insertServerCounter = `INSERT INTO notification_sequences (scope, last_sequence) VALUES ('@server', 1)`
	insertAcmeCounter   = `INSERT INTO notification_sequences (scope, last_sequence) VALUES ('ns-acme', 1)`
	notificationColumns = `(scope, sequence, id, type, object, object_id, subject, agent, severity, summary, links,
		attributes, recipients, dedupe_key, at_ms)`
	subscriptionColumns = `(id, scope, sink_id, types, objects, tools, min_severity, state, reason, created_by, version)`
	deliveryColumns     = `(id, scope, notification_id, subscription_id, sink_id, contact, principal, state, attempts,
		created_at_ms, redeliveries, next_at_ms, last_error, delivered_at_ms, owner, lease_until_ms, version)`
)

// TestCheckStagedNotificationsRefusesBadRows gives the restore check rows that
// the store would not have written, as if the checks of the write had failed.
// Each case names the check that must stop it.
func TestCheckStagedNotificationsRefusesBadRows(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		seed bool
		stmt []string
		want string
	}{
		{
			"a notification above the counter of its scope", false,
			[]string{
				insertServerCounter,
				`INSERT INTO notifications ` + notificationColumns + `
					VALUES ('@server', 5, 'ntf-1', 'job.failed', 'o', '', '', '', 2, 'x', '[]', '{}', '[]', 'k', 1)`,
			},
			"above the last sequence",
		},
		{
			"a notification with no counter for its scope", false,
			[]string{`INSERT INTO notifications ` + notificationColumns + `
					VALUES ('@server', 1, 'ntf-1', 'job.failed', 'o', '', '', '', 2, 'x', '[]', '{}', '[]', 'k', 1)`},
			"above the last sequence",
		},
		{
			"a notification with a link that is not http", false,
			[]string{
				insertServerCounter,
				`INSERT INTO notifications ` + notificationColumns + `
					VALUES ('@server', 1, 'ntf-1', 'job.failed', 'o', '', '', '', 2, 'x',
					'[{"title":"x","url":"javascript:alert(1)","kind":"console"}]', '{}', '[]', 'k', 1)`,
			},
			"staged notification",
		},
		{
			"a notification whose scope is the name of a live namespace", true,
			[]string{
				`INSERT INTO notification_sequences (scope, last_sequence) VALUES ('acme', 1)`,
				`INSERT INTO notifications ` + notificationColumns + `
					VALUES ('acme', 1, 'ntf-1', 'job.failed', 'o', '', '', '', 2, 'x', '[]', '{}', '[]', 'k', 1)`,
			},
			"a scope that names no namespace of the backup",
		},
		{
			"a subscription whose scope is the name of a live namespace", true,
			[]string{`INSERT INTO notification_subscriptions ` + subscriptionColumns + `
					VALUES ('sub-1', 'acme', 'snk-aaaaaaaa', '[]', '[]', '[]', 0, 'active', '', 'prn-alice', 1)`},
			"a scope that names no namespace of the backup",
		},
		{
			"a cursor above the counter of its scope", false,
			[]string{
				insertServerCounter,
				`INSERT INTO notification_cursors (name, scope, sequence) VALUES ('dispatch', '@server', 2)`,
			},
			"a cursor above",
		},
		{
			"a cursor with no counter for its scope", false,
			[]string{`INSERT INTO notification_cursors (name, scope, sequence) VALUES ('dispatch', '@server', 1)`},
			"a cursor above",
		},
		{
			"a cursor of a scope that names no namespace", false,
			[]string{`INSERT INTO notification_cursors (name, scope, sequence) VALUES ('dispatch', 'gone', 0)`},
			"names no namespace",
		},
		{
			"a sink secret whose sink is in another scope", true,
			[]string{
				`INSERT INTO notification_sink_refs (scope, ref) VALUES ('@server', 'itm-zzzzzzzz')`,
				`INSERT INTO notification_sink_secrets (scope, ref, sink_id, position, ciphertext)
					VALUES ('@server', 'itm-zzzzzzzz', 'snk-aaaaaaaa', 0, '\x00'::bytea)`,
			},
			"a sink secret whose sink",
		},
		{
			"a subscription whose sink is missing", false,
			[]string{`INSERT INTO notification_subscriptions ` + subscriptionColumns + `
					VALUES ('sub-1', '@server', 'snk-none', '[]', '[]', '[]', 0, 'active', '', 'prn-alice', 1)`},
			"sink is missing",
		},
		{
			"a subscription whose sink is in another scope", true,
			[]string{`INSERT INTO notification_subscriptions ` + subscriptionColumns + `
					VALUES ('sub-1', '@server', 'snk-aaaaaaaa', '[]', '[]', '[]', 0, 'active', '', 'prn-alice', 1)`},
			"sink is missing or in another scope",
		},
		{
			"a delivery that holds the text of a network error", false,
			[]string{`INSERT INTO notification_deliveries ` + deliveryColumns + `
					VALUES ('dlv-1', '@server', 'ntf-1', '', '', 'a@example.com', 'alice', 'pending', 0, 1, 0, 1,
					'dial tcp 10.0.0.1: refused', 0, '', 0, 1)`},
			"staged delivery",
		},
		{
			"a delivery that names a sink of another scope", true,
			[]string{`INSERT INTO notification_deliveries ` + deliveryColumns + `
					VALUES ('dlv-1', '@server', 'ntf-1', '', 'snk-aaaaaaaa', 'a@example.com', 'alice', 'pending', 0, 1, 0, 1,
					'', 0, '', 0, 1)`},
			"names a sink of another scope",
		},
		{
			"a delivery that names a subscription of another scope", true,
			[]string{
				`INSERT INTO notification_subscriptions ` + subscriptionColumns + `
					VALUES ('sub-1', 'ns-acme', 'snk-aaaaaaaa', '[]', '[]', '[]', 0, 'active', '', 'prn-alice', 1)`,
				`INSERT INTO notification_deliveries ` + deliveryColumns + `
					VALUES ('dlv-1', '@server', 'ntf-1', 'sub-1', '', '', 'alice', 'pending', 0, 1, 0, 1, '', 0, '', 0, 1)`,
			},
			"names a subscription of another scope",
		},
		{
			"a delivery that names a notification of another scope", true,
			[]string{
				insertAcmeCounter,
				`INSERT INTO notifications ` + notificationColumns + `
					VALUES ('ns-acme', 1, 'ntf-1', 'job.failed', 'o', '', '', '', 2, 'x', '[]', '{}', '[]', 'k', 1)`,
				`INSERT INTO notification_deliveries ` + deliveryColumns + `
					VALUES ('dlv-1', '@server', 'ntf-1', '', '', 'a@example.com', 'alice', 'pending', 0, 1, 0, 1, '', 0, '', 0, 1)`,
			},
			"names a notification of another scope",
		},
		{
			"a delivered delivery with no stop time", false,
			[]string{`INSERT INTO notification_deliveries ` + deliveryColumns + `
					VALUES ('dlv-1', '@server', 'ntf-1', '', '', 'a@example.com', 'alice', 'delivered', 1, 1, 0, 1, '', 0, '', 0, 1)`},
			"staged delivery",
		},
		{
			"a abandoned delivery with no stop time", false,
			[]string{`INSERT INTO notification_deliveries ` + deliveryColumns + `
					VALUES ('dlv-1', '@server', 'ntf-1', '', '', 'a@example.com', 'alice', 'abandoned', 1, 1, 0, 1, '', 0, '', 0, 1)`},
			"staged delivery",
		},
		{
			"a skipped delivery with no stop time", false,
			[]string{`INSERT INTO notification_deliveries ` + deliveryColumns + `
					VALUES ('dlv-1', '@server', 'ntf-1', '', '', 'a@example.com', 'alice', 'skipped', 1, 1, 0, 1, '', 0, '', 0, 1)`},
			"staged delivery",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := openForSavedViews(t)

			if tc.seed {
				seedSink(t, s)
			}

			for _, stmt := range tc.stmt {
				if _, err := s.pool.Exec(t.Context(), stmt); err != nil {
					t.Fatalf("plant the row: %v", err)
				}
			}

			err := checkStagedNotifications(t.Context(), s.pool, currentSchema(t, s))
			if !errors.Is(err, backup.ErrCorrupt) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("check = %v, want ErrCorrupt that holds %q", err, tc.want)
			}
		})
	}
}

// TestNotificationDeliveriesRefuseNegativeRedeliveries checks the constraint
// of the table, as if a write had skipped the check of the domain.
func TestNotificationDeliveriesRefuseNegativeRedeliveries(t *testing.T) {
	t.Parallel()

	s := openForSavedViews(t)

	_, err := s.pool.Exec(t.Context(), `INSERT INTO notification_deliveries `+deliveryColumns+`
		VALUES ('dlv-1', '@server', 'ntf-1', '', '', '', 'alice', 'pending', 0, 1, -1, 1, '', 0, '', 0, 1)`)
	if err == nil {
		t.Fatal("a delivery with a negative count of redeliveries was stored")
	}
}

// TestNotificationDeliveryRedeliverPredicates checks the predicates of the
// update of the adapter on their own, as if two redelivers had read the row at the same time.
func TestNotificationDeliveryRedeliverPredicates(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		state        string
		redeliveries int
		want         int64
	}{
		{"a pending delivery", "pending", 0, 0},
		{"a delivery at the limit", "done", notify.MaxAttempts, 0},
		{"a delivery one below the limit", "done", notify.MaxAttempts - 1, 1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := openForSavedViews(t)

			_, err := s.pool.Exec(t.Context(), `INSERT INTO notification_deliveries `+deliveryColumns+`
				VALUES ('dlv-1', '@server', 'ntf-1', '', '', '', 'alice', $1, 0, 1, $2, 1, '', 0, '', 0, 1)`,
				tc.state, tc.redeliveries)
			if err != nil {
				t.Fatalf("plant the delivery: %v", err)
			}

			// The helper of the adapter holds the limit argument, so a change of
			// that argument to MaxAttempts+1 fails the "at the limit" case.
			n, err := redeliverRow(t.Context(), s.queries, "dlv-1", notify.ServerScope())
			if err != nil {
				t.Fatalf("redeliver the delivery: %v", err)
			}

			if n != tc.want {
				t.Fatalf("rows of the redeliver = %d, want %d", n, tc.want)
			}
		})
	}
}

// TestCheckStagedNotificationsAcceptsGoodRows proves that the checks stop the
// rows above and nothing else: a database that the store wrote passes.
func TestCheckStagedNotificationsAcceptsGoodRows(t *testing.T) {
	t.Parallel()

	s := openForSavedViews(t)
	seedSink(t, s)

	for _, stmt := range []string{
		insertAcmeCounter,
		`INSERT INTO notifications ` + notificationColumns + `
			VALUES ('ns-acme', 1, 'ntf-1', 'job.failed', 'o', '', '', '', 2, 'x', '[]', '{}', '[]', 'k', 1)`,
		`INSERT INTO notification_cursors (name, scope, sequence) VALUES ('dispatch', 'ns-acme', 1)`,
		`INSERT INTO notification_subscriptions ` + subscriptionColumns + `
			VALUES ('sub-1', 'ns-acme', 'snk-aaaaaaaa', '[]', '[]', '[]', 0, 'active', '', 'prn-alice', 1)`,
		`INSERT INTO notification_deliveries ` + deliveryColumns + `
			VALUES ('dlv-1', 'ns-acme', 'ntf-1', 'sub-1', 'snk-aaaaaaaa', '', 'alice', 'pending', 0, 1, 0, 1, '', 0, '', 0, 1)`,
		`INSERT INTO notification_deliveries ` + deliveryColumns + `
			VALUES ('dlv-2', 'ns-acme', 'ntf-gone', 'sub-gone', 'snk-gone', '', 'alice', 'delivered', 1, 1, 0, 1, '', 1, '', 0, 2)`,
	} {
		if _, err := s.pool.Exec(t.Context(), stmt); err != nil {
			t.Fatalf("plant the row: %v", err)
		}
	}

	if err := checkStagedNotifications(t.Context(), s.pool, currentSchema(t, s)); err != nil {
		t.Fatalf("check = %v, want nil", err)
	}
}

// TestAppendNotificationsRefusesAnotherScope calls the function that a domain
// store runs in its own transaction with a notification of another scope than
// the one it appends to. It is ErrInvalid and stores nothing, so a domain
// write never puts a row into the outbox of another scope.
func TestAppendNotificationsRefusesAnotherScope(t *testing.T) {
	t.Parallel()

	s := openForSavedViews(t)
	seedSink(t, s)

	n := notify.Notification{
		ID: "ntf-1", Type: notify.JobFailed, Scope: notify.ServerScope(), Object: "o", ObjectID: "", Subject: "",
		Agent:    "",
		Severity: notify.SeverityWarning, Summary: "x", Links: nil, Attributes: nil, Recipients: nil,
		DedupeKey: "k", At: time.UnixMilli(1).UTC(), Sequence: 0,
	}

	err := s.inTx(t.Context(), func(q *db.Queries) error {
		return appendNotifications(t.Context(), q, notify.NewNamespaceScope("ns-acme", "acme"),
			[]notify.Notification{n})
	})

	if !errors.Is(err, notify.ErrInvalid) {
		t.Fatalf("append of a notification of another scope: err = %v, want ErrInvalid", err)
	}

	got, afterErr := s.Notifications().After(t.Context(), notify.ServerScope(), 0, 10)
	if afterErr != nil || len(got) != 0 {
		t.Fatalf("After = %v (%v), want none", got, afterErr)
	}

	got, afterErr = s.Notifications().After(t.Context(), notify.NewNamespaceScope("ns-acme", "acme"), 0, 10)
	if afterErr != nil || len(got) != 0 {
		t.Fatalf("After in acme = %v (%v), want none", got, afterErr)
	}
}

// TestAppendNotificationsKeysTheScopeByID proves that an append matches a
// scope by its ID: the display name is a label. A notification with the ID
// of the scope and another display name is stored under that ID, and a
// notification with the name of the scope and another ID is ErrInvalid and
// stores nothing. Make SameID compare the name and the first case fails;
// make it compare the name only and the second case fails.
func TestAppendNotificationsKeysTheScopeByID(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		scope   notify.Scope
		wantErr error
		want    int
	}{
		{"same ID, other name", notify.NewNamespaceScope("ns-acme", "renamed"), nil, 1},
		{"other ID, same name", notify.NewNamespaceScope("ns-other", "acme"), notify.ErrInvalid, 0},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := openForSavedViews(t)
			seedSink(t, s)

			n := notify.Notification{
				ID: "ntf-1", Type: notify.JobFailed, Scope: tc.scope, Object: "o", ObjectID: "", Subject: "",
				Agent:    "",
				Severity: notify.SeverityWarning, Summary: "x", Links: nil, Attributes: nil, Recipients: nil,
				DedupeKey: "k", At: time.UnixMilli(1).UTC(), Sequence: 0,
			}

			err := s.inTx(t.Context(), func(q *db.Queries) error {
				return appendNotifications(t.Context(), q, notify.NewNamespaceScope("ns-acme", "acme"),
					[]notify.Notification{n})
			})
			if !errors.Is(err, tc.wantErr) || (tc.wantErr == nil && err != nil) {
				t.Fatalf("append = %v, want %v", err, tc.wantErr)
			}

			var rows, other int

			scanErr := s.pool.QueryRow(
				t.Context(),
				`SELECT COUNT(*) FILTER (WHERE scope = 'ns-acme'),
				COUNT(*) FILTER (WHERE scope <> 'ns-acme') FROM notifications`,
			).Scan(&rows, &other)
			if scanErr != nil {
				t.Fatalf("count the notifications: %v", scanErr)
			}

			if rows != tc.want || other != 0 {
				t.Fatalf("notifications = %d in ns-acme, %d elsewhere, want %d and 0", rows, other, tc.want)
			}
		})
	}
}

// TestCheckRedeliverRefusesNoStopTime sends a stopped delivery with no stop
// time straight to the redeliver check, as if Delivery.Validate had passed it.
// Without the check, the wait starts at year 1 and a person sends the delivery
// again at once.
func TestCheckRedeliverRefusesNoStopTime(t *testing.T) {
	t.Parallel()

	for _, state := range []notify.DeliveryState{notify.DeliveryDone, notify.DeliveryAbandoned, notify.DeliverySkipped} {
		t.Run(string(state), func(t *testing.T) {
			t.Parallel()

			d := notify.Delivery{
				ID:           "dlv-1",
				Notification: "ntf-1",
				Scope:        notify.NewNamespaceScope("ns-acme", "acme"),
				Subscription: "sub-1",
				Sink:         "snk-1",
				Contact:      "",
				Principal:    "alice",
				State:        state,
				Attempts:     1,
				CreatedAt:    time.UnixMilli(1),
				Redeliveries: 0,
				NextAt:       time.Time{},
				LastError:    "",
				DeliveredAt:  time.Time{},
				Owner:        "",
				LeaseUntil:   time.Time{},
				Version:      1,
			}

			err := checkRedeliver(d, time.UnixMilli(1_700_000_000_000))
			if !errors.Is(err, notifystore.ErrCorrupt) {
				t.Fatalf("checkRedeliver = %v, want ErrCorrupt", err)
			}
		})
	}
}

// TestRecordNotificationAttemptNeedsStopTime calls the update on its own, as
// if the checks of Attempt.Validate had failed. A stopped state with
// delivered_at_ms 0 changes no row.
func TestRecordNotificationAttemptNeedsStopTime(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		state       string
		deliveredAt int64
		want        int64
	}{
		{"a delivered state with no time", "delivered", 0, 0},
		{"an abandoned state with no time", "abandoned", 0, 0},
		{"a skipped state with no time", "skipped", 0, 0},
		{"an abandoned state with a time", "abandoned", 5, 1},
		{"a pending state with no time", "pending", 0, 1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := openForSavedViews(t)

			_, err := s.pool.Exec(t.Context(), `INSERT INTO notification_deliveries `+deliveryColumns+`
				VALUES ('dlv-1', '@server', 'ntf-1', '', '', 'a@example.com', 'alice', 'pending', 0, 1, 0, 1, '', 0, 'o', 100, 1)`)
			if err != nil {
				t.Fatalf("plant the delivery: %v", err)
			}

			n, err := s.queries.RecordNotificationAttempt(t.Context(), db.RecordNotificationAttemptParams{
				State: tc.state, Attempts: 1, NextAtMs: 1, LastError: "", DeliveredAtMs: tc.deliveredAt,
				ID: "dlv-1", Scope: "@server", Owner: "o", Version: 1, NowMs: 50,
			})
			if err != nil {
				t.Fatalf("record the attempt: %v", err)
			}

			if n != tc.want {
				t.Fatalf("rows of the record = %d, want %d", n, tc.want)
			}
		})
	}
}

// TestNotificationFenceDenialEntry is the denial-entry test of the fence check
// of the store: a write of a row of the old namespace with the fence of the
// namespace made again under the same name is refused and writes one denial
// entry. Remove the ID comparison in checkFenceID, or the recordFenceDenial
// call in inScopedTx, and this test fails: "DeleteSink = <nil>, want not
// found" or "denial entries = 0, want 1".
func TestNotificationFenceDenialEntry(t *testing.T) {
	t.Parallel()

	s, openErr := Open(t.Context(), pgtest.MigratedURL(t, testPostgresURL(t)))
	if openErr != nil {
		t.Fatalf("open store: %v", openErr)
	}

	t.Cleanup(s.Close)

	old := pgDenialNamespace(namespace.NewID(), "acme")
	if err := s.CreateNamespace(t.Context(), old); err != nil {
		t.Fatalf("create the old namespace: %v", err)
	}

	fence := namespace.Fence{Namespace: old.Name, FailoverVersion: 1}
	e := pgDenialEntry(old.Name)
	sink := pgDenialSink(old)

	if err := s.Notifications().PutSink(t.Context(), sink, nil, fence, e); err != nil {
		t.Fatalf("PutSink: %v", err)
	}

	if err := s.PurgeNamespace(t.Context(), old.Name); err != nil {
		t.Fatalf("delete the old namespace: %v", err)
	}

	remade := pgDenialNamespace(namespace.NewID(), old.Name)
	if err := s.CreateNamespace(t.Context(), remade); err != nil {
		t.Fatalf("create the namespace again: %v", err)
	}

	newFence := namespace.Fence{Namespace: remade.Name, FailoverVersion: 1}

	if err := s.Notifications().DeleteSink(t.Context(), sink.ID, newFence, e); !errors.Is(err, notify.ErrNotFound) {
		t.Fatalf("DeleteSink = %v, want not found", err)
	}

	checkPGDenialEntry(t, s, old.Name, e)
}

// TestNotificationFenceDenialEntryOfAnotherName is the denial-entry test of a
// fence that names another live namespace: the write of a row of acme with the
// fence of the namespace other is refused and writes one denial entry, in the
// scope that the fence names. Make checkFenceID return the plain refusal for a
// fence of another ID and this test fails: "denial entries = 0, want 1".
func TestNotificationFenceDenialEntryOfAnotherName(t *testing.T) {
	t.Parallel()

	s, openErr := Open(t.Context(), pgtest.MigratedURL(t, testPostgresURL(t)))
	if openErr != nil {
		t.Fatalf("open store: %v", openErr)
	}

	t.Cleanup(s.Close)

	acme := pgDenialNamespace(namespace.NewID(), "acme")
	if err := s.CreateNamespace(t.Context(), acme); err != nil {
		t.Fatalf("create acme: %v", err)
	}

	other := pgDenialNamespace(namespace.NewID(), "other")
	if err := s.CreateNamespace(t.Context(), other); err != nil {
		t.Fatalf("create other: %v", err)
	}

	e := pgDenialEntry(acme.Name)
	sink := pgDenialSink(acme)

	if err := s.Notifications().PutSink(t.Context(), sink, nil, acme.Fence(), e); err != nil {
		t.Fatalf("PutSink: %v", err)
	}

	err := s.Notifications().DeleteSink(t.Context(), sink.ID, other.Fence(), e)
	if !errors.Is(err, notify.ErrNotFound) {
		t.Fatalf("DeleteSink = %v, want not found", err)
	}

	checkPGDenialEntry(t, s, other.Name, e)
}

// TestSinkRefFenceDenialEntry is the denial-entry test of the ref and secret
// writes of a sink: a put that names the old namespace ID with the fence of
// the namespace made again under the same name is refused before any ref or
// secret row is written, and writes one denial entry that names alice and the
// fence mismatch reason. Remove the ID
// comparison in checkFenceID, or the recordFenceDenial call in inScopedTx,
// and this test fails: "PutSink = <nil>, want ErrInvalid" or "denial entries
// = 0, want 1".
func TestSinkRefFenceDenialEntry(t *testing.T) {
	t.Parallel()

	s, openErr := Open(t.Context(), pgtest.MigratedURL(t, testPostgresURL(t)))
	if openErr != nil {
		t.Fatalf("open store: %v", openErr)
	}

	t.Cleanup(s.Close)

	old := pgDenialNamespace(namespace.NewID(), "acme")
	if err := s.CreateNamespace(t.Context(), old); err != nil {
		t.Fatalf("create the old namespace: %v", err)
	}

	e := pgDenialEntry(old.Name)
	sink := pgDenialSink(old)
	sink.Kind = notify.SinkChat
	sink.Platform = "slack"
	sink.Target = "hooks.slack.com"
	sink.SecretRefs = []string{"itm-snk-1-url"}
	secrets := []notify.SealedSecret{
		notify.StoredSecret(old.Name, sink.ID, sink.SecretRefs[0], []byte("a sealed URL")),
	}

	if err := s.Notifications().PutSink(t.Context(), sink, secrets, old.Fence(), e); err != nil {
		t.Fatalf("PutSink: %v", err)
	}

	if err := s.PurgeNamespace(t.Context(), old.Name); err != nil {
		t.Fatalf("delete the old namespace: %v", err)
	}

	remade := pgDenialNamespace(namespace.NewID(), old.Name)
	if err := s.CreateNamespace(t.Context(), remade); err != nil {
		t.Fatalf("create the namespace again: %v", err)
	}

	err := s.Notifications().PutSink(t.Context(), sink, secrets, remade.Fence(), e)
	if !errors.Is(err, notify.ErrInvalid) {
		t.Fatalf("PutSink = %v, want ErrInvalid", err)
	}

	checkPGDenialEntry(t, s, old.Name, e)
}

// TestNotificationFenceDenialEntryOfAServerWrite is the denial-entry test of
// a write with no audit entry of its own: an append to the outbox of the old
// namespace with the fence of the namespace made again under the same name is
// refused and writes one denial entry that names the server. Remove the
// fallback to the server in notifystore.FenceDenial, or the recordFenceDenial
// call in inScopedTx, and this test fails: "denial entries = 0, want 1".
func TestNotificationFenceDenialEntryOfAServerWrite(t *testing.T) {
	t.Parallel()

	s, openErr := Open(t.Context(), pgtest.MigratedURL(t, testPostgresURL(t)))
	if openErr != nil {
		t.Fatalf("open store: %v", openErr)
	}

	t.Cleanup(s.Close)

	remade := pgDenialNamespace(namespace.NewID(), "acme")
	if err := s.CreateNamespace(t.Context(), remade); err != nil {
		t.Fatalf("create the namespace: %v", err)
	}

	oldScope := notify.NewNamespaceScope(namespace.NewID(), remade.Name)
	n := notify.Notification{
		ID: "ntf-1", Type: notify.JobFailed, Scope: oldScope, Object: "o", ObjectID: "", Subject: "", Agent: "",
		Severity: notify.SeverityWarning, Summary: "x", Links: nil, Attributes: nil, Recipients: nil,
		DedupeKey: "k", At: time.UnixMilli(1).UTC(), Sequence: 0,
	}
	fence := namespace.Fence{Namespace: remade.Name, FailoverVersion: 1}

	appendErr := s.Notifications().Append(t.Context(), fence, []notify.Notification{n})
	if !errors.Is(appendErr, notify.ErrInvalid) {
		t.Fatalf("Append = %v, want ErrInvalid", appendErr)
	}

	listing, err := s.List(t.Context(), remade.Name, audit.Page{Size: 0, Before: 0})
	if err != nil {
		t.Fatalf("List: %v", err)
	}

	denials := 0

	for i := range listing.Entries {
		entry := &listing.Entries[i]
		if entry.Kind != audit.KindSecurity || entry.Outcome != audit.OutcomeDenied {
			continue
		}

		denials++

		if entry.Subject != history.ServerSubject || entry.Action != notify.ActionStoreWrite ||
			entry.Reason != notify.ReasonFenceMismatch {
			t.Fatalf("denial entry = %+v, want the server, the store write and the reason", entry)
		}
	}

	if denials != 1 {
		t.Fatalf("denial entries = %d, want 1", denials)
	}
}

// TestNotificationFenceDenialEntryOfAStaleName is the denial-entry test of a
// fence whose namespace has the ID of the scope, while the scope of the write
// carries another name: an append to the outbox of acme with a scope of the ID
// of acme and the name renamed is refused, stores nothing and writes one
// denial entry in acme that names the server. Remove the name check of
// checkFenceID, or make it return the plain refusal, and this test fails.
func TestNotificationFenceDenialEntryOfAStaleName(t *testing.T) {
	t.Parallel()

	s, openErr := Open(t.Context(), pgtest.MigratedURL(t, testPostgresURL(t)))
	if openErr != nil {
		t.Fatalf("open store: %v", openErr)
	}

	t.Cleanup(s.Close)

	acme := pgDenialNamespace(namespace.NewID(), "acme")
	if err := s.CreateNamespace(t.Context(), acme); err != nil {
		t.Fatalf("create the namespace: %v", err)
	}

	stale := notify.NewNamespaceScope(acme.ID, "renamed")
	n := notify.Notification{
		ID: "ntf-1", Type: notify.JobFailed, Scope: stale, Object: "o", ObjectID: "", Subject: "", Agent: "",
		Severity: notify.SeverityWarning, Summary: "x", Links: nil, Attributes: nil, Recipients: nil,
		DedupeKey: "k", At: time.UnixMilli(1).UTC(), Sequence: 0,
	}
	fence := namespace.Fence{Namespace: acme.Name, FailoverVersion: 1}

	appendErr := s.Notifications().Append(t.Context(), fence, []notify.Notification{n})
	if !errors.Is(appendErr, notify.ErrInvalid) {
		t.Fatalf("Append = %v, want ErrInvalid", appendErr)
	}

	var stored int
	if err := s.pool.QueryRow(t.Context(), `SELECT COUNT(*) FROM notifications`).Scan(&stored); err != nil {
		t.Fatalf("count the notifications: %v", err)
	}

	if stored != 0 {
		t.Fatalf("notifications = %d, want none", stored)
	}

	if denials := serverFenceDenials(t, s, acme.Name); denials != 1 {
		t.Fatalf("denial entries = %d, want 1", denials)
	}
}

// TestNotificationFenceDenialsAtTheSameTime refuses many writes of one namespace
// at the same time. Each refusal writes its denial entry. Remove the lock of the
// namespace row in recordFenceDenial, and two entries take one sequence: a
// refusal then has the error of its entry.
func TestNotificationFenceDenialsAtTheSameTime(t *testing.T) {
	t.Parallel()

	const writers = 8

	s := openKeepLockStore(t, testPostgresURL(t))

	acme := pgDenialNamespace(namespace.NewID(), "acme")
	if err := s.CreateNamespace(t.Context(), acme); err != nil {
		t.Fatalf("create the namespace: %v", err)
	}

	n := notify.Notification{
		ID: "ntf-1", Type: notify.JobFailed, Scope: notify.NewNamespaceScope(acme.ID, "renamed"), Object: "o",
		ObjectID: "", Subject: "", Agent: "", Severity: notify.SeverityWarning, Summary: "x", Links: nil,
		Attributes: nil, Recipients: nil, DedupeKey: "k", At: time.UnixMilli(1).UTC(), Sequence: 0,
	}
	fence := namespace.Fence{Namespace: acme.Name, FailoverVersion: 1}
	start := make(chan struct{})
	errs := make([]error, writers)

	var wg sync.WaitGroup

	for i := range writers {
		wg.Go(func() {
			<-start

			errs[i] = s.Notifications().Append(t.Context(), fence, []notify.Notification{n})
		})
	}

	close(start)
	wg.Wait()

	for _, err := range errs {
		if !errors.Is(err, notify.ErrInvalid) || strings.Contains(err.Error(), "write denial entry") {
			t.Fatalf("Append = %v, want ErrInvalid with its denial entry", err)
		}
	}

	if denials := serverFenceDenials(t, s, acme.Name); denials != writers {
		t.Fatalf("denial entries = %d, want %d", denials, writers)
	}
}

// serverFenceDenials returns the number of denial entries in scope, and fails
// the test for a denial entry that does not name the server, the store write
// and the reason of a fence mismatch.
func serverFenceDenials(t *testing.T, s *Store, scope namespace.Name) int {
	t.Helper()

	listing, err := s.List(t.Context(), scope, audit.Page{Size: 0, Before: 0})
	if err != nil {
		t.Fatalf("List: %v", err)
	}

	denials := 0

	for i := range listing.Entries {
		entry := &listing.Entries[i]
		if entry.Kind != audit.KindSecurity || entry.Outcome != audit.OutcomeDenied {
			continue
		}

		denials++

		if entry.Subject != history.ServerSubject || entry.Action != notify.ActionStoreWrite ||
			entry.Reason != notify.ReasonFenceMismatch {
			t.Fatalf("denial entry = %+v, want the server, the store write and the reason", entry)
		}
	}

	return denials
}

// pgDenialNamespace returns a namespace with every field set.
func pgDenialNamespace(id namespace.ID, name namespace.Name) namespace.Namespace {
	return namespace.Namespace{
		ID: id, CreatedAt: time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC), Name: name,
		PrimaryInstallation: "eu-west",
		FailoverVersion:     1, Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}
}

// pgDenialEntry returns a valid audit entry with every field set.
func pgDenialEntry(scope namespace.Name) audit.Entry {
	return audit.Entry{
		At: time.Date(2026, 11, 1, 12, 0, 1, 0, time.UTC), Namespace: scope, Subject: "alice",
		IDPSubject: "", TokenID: "",
		Action: "namespace:manage-notifications", Object: scope.String(), Version: "", ValuePath: "",
		ValueCount: nil, Changes: nil, SourceIP: "192.0.2.1", UserAgent: "test", Channel: audit.ChannelAPI,
		Kind: audit.KindChange, Outcome: audit.OutcomeSuccess, RequestID: "req-1", ObjectID: "", PrevHash: "",
		Hash: "", Sequence: 0, FenceVersion: 0, PrincipalKind: "", JobID: "", Reason: "", Origin: nil,
	}
}

// pgDenialSink returns a valid sink with every field set.
func pgDenialSink(ns namespace.Namespace) notify.Sink {
	return notify.Sink{
		ID: "snk-1", Scope: notify.NewNamespaceScope(ns.ID, ns.Name), Kind: notify.SinkEmail, Name: "Ops",
		Platform: "", Target: "ops@example.com", SecretRefs: nil, CreatedBy: "alice", Version: 0,
	}
}

// checkPGDenialEntry checks that the audit log of scope holds one denial
// entry of the attempted write.
func checkPGDenialEntry(t *testing.T, s *Store, scope namespace.Name, e audit.Entry) {
	t.Helper()

	listing, err := s.List(t.Context(), scope, audit.Page{Size: 0, Before: 0})
	if err != nil {
		t.Fatalf("List: %v", err)
	}

	denials := 0

	for i := range listing.Entries {
		entry := &listing.Entries[i]
		if entry.Kind == audit.KindSecurity && entry.Outcome == audit.OutcomeDenied {
			denials++

			if entry.Subject != "alice" || entry.Reason != notify.ReasonFenceMismatch ||
				entry.Action != e.Action || entry.Object != e.Object {
				t.Fatalf("denial entry = %+v, want alice, the reason and the attempted action", entry)
			}
		}
	}

	if denials != 1 {
		t.Fatalf("denial entries = %d, want 1", denials)
	}
}
