package notifications_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	apinotifications "opendustpan.org/opendustpan/internal/api/notifications"
	"opendustpan.org/opendustpan/internal/store/notifystore"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/notify"
)

// deliveriesOf returns the history of the subscription id by the delivery ID, and
// the body of the answer.
func (f fixture) deliveriesOf(t *testing.T, id string) (map[string]deliveryWire, string) {
	t.Helper()

	got := f.do(t, get("reader", subscriptionsBase+"/"+id+"/deliveries"))
	wantCode(t, "history", got, http.StatusOK)

	out := map[string]deliveryWire{}
	list := decode[historyWire](t, got).Deliveries

	for i := range list {
		out[list[i].ID] = list[i]
	}

	return out, got.body
}

// wantHostOnly fails when body holds another part of a URL than its host.
func wantHostOnly(t *testing.T, body string) {
	t.Helper()

	for _, hidden := range []string{canary, "https://", "/ops", "/path", "token="} {
		if strings.Contains(body, hidden) {
			t.Errorf("the answer holds %q: %s", hidden, body)
		}
	}
}

// TestRedeliverShowsTheHost changes the URL of a destination after a delivery
// stopped, and the creator approves the new one. The history, the answer of the
// redelivery and its replay show the new host and no other part of the URL.
func TestRedeliverShowsTheHost(t *testing.T) {
	t.Parallel()

	const host = "new.example.com"

	f := newFixture(t)
	f.clock.Set(time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC))

	sub := f.makeSubscription(t)
	done := f.seedDelivery(t, "acme", sub, notify.DeliveryDone)

	if before, _ := f.deliveriesOf(t, sub.ID); before[done.ID].SinkHost != "hooks.example.com" {
		t.Fatalf("sinkHost = %q, want the first host", before[done.ID].SinkHost)
	}

	wantCode(t, "change the URL", f.do(t, send("admin", http.MethodPut, base+"/"+sub.Sink,
		`{"version":1,"name":"Ops","target":"https://`+host+`/path/`+canary+`?token=`+canary+`"}`)), http.StatusOK)

	stopped := decode[subscriptionWire](t, f.do(t, get("admin", subscriptionsBase+"/"+sub.ID)))
	wantCode(t, "resume", f.do(t, send("admin", http.MethodPut, subscriptionsBase+"/"+sub.ID,
		fmt.Sprintf(`{"version":%d,"sink":%q,"state":"active"}`, stopped.Version, sub.Sink))), http.StatusOK)

	after, body := f.deliveriesOf(t, sub.ID)
	if after[done.ID].SinkHost != host {
		t.Errorf("sinkHost after the change = %q, want %q", after[done.ID].SinkHost, host)
	}

	wantHostOnly(t, body)
	f.clock.Set(f.clock.Now().Add(notify.RetryWait(1)))

	redeliver := keyed(send("admin", http.MethodPost, deliveriesBase+"/"+done.ID+"/redeliver", ""), "again")

	first := f.do(t, redeliver)
	wantCode(t, "redeliver", first, http.StatusOK)
	wantHostOnly(t, first.body)

	if got := decode[deliveryWire](t, first); got.ID != done.ID || got.State != "pending" || got.SinkHost != host {
		t.Errorf("answer = %+v, want %s pending to %s", got, done.ID, host)
	}

	replay := f.do(t, redeliver)
	wantCode(t, "replay", replay, http.StatusOK)

	if replay.body != first.body {
		t.Errorf("replay = %s, want the first answer %s", replay.body, first.body)
	}
}

// TestHistoryWithoutAHost reads a pending delivery, and a stopped delivery whose
// destination was deleted. Neither one shows a host.
func TestHistoryWithoutAHost(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	sub := f.makeSubscription(t)
	pending := f.seedDelivery(t, "acme", sub, notify.DeliveryPending)
	done := f.seedDelivery(t, "acme", sub, notify.DeliveryDone)

	got, _ := f.deliveriesOf(t, sub.ID)
	if len(got) != 2 || got[pending.ID].SinkHost != "" || got[done.ID].SinkHost == "" {
		t.Fatalf("history = %+v, want a host only for the stopped delivery", got)
	}

	other := f.makeChat(t, "Other")
	wantCode(t, "move the subscription", f.do(t, send("admin", http.MethodPut, subscriptionsBase+"/"+sub.ID,
		fmt.Sprintf(`{"version":%d,"sink":%q,"state":"active"}`, sub.Version, other.ID))), http.StatusOK)
	wantCode(t, "delete the destination",
		f.do(t, send("admin", http.MethodDelete, base+"/"+sub.Sink, "")), http.StatusNoContent)

	got, _ = f.deliveriesOf(t, sub.ID)
	if d := got[done.ID]; d.RedeliverableAt == nil || d.SinkHost != "" {
		t.Fatalf("delivery to a deleted destination = %+v, want no host", d)
	}
}

