package storetest

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/notifydispatch"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/notify/notifytest"
)

// dispatchStore is the notification store that the dispatcher uses.
type dispatchStore interface {
	notify.Outbox
	notify.Subscriptions
	notify.Deliveries
	notify.Fetcher
	notify.FilterObjects
}

// waitingCase drives the notifications of one namespace of one store with the
// real dispatcher and a sender that keeps the messages.
type waitingCase struct {
	store dispatchStore
	names RestoreStore
	scope notify.Scope
	sent  *sentMessages
}

type sentMessages struct {
	mu  sync.Mutex
	ids []string
}

func (*sentMessages) Kind() notify.SinkKind { return notify.SinkWebhook }

func (s *sentMessages) Send(_ context.Context, m notify.Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.ids = append(s.ids, m.Notification.ID)

	return nil
}

// testRestoreEndsWaitingNotifications proves that no notification of a backup
// goes out after a restore, and that a notification that the server makes after
// the swap goes out.
func testRestoreEndsWaitingNotifications(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	forEachRestoreKind(t, func(t *testing.T, kind RestoreKind) {
		t.Helper()

		s := newStore(t)
		c := newWaitingCase(t, s)
		c.wait(t)

		restoreKind(t, swapStores{src: s, dst: s}, kind, func() {
			c.checkSent(t, "before the restore", "ntf-queued", "ntf-unrouted")
			c.note(t, "ntf-later")
			c.checkSent(t, "before the restore", "ntf-later")
		})

		// No dispatcher ran yet, as in maintenance mode.
		c.note(t, "ntf-new")
		c.checkSent(t, "after the restore", "ntf-new")
	})
}

// testRestoreCountsWaitingNotifications proves the two counts of a swap, also
// for a namespace that the dispatcher never read.
func testRestoreCountsWaitingNotifications(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	for _, tc := range []struct {
		name string
		fill func(t *testing.T, c waitingCase)
		want backup.EndedNotifications
	}{
		{
			name: "one of each", want: backup.EndedNotifications{WaitingDeliveries: 1, UnroutedNotifications: 1},
			fill: func(t *testing.T, c waitingCase) {
				t.Helper()
				c.wait(t)
			},
		},
		{
			name: "claimed and failed", want: backup.EndedNotifications{WaitingDeliveries: 2, UnroutedNotifications: 2},
			fill: func(t *testing.T, c waitingCase) {
				t.Helper()
				c.start(t)
			},
		},
		{
			name: "no cursor", want: backup.EndedNotifications{WaitingDeliveries: 0, UnroutedNotifications: 2},
			fill: func(t *testing.T, c waitingCase) {
				t.Helper()
				c.note(t, "ntf-one")
				c.note(t, "ntf-two")
			},
		},
		{
			name: "all sent", want: backup.EndedNotifications{WaitingDeliveries: 0, UnroutedNotifications: 0},
			fill: func(t *testing.T, c waitingCase) {
				t.Helper()
				c.wait(t)
				c.checkSent(t, "before the backup", "ntf-queued", "ntf-unrouted")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := newStore(t)
			tc.fill(t, newWaitingCase(t, s))

			ps := portableRestoreStores(t, s, s)
			sink, sum, files := exportPortable(t, ps.src)

			_, err := ps.dst.StagePortable(t.Context(), sink.read, backup.WantOf(sum), files, StageAs(t, ps.dst))
			mustDo(t, "stage the backup", err)

			keeper, ok := s.(backup.AccessKeepingApplier)
			if !ok {
				skipPartialStore(t, s)
				t.Fatal("the store cannot keep the access tables in a restore")
			}

			got, err := keeper.ApplyStagingKeepingAccess(t.Context())
			mustDo(t, "apply the backup", err)

			if got.Notifications != tc.want {
				t.Errorf("ended notifications = %+v, want %+v", got.Notifications, tc.want)
			}
		})
	}
}

// Fence implements notifydispatch.Fencer with the stored namespace.
func (c waitingCase) Fence(ctx context.Context, scope notify.Scope) (namespace.Fence, error) {
	ns, err := c.names.GetNamespace(ctx, scope.Name())

	return ns.Fence(), err
}

// testRestoreEndsStartedDeliveries proves that a restore also ends a delivery
// that a server had claimed at the time of the backup, and one whose attempt
// failed and that waits for a later one. A person can send each one again.
func testRestoreEndsStartedDeliveries(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	forEachRestoreKind(t, func(t *testing.T, kind RestoreKind) {
		t.Helper()

		s := newStore(t)
		c := newWaitingCase(t, s)
		c.start(t)
		restoreKind(t, swapStores{src: s, dst: s}, kind, func() {})

		got := c.history(t)
		if len(got) != 2 {
			t.Fatalf("the history holds %d deliveries, want 2", len(got))
		}

		for i := range got {
			d := &got[i]
			if d.State != notify.DeliverySkipped || d.Owner != "" || !d.LeaseUntil.IsZero() || d.DeliveredAt.IsZero() {
				t.Errorf("delivery after the restore = %+v, want it skipped at a time, with no claim", *d)
			}

			at := d.DeliveredAt.Add(notify.RetryWait(1))
			_, _, err := c.store.Redeliver(t.Context(), d.ID, at, c.scopeFence(t), c.entry("notification:redeliver"))
			mustDo(t, "send the delivery "+d.ID+" again", err)
		}
	})
}

