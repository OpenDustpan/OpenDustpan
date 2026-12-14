package notifydispatch_test

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/notify"
)

func TestDeliverDelivered(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.seed()
	rec := newRecorder()
	r.senders = webhookSenders(fakeSender{err: nil, rec: rec})
	r.runOnce()
	hist := r.history("sub-1")
	if len(hist) != 1 || hist[0].State != notify.DeliveryDone || hist[0].Attempts != 1 || hist[0].LastError != "" {
		t.Fatalf("History = %+v, want delivered with one attempt", hist)
	}
	if got := rec.all(); len(got) != 1 || got[0].Notification.ID != "ntf-1" {
		t.Fatalf("sender got %d, want one with ntf-1", len(got))
	}
}

func TestDeliverIsolationOfTwoSinks(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.addSink("snk-1")
	r.addSink("snk-2")
	r.putSub(r.sub("sub-1", "snk-1"))
	r.putSub(r.sub("sub-2", "snk-2"))
	r.append(r.note("ntf-1"))
	r.senders = webhookSenders(fakeSender{err: nil, rec: nil})
	r.runOnce()
	if h1, h2 := r.history("sub-1"), r.history("sub-2"); len(h1) != 1 || len(h2) != 1 {
		t.Fatalf("histories = %d %d, want one each", len(h1), len(h2))
	}
}

func TestDeliverTemporaryAndPermanent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		err   error
		state notify.DeliveryState
		class string
	}{
		{"temporary", temporaryFailure(errDown), notify.DeliveryPending, notify.ClassTemporary},
		{"permanent", notify.ErrPermanent, notify.DeliveryAbandoned, notify.ClassPermanent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.seed()
			r.senders = webhookSenders(fakeSender{err: tc.err, rec: nil})
			r.tryRun(r.dispatcher())
			hist := r.history("sub-1")
			if len(hist) != 1 || hist[0].State != tc.state || hist[0].LastError != tc.class {
				t.Fatalf("History = %+v, want %s %s", hist, tc.state, tc.class)
			}
		})
	}
}

func TestDeliverNoSender(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	// A chat sink with no chat sender.
	chat := r.sink("snk-1")
	chat.Kind = notify.SinkChat
	chat.Platform = "slack"
	chat.Target = "hooks.slack.com"
	chat.SecretRefs = []string{"itm-a"}
	r.putSink(chat, "https://hooks.slack.com/services/T/B/X")
	r.putSub(r.sub("sub-1", "snk-1"))
	r.append(r.note("ntf-1"))
	r.tryRun(r.dispatcher())
	hist := r.history("sub-1")
	if len(hist) != 1 || hist[0].State != notify.DeliveryAbandoned || hist[0].LastError != notify.ClassPermanent {
		t.Fatalf("History = %+v, want abandoned permanent for no sender", hist)
	}
}

func TestDeliverLateRecordConflict(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.enqueue(r.delivery("dlv-1", "sub-1", "snk-1"))
	first, err := r.st.Claim(t.Context(), r.fence, notify.ClaimRequest{
		Scope: r.scope, Owner: "o1", Now: r.now, Lease: time.Minute, Limit: 1,
	})
	if err != nil || len(first) != 1 {
		t.Fatalf("Claim = %v (%v)", first, err)
	}
	later := r.now.Add(time.Minute)
	second, err := r.st.Claim(t.Context(), r.fence, notify.ClaimRequest{
		Scope: r.scope, Owner: "o2", Now: later, Lease: time.Minute, Limit: 1,
	})
	if err != nil || len(second) != 1 {
		t.Fatalf("second Claim = %v (%v)", second, err)
	}
	attempt := notify.Attempt{
		ID: first[0].ID, Owner: first[0].Owner, Version: first[0].Version, Now: later,
		State: notify.DeliveryDone, Attempts: 1, NextAt: time.Time{}, LastError: "", DeliveredAt: later,
	}
	if err := r.st.Record(t.Context(), r.fence, attempt); !errors.Is(err, notify.ErrConflict) {
		t.Fatalf("late Record = %v, want ErrConflict", err)
	}
}

func TestDeliverSameKeyAfterRetry(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.addSink("snk-1")
	r.putSub(r.sub("sub-1", "snk-1"))
	r.append(r.note("ntf-9"))
	rec := newRecorder()
	// The first round fails with a temporary error.
	r.senders = webhookSenders(fakeSender{err: temporaryFailure(errDown), rec: rec})
	r.tryRun(r.dispatcher())
	// After the retry wait, the next round succeeds.
	r.now = r.now.Add(2 * time.Minute)
	r.senders = webhookSenders(fakeSender{err: nil, rec: rec})
	r.tryRun(r.dispatcher())
	got := rec.all()
	if len(got) != 2 {
		t.Fatalf("sends = %d, want two", len(got))
	}
	if got[0].Notification.ID != "ntf-9" || got[1].Notification.ID != "ntf-9" {
		t.Fatalf("notification IDs = %q %q, want ntf-9 twice", got[0].Notification.ID, got[1].Notification.ID)
	}
}

func TestDeliver15thAttempt(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.seed()
	r.senders = webhookSenders(fakeSender{err: temporaryFailure(errDown), rec: nil})
	for i := range 15 {
		r.tryRun(r.dispatcher())
		r.now = r.now.Add(notify.RetryWait(i+1) + time.Second)
	}
	hist := r.history("sub-1")
	if len(hist) != 1 || hist[0].State != notify.DeliveryAbandoned {
		t.Fatalf("History = %+v, want abandoned after 15 attempts", hist)
	}
}

func TestDeliverMissingSink(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	// The subscription and the sink of the delivery are not stored.
	r.enqueue(r.delivery("dlv-9", "sub-gone", "snk-missing"))
	r.append(r.note("ntf-1"))
	r.senders = webhookSenders(fakeSender{err: nil, rec: nil})
	r.tryRun(r.dispatcher())
	hist := r.history("sub-gone")
	if len(hist) != 1 || hist[0].State == notify.DeliveryPending || hist[0].State == notify.DeliveryDone {
		t.Fatalf("History = %+v, want a stopped delivery that was not sent", hist)
	}
}

func TestDeliverErrNoURL(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.seed()
	// An empty sealer opens nothing, so OpenDestination gives ErrNoURL.
	r.sealer = notify.SinkSealer{Namespaces: nil, Installation: nil}
	r.senders = webhookSenders(fakeSender{err: nil, rec: nil})
	r.tryRun(r.dispatcher())
	hist := r.history("sub-1")
	if len(hist) == 0 || hist[0].LastError != notify.ClassPermanent {
		t.Fatalf("History = %+v, want permanent for ErrNoURL", hist)
	}
}

func TestDeliverBeforeAttemptRefusal(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.seed()
	r.moveCursorPast()
	r.enqueue(r.delivery("dlv-1", "sub-1", "snk-1"))
	// The reader denies alice, so the delivery is skipped.
	r.reader = denyAll()
	r.senders = webhookSenders(fakeSender{err: nil, rec: nil})
	r.tryRun(r.dispatcher())
	hist := r.history("sub-1")
	if len(hist) != 1 || hist[0].State != notify.DeliverySkipped {
		t.Fatalf("History = %+v, want skipped", hist)
	}
}

func TestDeliverPortCannotDecide(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.seed()
	r.reader = failReader(errCannotDecide)
	r.senders = webhookSenders(fakeSender{err: nil, rec: nil})
	r.tryRun(r.dispatcher())
	// The route fails, so no delivery exists.
	if hist := r.history("sub-1"); len(hist) != 0 {
		t.Fatalf("History after route port error = %+v, want none", hist)
	}
}
