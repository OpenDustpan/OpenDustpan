package notifydispatch_test

import (
	"context"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/notify"
)

func failingSenders() map[notify.SinkKind]notify.Sender {
	return webhookSenders(fakeSender{err: temporaryFailure(errDown), rec: nil})
}

func TestSuspend24HoursOfFailures(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.seed()
	r.senders = failingSenders()
	for range 5 {
		r.tryRun(r.dispatcher())
		r.now = r.now.Add(6 * time.Hour)
	}
	subs := r.subscriptions()
	if len(subs) != 1 || subs[0].State != notify.SubscriptionStateSuspended {
		t.Fatalf("Subscriptions = %+v, want suspended", subs)
	}
	// The dispatcher writes the suspend as another subject than the creator, and
	// the subscription keeps its creator.
	if subs[0].CreatedBy != aliceID {
		t.Fatalf(
			"CreatedBy after the suspend = %q, want %q, the creator of the subscription",
			subs[0].CreatedBy,
			aliceID,
		)
	}
	found := false
	for _, nn := range r.outbox() {
		if nn.Type == notify.SubscriptionSuspended {
			found = true
		}
	}
	if !found {
		t.Fatal("outbox has no suspend notice")
	}
}

func TestSuspendSuccessResets(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.seed()
	// Fail once, then succeed.
	r.senders = failingSenders()
	r.tryRun(r.dispatcher())
	n2 := r.note("ntf-2")
	n2.At = testNow().Add(time.Hour)
	r.append(n2)
	r.now = testNow().Add(2 * time.Hour)
	r.senders = webhookSenders(fakeSender{err: nil, rec: nil})
	r.tryRun(r.dispatcher())
	subs := r.subscriptions()
	if len(subs) != 1 || subs[0].State != notify.SubscriptionStateActive {
		t.Fatalf("Subscriptions = %+v, want active after success", subs)
	}
}

func TestSuspendCreatorWhoLostAccess(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.seed()
	r.moveCursorPast()
	r.enqueue(r.delivery("dlv-1", "sub-1", "snk-1"))
	r.reader = denyAll()
	r.senders = webhookSenders(fakeSender{err: nil, rec: nil})
	r.tryRun(r.dispatcher())
	subs := r.subscriptions()
	if len(subs) != 1 || subs[0].State != notify.SubscriptionStateSuspended {
		t.Fatalf("Subscriptions = %+v, want suspended for lost access", subs)
	}
}

// partReader refuses the notifications whose ID is in refuse, and the
// notifications about the subscriptions of a scope when manages is false.
type partReader struct {
	refuse  map[string]bool
	manages bool
}

func (p partReader) CanRead(_ context.Context, _ string, n notify.Notification) (bool, error) {
	return !p.refuse[n.ID], nil
}

func (p partReader) ScopeRefusal(context.Context, string, notify.Scope) (string, error) {
	if p.manages {
		return "", nil
	}

	return notify.ReasonCreatorAccess, nil
}

// TestOneRefusedNotificationSkipsOnlyItsDelivery proves that a notification
// that the creator cannot read skips its delivery alone: the subscription stays
// active and sends the next one, and no suspend notice goes out.
func TestOneRefusedNotificationSkipsOnlyItsDelivery(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.seed()
	r.moveCursorPast()

	hidden := r.delivery("dlv-1", "sub-1", "snk-1")
	r.enqueue(hidden)
	// The round routes this one itself.
	r.append(r.note("ntf-2"))

	rec := newRecorder()
	r.reader = partReader{refuse: map[string]bool{hidden.Notification: true}, manages: true}
	r.senders = webhookSenders(fakeSender{err: nil, rec: rec})
	r.runOnce()

	states := map[string]notify.DeliveryState{}
	for _, d := range r.history("sub-1") {
		states[d.Notification] = d.State
	}

	if states[hidden.Notification] != notify.DeliverySkipped || states["ntf-2"] != notify.DeliveryDone {
		t.Fatalf("delivery states = %v, want %s skipped and ntf-2 delivered", states, hidden.Notification)
	}

	if got := rec.all(); len(got) != 1 {
		t.Fatalf("sent messages = %d, want 1", len(got))
	}

	if subs := r.subscriptions(); len(subs) != 1 || subs[0].State != notify.SubscriptionStateActive {
		t.Fatalf("Subscriptions = %+v, want active", subs)
	}

	for _, n := range r.outbox() {
		if n.Type == notify.SubscriptionSuspended {
			t.Fatalf("outbox has the suspend notice %+v, want none", n)
		}
	}
}