// start leaves one delivery with a live claim, and one whose first attempt
// failed and whose next attempt is later.
func (c waitingCase) start(t *testing.T) {
	t.Helper()

	c.putSink(t, 0, "hook.example.com")
	c.putSubscription(t, c.subscription())

	for _, id := range []string{"claimed", "failed"} {
		c.note(t, "ntf-"+id)
		c.enqueue(t, "dlv-"+id, "ntf-"+id)
	}

	claimed, err := c.store.Claim(t.Context(), c.scopeFence(t), notify.ClaimRequest{
		Scope: c.scope, Owner: "server-1", Now: now(), Lease: time.Hour, Limit: 2,
	})
	mustDo(t, "claim the deliveries", err)

	i := slices.IndexFunc(claimed, func(d notify.Delivery) bool { return d.ID == "dlv-failed" })
	if len(claimed) != 2 || i < 0 {
		t.Fatalf("claimed deliveries = %+v, want both", claimed)
	}

	mustDo(t, "record the failed attempt", c.store.Record(t.Context(), c.scopeFence(t), notify.Attempt{
		ID: "dlv-failed", Owner: "server-1", Version: claimed[i].Version, Now: now(), State: notify.DeliveryPending,
		Attempts: 1, NextAt: now().Add(notify.RetryWait(1)), LastError: notify.ClassTemporary,
		DeliveredAt: time.Time{},
	}))

	before := c.history(t)
	for i := range before {
		d := &before[i]
		if d.State != notify.DeliveryPending || (d.ID == "dlv-claimed") != (d.Owner != "") ||
			(d.ID == "dlv-failed") != (d.Attempts == 1) {
			t.Fatalf("delivery before the backup = %+v, want one with a claim and one with a failed attempt", *d)
		}
	}
}

// history returns the deliveries of the subscription of the case.
func (c waitingCase) history(t *testing.T) []notify.Delivery {
	t.Helper()

	got, err := c.store.History(t.Context(), c.scope, "sub-wait", nil, 10)
	mustDo(t, "read the history", err)

	return got
}

// enqueue stores the delivery id of the notification, as the dispatcher does.
func (c waitingCase) enqueue(t *testing.T, id, notification string) {
	t.Helper()

	routed, err := c.store.Subscriptions(t.Context(), c.scope)
	mustDo(t, "read the subscriptions", err)

	mustDo(t, "enqueue the delivery "+id, c.store.Enqueue(t.Context(), c.scopeFence(t), []notify.Delivery{{
		ID: id, Notification: notification, Scope: c.scope, Subscription: "sub-wait", Sink: "snk-wait",
		Contact: "", Principal: "prn-alice", State: notify.DeliveryPending, Attempts: 0, CreatedAt: now(),
		Redeliveries: 0, NextAt: now(), LastError: "", DeliveredAt: time.Time{}, Owner: "", LeaseUntil: time.Time{},
		Version: 0,
	}}, routed))
}

// wait leaves one delivery that waits, and one notification that the
// dispatcher has not read.
func (c waitingCase) wait(t *testing.T) {
	t.Helper()

	c.putSink(t, 0, "hook.example.com")
	c.putSubscription(t, c.subscription())
	c.note(t, "ntf-queued")

	c.enqueue(t, "dlv-wait", "ntf-queued")

	read, err := c.store.After(t.Context(), c.scope, 0, 1)
	mustDo(t, "read the outbox", err)

	if len(read) != 1 {
		t.Fatalf("the outbox holds %d notifications, want 1", len(read))
	}

	mustDo(t, "move the cursor", c.store.MoveCursor(t.Context(), c.scopeFence(t), notify.CursorMove{
		Name: notifydispatch.CursorName, Scope: c.scope, From: 0, To: read[0].Sequence,
	}))
	c.note(t, "ntf-unrouted")
}

// checkSent runs the dispatcher and checks the IDs of the notifications that it
// sent, in any order.
func (c waitingCase) checkSent(t *testing.T, when string, want ...string) {
	t.Helper()

	got := c.dispatch(t)
	slices.Sort(got)

	if !slices.Equal(got, want) {
		t.Errorf("%s, sent %q, want %q", when, got, want)
	}
}

