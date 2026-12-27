package notifydispatch_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
)

func TestRouteMatch(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.addSink("snk-1")
	r.putSub(r.sub("sub-1", "snk-1"))
	r.putSub(r.sub("sub-2", "snk-1"))
	r.append(r.note("ntf-1"))
	r.runOnce()
	if hist := r.history("sub-1"); len(hist) != 1 {
		t.Fatalf("History sub-1 = %v, want one", hist)
	}
	if hist := r.history("sub-2"); len(hist) != 1 {
		t.Fatalf("History sub-2 = %v, want one", hist)
	}
}

func TestRouteNoMatch(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.addSink("snk-1")
	sub := r.sub("sub-1", "snk-1")
	sub.Filter.Types = []string{"freeze.*"}
	r.putSub(sub)
	r.append(r.note("ntf-1"))
	r.runOnce()
	if hist := r.history("sub-1"); len(hist) != 0 {
		t.Fatalf("History = %v, want none", hist)
	}
	if r.cursor() == 0 {
		t.Fatal("Cursor = 0, want moved")
	}
}

func TestRouteSuspendedSubscription(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.addSink("snk-1")
	sub := r.sub("sub-1", "snk-1")
	sub.State = notify.SubscriptionStateSuspended
	r.putSub(sub)
	r.append(r.note("ntf-1"))
	r.runOnce()
	if hist := r.history("sub-1"); len(hist) != 0 {
		t.Fatalf("History = %v, want none for suspended", hist)
	}
}

func TestRoutePortError(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.seed()
	r.reader = failReader(errCannotDecide)
	r.tryRun(r.dispatcher())
	if cur := r.cursor(); cur != 0 {
		t.Fatalf("Cursor = %d, want 0 after port error", cur)
	}
	if subs := r.subscriptions(); len(subs) != 1 || subs[0].State != notify.SubscriptionStateActive {
		t.Fatalf("Subscriptions = %+v, want active after port error", subs)
	}
}

func TestRouteTwoInstances(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.seed()
	r.tryRun(r.dispatcher())
	r.tryRun(r.dispatcher())
	if hist := r.history("sub-1"); len(hist) != 1 {
		t.Fatalf("History = %d, want one after two instances", len(hist))
	}
}

func TestRouteErrNotHome(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.seed()
	r.fencer = testFencer{fence: r.fence, err: namespace.ErrNotHome}
	r.runOnce()
	if hist := r.history("sub-1"); len(hist) != 0 {
		t.Fatalf("History = %v, want none for ErrNotHome", hist)
	}
}

func TestRouteErrFenced(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.append(r.note("ntf-1"))
	r.fencer = testFencer{fence: r.fence, err: namespace.ErrFenced}
	if err := r.dispatcher().RunOnce(t.Context()); !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("RunOnce with ErrFenced = %v, want ErrFenced", err)
	}
}

func TestRouteServerScope(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.useServer()
	r.seed()
	r.runOnce()
	if hist := r.history("sub-1"); len(hist) != 1 {
		t.Fatalf("History server = %d, want one", len(hist))
	}
}

func TestRouteRemovalAlert(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.addSink("snk-1")
	r.putSub(r.sub("sub-1", "snk-1"))
	n := r.note(ident.NewID(notify.IDPrefix))
	n.Type = notify.MembershipMassRemoval
	n.Object = "notifications:shop"
	n.ObjectID = "sub-1"
	n.Subject = "@server"
	n.Summary = "removal"
	n.DedupeKey = "removal-1"
	r.append(n)
	r.runOnce()
	if hist := r.history("sub-1"); len(hist) != 1 {
		t.Fatalf("History = %d, want one for removal alert", len(hist))
	}
}

func TestTokenWarningNeverReachesSink(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	r.useServer()
	r.addSink("snk-1")
	r.putSub(r.sub("sub-1", "snk-1"))
	rec := newRecorder()
	r.senders = webhookSenders(fakeSender{err: nil, rec: rec})
	n := r.note("ntf-1")
	n.Type = notify.TokenExpiryWarning
	n.Recipients = []notify.Recipient{{Principal: aliceID, Group: "", Admins: false}}
	n.Attributes = map[string]string{"token.name": "private-canary"}
	r.append(n)
	r.runOnce()
	if len(r.history("sub-1")) != 0 || len(rec.all()) != 0 || r.cursor() != 1 {
		t.Fatal("unexpected fanout or stalled cursor")
	}

	// A restored delivery bypasses routing. No reader may receive its metadata.
	r.reader = failReader(errCheckWarning)
	r.enqueue(r.delivery("dlv-1", "sub-1", "snk-1"))
	r.runOnce()
	hist := r.history("sub-1")
	if len(hist) != 1 || hist[0].State != notify.DeliverySkipped || hist[0].Attempts != 1 ||
		hist[0].LastError != "" || len(rec.all()) != 0 {
		t.Fatal("unexpected read or send on retry")
	}
}

var errCheckWarning = errors.New("private-canary")