// TestSuspendCreatorWhoCannotManage proves that a creator who can read the
// notification and can no longer manage the notifications of the scope
// suspends the subscription, and that nothing is sent.
func TestSuspendCreatorWhoCannotManage(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.seed()
	r.moveCursorPast()
	r.enqueue(r.delivery("dlv-1", "sub-1", "snk-1"))

	rec := newRecorder()
	r.reader = partReader{refuse: nil, manages: false}
	r.senders = webhookSenders(fakeSender{err: nil, rec: rec})
	r.runOnce()

	if got := rec.all(); len(got) != 0 {
		t.Fatalf("sent messages = %d, want none", len(got))
	}

	subs := r.subscriptions()
	if len(subs) != 1 || subs[0].State != notify.SubscriptionStateSuspended ||
		subs[0].Reason != notify.ReasonCreatorAccess {
		t.Fatalf("Subscriptions = %+v, want suspended because the creator lost access", subs)
	}

	if hist := r.history("sub-1"); len(hist) != 1 || hist[0].State != notify.DeliverySkipped {
		t.Fatalf("History = %+v, want skipped", hist)
	}
}

// undecidedManager reads each notification, but it cannot decide whether a
// principal can manage the notifications of a scope.
type undecidedManager struct{}

func (undecidedManager) ScopeRefusal(context.Context, string, notify.Scope) (string, error) {
	return "", errCannotDecide
}

func (undecidedManager) CanRead(_ context.Context, _ string, _ notify.Notification) (bool, error) {
	return true, nil
}

// TestUndecidedCreatorSendsNothingAndKeepsTheSubscription proves that a failure
// of the access check sends nothing, keeps the delivery pending for a later
// attempt, and does not suspend the subscription.
func TestUndecidedCreatorSendsNothingAndKeepsTheSubscription(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.seed()
	r.moveCursorPast()
	r.enqueue(r.delivery("dlv-1", "sub-1", "snk-1"))

	rec := newRecorder()
	r.reader = undecidedManager{}
	r.senders = webhookSenders(fakeSender{err: nil, rec: rec})
	r.runOnce()

	if got := rec.all(); len(got) != 0 {
		t.Fatalf("sent messages = %d, want none", len(got))
	}

	if hist := r.history("sub-1"); len(hist) != 1 || hist[0].State != notify.DeliveryPending {
		t.Fatalf("History = %+v, want pending", hist)
	}

	if subs := r.subscriptions(); len(subs) != 1 || subs[0].State != notify.SubscriptionStateActive {
		t.Fatalf("Subscriptions = %+v, want active", subs)
	}
}

// TestSkippedDeliveryIsNoFailure proves that an old skipped delivery does not
// start the 24 hours of failures: one later failure keeps the subscription
// active.
func TestSkippedDeliveryIsNoFailure(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.seed()
	r.moveCursorPast()

	hidden := r.delivery("dlv-1", "sub-1", "snk-1")
	r.enqueue(hidden)

	r.reader = partReader{refuse: map[string]bool{hidden.Notification: true}, manages: true}
	r.senders = failingSenders()
	r.runOnce()

	r.now = r.now.Add(notify.SuspendAfter + time.Hour)
	r.append(r.note("ntf-2"))
	r.runOnce()

	hist := r.history("sub-1")
	if len(hist) != 2 || hist[0].LastError != notify.ClassTemporary || hist[1].State != notify.DeliverySkipped {
		t.Fatalf("History = %+v, want a failed delivery after a skipped one", hist)
	}

	if subs := r.subscriptions(); len(subs) != 1 || subs[0].State != notify.SubscriptionStateActive {
		t.Fatalf("Subscriptions = %+v, want active after one failure", subs)
	}
}

// TestUndecidedNotificationIsTriedAgain proves that a delivery stays pending
// when the reader cannot decide about the notification itself: a failure of the
// access check loses no message.
func TestUndecidedNotificationIsTriedAgain(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.seed()
	r.moveCursorPast()
	r.enqueue(r.delivery("dlv-1", "sub-1", "snk-1"))

	r.reader = undecidedNotification{}
	r.senders = webhookSenders(fakeSender{err: nil, rec: nil})
	r.runOnce()

	if hist := r.history("sub-1"); len(hist) != 1 || hist[0].State != notify.DeliveryPending {
		t.Fatalf("History = %+v, want pending", hist)
	}
}

