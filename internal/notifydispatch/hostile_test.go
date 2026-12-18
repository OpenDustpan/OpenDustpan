package notifydispatch_test

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/notify/sinks"
)

func TestHostileAddressCheckAlone(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	err := sinks.CheckAddress(r.sink("snk-1"), "https://127.0.0.1/hook", egress.Ports{})
	if !errors.Is(err, egress.ErrRefused) {
		t.Fatalf("CheckAddress loopback = %v, want ErrRefused", err)
	}
}

func TestHostileDialGuardAlone(t *testing.T) {
	t.Parallel()
	if err := egress.CheckAddr(netip.MustParseAddr("10.0.0.5")); !errors.Is(err, egress.ErrRefused) {
		t.Fatalf("CheckAddr private = %v, want ErrRefused", err)
	}
}

func TestHostileSecretNeverStored(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.seed()
	r.senders = webhookSenders(fakeSender{err: temporaryFailure(errLeaky), rec: nil})
	r.tryRun(r.dispatcher())
	hist := r.history("sub-1")
	if len(hist) != 1 {
		t.Fatalf("History = %v, want one", hist)
	}
	for _, secret := range []string{"https://hooks.example.com/hook", "token-secret"} {
		if strings.Contains(hist[0].LastError, secret) {
			t.Fatalf("LastError holds %q", secret)
		}
	}
	if hist[0].LastError != notify.ClassTemporary {
		t.Fatalf("LastError = %q, want temporary", hist[0].LastError)
	}
}

func TestHostileCreatorAccess(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.seed()
	r.moveCursorPast()
	r.enqueue(r.delivery("dlv-1", "sub-1", "snk-1"))
	rec := newRecorder()
	r.reader = denyAll()
	r.senders = webhookSenders(fakeSender{err: nil, rec: rec})
	r.tryRun(r.dispatcher())
	if got := rec.all(); len(got) != 0 {
		t.Fatalf("sender got %d, want none for lost access", len(got))
	}
	hist := r.history("sub-1")
	if len(hist) != 1 || hist[0].State != notify.DeliverySkipped {
		t.Fatalf("History = %+v, want skipped", hist)
	}
}

func TestHostileCursorOnPortError(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.seed()
	r.reader = failReader(errCannotDecide)
	r.tryRun(r.dispatcher())
	if cur := r.cursor(); cur != 0 {
		t.Fatalf("Cursor = %d, want 0 after port error", cur)
	}
}

func TestHostileReceiverNeverAnswers(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.seed()
	r.senders = webhookSenders(fakeSender{err: errors.Join(context.DeadlineExceeded, notify.ErrTemporary), rec: nil})
	r.tryRun(r.dispatcher())
	hist := r.history("sub-1")
	if len(hist) != 1 || hist[0].State != notify.DeliveryPending || hist[0].Attempts != 1 {
		t.Fatalf("History = %+v, want pending with one attempt after timeout", hist)
	}
}

func TestHostileDenialEntry(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	// Each refused row writes one denial entry, and the entry holds no secret and no address.
	var entries []audit.Entry
	write := func(_ context.Context, e audit.Entry) error {
		entries = append(entries, e)

		return nil
	}
	sub := r.sub("sub-1", "snk-1")
	sub.Scope = notify.NewNamespaceScope("ns-other", "other")
	subs := []notify.Subscription{sub}
	if _, err := notify.Route(t.Context(), r.note("ntf-1"), subs, noUnits{allowAlice()}, write); err != nil {
		t.Fatalf("Route = %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("denial entries = %d, want one", len(entries))
	}
	e := entries[0]
	if e.Reason == "" || e.Kind != audit.KindSecurity || e.Outcome != audit.OutcomeDenied {
		t.Fatalf("denial entry = %+v, want denied security entry", e)
	}
	for _, secret := range []string{"https://", "token"} {
		if strings.Contains(e.Reason, secret) {
			t.Fatalf("denial entry holds %q", secret)
		}
	}
}

// noUnits is the ports of notify.Route with a reader and no unit: each unit
// read answers notify.ErrNotFound.
type noUnits struct{ testReader }

func (noUnits) FilterUnit(context.Context, notify.Scope, string) (notify.FilterUnit, error) {
	return notify.FilterUnit{ID: "", Tool: "", Reference: "", CollectionID: ""}, notify.ErrNotFound
}

func (noUnits) FilterReference(context.Context, notify.Scope, notify.ObjectEntry) (string, error) {
	return "", notify.ErrNotFound
}
