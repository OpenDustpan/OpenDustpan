package notifydispatch_test

import (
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