// undecidedNotification allows the notifications about the subscriptions of a
// scope, and it cannot decide about any other one.
type undecidedNotification struct{}

func (undecidedNotification) ScopeRefusal(context.Context, string, notify.Scope) (string, error) {
	return "", nil
}

func (undecidedNotification) CanRead(_ context.Context, _ string, _ notify.Notification) (bool, error) {
	return false, errCannotDecide
}

// TestSuspendKeepsTheFirstReason proves that a delivery of a subscription that
// is suspended already is skipped, and that the subscription keeps its reason
// when the creator also lost access.
func TestSuspendKeepsTheFirstReason(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.seed()
	r.moveCursorPast()
	r.enqueue(r.delivery("dlv-1", "sub-1", "snk-1"))

	sub := r.subscriptions()[0]
	sub.State, sub.Reason = notify.SubscriptionStateSuspended, notify.ReasonSinkChanged

	if err := r.st.PutSubscription(t.Context(), sub, r.fence, r.entry()); err != nil {
		t.Fatalf("PutSubscription: %v", err)
	}

	r.reader = denyAll()
	r.runOnce()

	if subs := r.subscriptions(); len(subs) != 1 || subs[0].Reason != notify.ReasonSinkChanged {
		t.Fatalf("Subscriptions = %+v, want the reason %q", subs, notify.ReasonSinkChanged)
	}

	if hist := r.history("sub-1"); len(hist) != 1 || hist[0].State != notify.DeliverySkipped {
		t.Fatalf("History = %+v, want skipped", hist)
	}
}

// TestSuspendCreatorAtTheRoute proves that a creator who lost access suspends the
// subscription when it has no pending delivery, that the administrators get one
// notice, and that the subscription of another creator still gets its delivery.
func TestSuspendCreatorAtTheRoute(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.seed()

	other := r.sub("sub-2", "snk-1")
	other.CreatedBy = "prn-carolcarolcarolcarol01"
	r.putSub(other)

	r.reader = testReader{allow: map[string]bool{other.CreatedBy: true}, err: nil}
	r.senders = webhookSenders(fakeSender{err: nil, rec: nil})
	r.runOnce()

	for _, sub := range r.subscriptions() {
		want := notify.SubscriptionStateActive
		if sub.ID == "sub-1" {
			want = notify.SubscriptionStateSuspended
		}

		if sub.State != want {
			t.Errorf("state of %s = %s, want %s", sub.ID, sub.State, want)
		}
	}

	if hist := r.history("sub-1"); len(hist) != 0 {
		t.Errorf("History of sub-1 = %+v, want none", hist)
	}

	if hist := r.history("sub-2"); len(hist) != 1 || hist[0].State != notify.DeliveryDone {
		t.Errorf("History of sub-2 = %+v, want one delivered", hist)
	}

	notices := 0

	for _, n := range r.outbox() {
		if n.Type == notify.SubscriptionSuspended {
			notices++
		}
	}

	if notices != 1 {
		t.Errorf("suspend notices = %d, want 1", notices)
	}
}

// TestSuspendNamesTheAllowlist proves that a refusal of an IP allowlist before an
// attempt shows as the reason of the subscription and in the notice, and not as
// lost access.
func TestSuspendNamesTheAllowlist(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.seed()
	r.moveCursorPast()
	r.enqueue(r.delivery("dlv-1", "sub-1", "snk-1"))
	r.reader = addressReader{}
	r.runOnce()

	subs := r.subscriptions()
	if len(subs) != 1 || subs[0].State != notify.SubscriptionStateSuspended ||
		subs[0].Reason != notify.ReasonCreatorAddress {
		t.Fatalf("Subscriptions = %+v, want suspended with the reason %q", subs, notify.ReasonCreatorAddress)
	}

	for _, n := range r.outbox() {
		if n.Type == notify.SubscriptionSuspended && n.Attributes["reason"] == "ip-allowlist" {
			return
		}
	}

	t.Fatalf("outbox = %+v, want a suspend notice that names the allowlist", r.outbox())
}