// readAll lets each principal read each notification.
type readAll struct{}

func (readAll) CanRead(context.Context, string, notify.Notification) (bool, error) { return true, nil }

// ScopeRefusal implements notify.Reader: each creator can manage each scope.
func (readAll) ScopeRefusal(context.Context, string, notify.Scope) (string, error) { return "", nil }

func newWaitingCase(t *testing.T, s RestoreStore) waitingCase {
	t.Helper()

	keeper, ok := s.(interface{ NotificationSinks() notify.SinkStore })
	if !ok {
		skipPartialStore(t, s)
		t.Fatal("the store has no notification port")
	}

	store, ok := keeper.NotificationSinks().(dispatchStore)
	if !ok {
		t.Fatal("the notification store has not each port of the dispatcher")
	}

	ns := newNamespace(t, s, "acme")

	return waitingCase{
		store: store, names: s, scope: notify.NewNamespaceScope(ns.ID, ns.Name),
		sent: &sentMessages{mu: sync.Mutex{}, ids: nil},
	}
}

func (c waitingCase) scopeFence(t *testing.T) namespace.Fence {
	t.Helper()

	f, err := c.Fence(t.Context(), c.scope)
	mustDo(t, "read the fence", err)

	return f
}

func (c waitingCase) entry(action string) audit.Entry {
	return audit.Entry{
		At: now(), Namespace: c.scope.Name(), Subject: "alice", IDPSubject: "", TokenID: "", Action: action,
		Object: c.scope.String(), Version: "", ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: "192.0.2.1",
		UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange, Outcome: audit.OutcomeSuccess, RequestID: "",
		ObjectID: "", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0, PrincipalKind: "", JobID: "", Reason: "",
		Origin: nil,
	}
}

// putSink stores the webhook sink of the case for host.
func (c waitingCase) putSink(t *testing.T, version int64, host string) {
	t.Helper()

	sink := notify.Sink{
		ID: "snk-wait", Scope: c.scope, Kind: notify.SinkWebhook, Name: "Hook", Platform: "", Target: host,
		SecretRefs: []string{"itm-" + host + "-a", "itm-" + host + "-b"}, CreatedBy: "alice", Version: version,
	}

	sealed, err := notifytest.Sealer().Seal(t.Context(), sink, []notify.SinkSecret{
		{Ref: sink.SecretRefs[0], Value: []byte("https://" + host + "/in")},
		{Ref: sink.SecretRefs[1], Value: []byte("key")},
	})
	mustDo(t, "seal the sink", err)
	mustDo(t, "put the sink", c.store.PutSink(t.Context(), sink, sealed, c.scopeFence(t), c.entry("sink:create")))
}

func (c waitingCase) subscription() notify.Subscription {
	return notify.Subscription{
		ID: "sub-wait", Scope: c.scope, Sink: "snk-wait",
		Filter: notify.Filter{Types: nil, Objects: nil, Tools: nil, MinSeverity: 0},
		State:  notify.SubscriptionStateActive, Reason: "", CreatedBy: "prn-alice", Version: 0,
	}
}

func (c waitingCase) putSubscription(t *testing.T, sub notify.Subscription) {
	t.Helper()
	mustDo(t, "put the subscription",
		c.store.PutSubscription(t.Context(), sub, c.scopeFence(t), c.entry("subscription:create")))
}

// note appends the notification id to the outbox.
func (c waitingCase) note(t *testing.T, id string) {
	t.Helper()

	n := notify.Notification{
		ID: id, Type: notify.JobFailed, Scope: c.scope, Object: "opentofu:acme/net", ObjectID: "u-1",
		Subject: "alice", Agent: "", Severity: notify.SeverityWarning, Summary: "fail", Links: nil,
		Attributes: nil, Recipients: nil, DedupeKey: id, At: now(), Sequence: 0,
	}
	mustDo(t, "append the notification", c.store.Append(t.Context(), c.scopeFence(t), []notify.Notification{n.Fit()}))
}

// dispatch runs one round of the dispatcher, a long time after the backup, and
// returns what it sent.
func (c waitingCase) dispatch(t *testing.T) []string {
	t.Helper()

	d, err := notifydispatch.New(notifydispatch.Config{
		Outbox: c.store, Subscriptions: c.store, Deliveries: c.store, Fetcher: c.store, Reader: readAll{},
		Objects: c.store, Fencer: c, Sealer: notifytest.Sealer(),
		Senders: map[notify.SinkKind]notify.Sender{notify.SinkWebhook: c.sent}, Ports: egress.Ports{},
		Actor: "@server", Now: func() time.Time { return now().Add(time.Hour) }, Logger: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("make the dispatcher: %v", err)
	}

	mustDo(t, "run the dispatcher", d.RunOnce(t.Context()))

	out := c.sent.ids
	c.sent.ids = nil

	return out
}