// TestHistoryHostOfAContact checks that a stopped delivery to the contact of a person
// shows no host, also when its row holds the ID of a destination.
func TestHistoryHostOfAContact(t *testing.T) {
	t.Parallel()

	var d notify.Delivery

	d.ID, d.Subscription, d.Sink, d.State = "dlv-1", "sub-1", "snk-1", notify.DeliveryAbandoned
	d.DeliveredAt = time.UnixMilli(1).UTC()

	if !apinotifications.WaitsForHostOf(&d) {
		t.Error("a stopped delivery to a destination shows no host")
	}

	d.Contact = "alice@example.com"

	if apinotifications.WaitsForHostOf(&d) {
		t.Error("a delivery to a contact shows a host")
	}
}

// TestHostOfEachKind checks that only the kinds that send to a URL show a host. An
// address, a kind that the server does not know and a stored URL show nothing.
func TestHostOfEachKind(t *testing.T) {
	t.Parallel()

	var none notify.Sink

	cases := []struct {
		name string
		sink notify.Sink
		want string
	}{
		{"webhook", storedSink(notify.SinkWebhook, "hooks.example.com"), "hooks.example.com"},
		{"chat", storedSink(notify.SinkChat, "hooks.slack.com"), "hooks.slack.com"},
		{"an address", storedSink(notify.SinkEmail, "ops@example.com"), ""},
		{"an unknown kind", storedSink("pager", "pager.example.com"), ""},
		{"a stored URL", storedSink(notify.SinkWebhook, webhookURL), ""},
		{"no destination", none, ""},
	}
	for _, tc := range cases {
		if got := apinotifications.SinkHostOf(&tc.sink); got != tc.want {
			t.Errorf("host of %s = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestRedeliveryAnswerHidesThePerson gives the handler a delivery to a contact with the
// sink of another kind of delivery. The answer holds no address and no host. A result
// of another type is an error and not an answer.
func TestRedeliveryAnswerHidesThePerson(t *testing.T) {
	t.Parallel()

	var d notify.Delivery

	d.ID, d.Contact, d.State = "dlv-1", "alice@example.com", notify.DeliveryPending
	d.DeliveredAt = time.UnixMilli(1).UTC()

	body, err := apinotifications.RedeliveryAnswerOf(notifystore.Redelivery{
		Delivery: d, Sink: storedSink(notify.SinkWebhook, "hooks.example.com"),
	})
	if err != nil || !strings.Contains(body, "dlv-1") {
		t.Fatalf("answer = %s, %v; want the delivery", body, err)
	}

	for _, hidden := range []string{"alice", "contact", "sinkHost", "hooks.example.com", "deliveredAt"} {
		if strings.Contains(body, hidden) {
			t.Errorf("the answer holds %q: %s", hidden, body)
		}
	}

	if body, err = apinotifications.RedeliveryAnswerOf(d); err == nil {
		t.Errorf("answer to an unknown result = %s, want an error", body)
	}
}

var errSinksRead = errors.New("the destinations cannot be read")

// unreadableSinks is a sink store whose list fails.
type unreadableSinks struct{ notify.SinkStore }

func (unreadableSinks) Sinks(context.Context, notify.Scope) ([]notify.Sink, error) {
	return nil, errSinksRead
}

// TestHistoryNeedsTheHosts fails the read of the destinations. The history answers an
// error and not a delivery with no host, which would say that the destination is gone.
func TestHistoryNeedsTheHosts(t *testing.T) {
	t.Parallel()

	f := buildFixtureFull(t, keyMiddleware, func(_ *sqlite.Store, s notify.SinkStore) notify.SinkStore {
		return unreadableSinks{SinkStore: s}
	}, nil)
	sub := f.makeSubscription(t)
	f.seedDelivery(t, "acme", sub, notify.DeliveryDone)

	got := f.do(t, get("reader", subscriptionsBase+"/"+sub.ID+"/deliveries"))
	wantCode(t, "history", got, http.StatusInternalServerError)
}