// TestAllowlistDoesNotSuspendAtTheRoute proves that an IP allowlist suspends no
// subscription when a notification arrives, and that the subscription sends
// again when the list is gone.
func TestAllowlistDoesNotSuspendAtTheRoute(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.seed()
	r.senders = webhookSenders(fakeSender{err: nil, rec: nil})
	r.reader = addressReader{}
	r.runOnce()

	if hist := r.history("sub-1"); len(hist) != 0 {
		t.Fatalf("History = %+v, want none behind the list", hist)
	}

	r.reader = allowAlice()
	r.append(r.note("ntf-2"))
	r.runOnce()

	if subs := r.subscriptions(); len(subs) != 1 || subs[0].State != notify.SubscriptionStateActive {
		t.Fatalf("Subscriptions = %+v, want active", subs)
	}

	if hist := r.history("sub-1"); len(hist) != 1 || hist[0].State != notify.DeliveryDone {
		t.Fatalf("History = %+v, want one delivered after the list is gone", hist)
	}
}

// TestSuspendAtTheRouteHappensOnce proves that a suspended subscription is not
// suspended again: its notice arrives as a new notification in the next round.
func TestSuspendAtTheRouteHappensOnce(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.seed()
	r.reader = denyAll()
	r.runOnce()

	version := r.subscriptions()[0].Version

	for range 3 {
		r.runOnce()
	}

	if sub := r.subscriptions()[0]; sub.State != notify.SubscriptionStateSuspended || sub.Version != version {
		t.Fatalf("Subscription = %+v, want suspended at version %d", sub, version)
	}

	notices := 0

	for _, n := range r.outbox() {
		if n.Type == notify.SubscriptionSuspended {
			notices++
		}
	}

	if notices != 1 {
		t.Fatalf("suspend notices = %d, want 1", notices)
	}
}

// TestUndecidedCreatorStopsNoOtherSubscription proves that a creator whose access
// nobody can decide does not stop the notifications that the subscription does
// not select.
func TestUndecidedCreatorStopsNoOtherSubscription(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.seed()

	other := r.sub("sub-2", "snk-1")
	other.CreatedBy, other.Filter.Types = undecidedID, []string{"freeze.*"}
	r.putSub(other)

	r.senders = webhookSenders(fakeSender{err: nil, rec: nil})
	r.reader = oneUndecidedReader{}
	r.runOnce()

	if hist := r.history("sub-1"); len(hist) != 1 || hist[0].State != notify.DeliveryDone {
		t.Fatalf("History of sub-1 = %+v, want one delivered", hist)
	}

	for _, sub := range r.subscriptions() {
		if sub.State != notify.SubscriptionStateActive {
			t.Fatalf("Subscription = %+v, want active", sub)
		}
	}
}

// undecidedID is the principal that oneUndecidedReader cannot decide about.
const undecidedID = "prn-daviddaviddaviddavid1"

// oneUndecidedReader allows each principal, except that it cannot decide about
// undecidedID.
type oneUndecidedReader struct{}

func (oneUndecidedReader) CanRead(_ context.Context, id string, _ notify.Notification) (bool, error) {
	if id == undecidedID {
		return false, errCannotDecide
	}

	return true, nil
}

func (oneUndecidedReader) ScopeRefusal(_ context.Context, id string, _ notify.Scope) (string, error) {
	if id == undecidedID {
		return "", errCannotDecide
	}

	return "", nil
}

// addressReader answers as the reader does for a scope whose IP allowlist
// refuses the server.
type addressReader struct{}

func (addressReader) CanRead(context.Context, string, notify.Notification) (bool, error) {
	return false, nil
}

func (addressReader) ScopeRefusal(context.Context, string, notify.Scope) (string, error) {
	return notify.ReasonCreatorAddress, nil
}

func TestSuspendRepeatAfterStop(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	sub := r.sub("sub-1", "snk-1")
	sub.Version = 1
	notice := notify.SubscriptionFailingNotice(sub, 2, r.entry())
	r.append(notice)
	// The same dedupe key again: the outbox keeps one.
	r.append(notice)
	count := 0
	for _, nn := range r.outbox() {
		if nn.DedupeKey == notice.DedupeKey {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("notices with dedupe %q = %d, want one", notice.DedupeKey, count)
	}
}
