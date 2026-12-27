package notifications_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/errcode/errcodetest"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/pagetoken"
	"opendustpan.org/opendustpan/internal/subscriptionsvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
)

const deliveriesBase = "/api/dustpan/v1/namespaces/acme/deliveries"

// subscriptionWire is the part of a subscription answer that the tests read.
type subscriptionWire struct {
	ID        string     `json:"id"`
	Namespace string     `json:"namespace"`
	Sink      string     `json:"sink"`
	Filter    filterWire `json:"filter"`
	State     string     `json:"state"`
	Reason    string     `json:"reason"`
	CreatedBy string     `json:"createdBy"`
	Version   int64      `json:"version"`
}

type filterWire struct {
	Types       []string          `json:"types"`
	Objects     []filterEntryWire `json:"objects"`
	Tools       []string          `json:"tools"`
	MinSeverity string            `json:"minSeverity"`
}

type filterEntryWire struct {
	Kind      string `json:"kind"`
	ID        string `json:"id"`
	Reference string `json:"reference"`
	Missing   bool   `json:"missing"`
}

type deliveryWire struct {
	ID                    string     `json:"id"`
	Subscription          string     `json:"subscription"`
	Sink                  string     `json:"sink"`
	Principal             string     `json:"principal"`
	State                 string     `json:"state"`
	Attempts              int        `json:"attempts"`
	CreatedAt             time.Time  `json:"createdAt"`
	RedeliverableAt       *time.Time `json:"redeliverableAt"`
	SinkHost              string     `json:"sinkHost"`
	RedeliveryLimit       int        `json:"redeliveryLimit"`
	RedeliveriesRemaining int        `json:"redeliveriesRemaining"`
	Version               int64      `json:"version"`
}

type historyWire struct {
	Deliveries    []deliveryWire `json:"deliveries"`
	NextPageToken string         `json:"nextPageToken"`
}

type subscriptionListWire struct {
	Subscriptions []subscriptionWire `json:"subscriptions"`
}

// makeSubscription creates a webhook sink and a subscription to it as admin.
func (f fixture) makeSubscription(t *testing.T) subscriptionWire {
	t.Helper()

	return f.makeSubscriptionTo(t, f.makeWebhook(t).ID)
}

// makeSubscriptionTo creates a subscription to the sink in acme as admin.
func (f fixture) makeSubscriptionTo(t *testing.T, sink string) subscriptionWire {
	t.Helper()

	got := f.do(t, send("admin", http.MethodPost, subscriptionsBase, `{"sink":"`+sink+`"}`))
	wantCode(t, "create subscription", got, http.StatusCreated)

	return decode[subscriptionWire](t, got)
}

// seedDelivery stores a delivery of sub in the namespace ns as the dispatcher
// does, with the next time nextAt, and stops it in the state. A pending
// delivery stays pending.
func (f fixture) seedDeliveryAt(
	t *testing.T,
	ns namespace.Name,
	sub subscriptionWire,
	state notify.DeliveryState,
	nextAt time.Time,
) notify.Delivery {
	t.Helper()

	n, err := f.namespaces.Get(t.Context(), ns)
	if err != nil {
		t.Fatalf("get namespace %s: %v", ns, err)
	}

	scope := notify.NewNamespaceScope(n.ID, n.Name)

	d := notify.Delivery{
		ID:           ident.NewID(notify.DeliveryIDPrefix),
		Notification: ident.NewID(notify.IDPrefix),
		Scope:        scope,
		Subscription: sub.ID,
		Sink:         sub.Sink,
		Contact:      "",
		Principal:    principalIDOf(sub.CreatedBy),
		State:        notify.DeliveryPending,
		Attempts:     0,
		CreatedAt:    nextAt,
		Redeliveries: 0,
		NextAt:       nextAt,
		LastError:    "",
		DeliveredAt:  time.Time{},
		Owner:        "",
		LeaseUntil:   time.Time{},
		Version:      0,
	}

	store := f.store.Notifications()

	routed, err := store.Subscriptions(t.Context(), scope)
	if err != nil {
		t.Fatalf("read the subscriptions: %v", err)
	}

	if err = store.Enqueue(t.Context(), n.Fence(), []notify.Delivery{d}, routed); err != nil {
		t.Fatalf("enqueue delivery: %v", err)
	}

	if state == notify.DeliveryPending {
		return d
	}

	now := f.clock.Now().UTC().Truncate(time.Millisecond)

	claimed, err := store.Claim(t.Context(), n.Fence(), notify.ClaimRequest{
		Scope: scope, Owner: "test", Now: now, Lease: time.Minute, Limit: 100,
	})
	if err != nil {
		t.Fatalf("claim: %v", err)
	}

	for i := range claimed {
		if claimed[i].ID != d.ID {
			continue
		}

		err = store.Record(t.Context(), n.Fence(), notify.Attempt{
			ID: d.ID, Owner: "test", Version: claimed[i].Version, Now: now, State: state, Attempts: 1,
			NextAt: d.NextAt, LastError: "", DeliveredAt: now,
		})
		if err != nil {
			t.Fatalf("record: %v", err)
		}

		return d
	}

	t.Fatalf("claim did not return the delivery %s", d.ID)

	return d
}

// seedDelivery stores a delivery of sub with a next time one minute before
// the clock of the fixture, and stops it in the state.
func (f fixture) seedDelivery(
	t *testing.T,
	ns namespace.Name,
	sub subscriptionWire,
	state notify.DeliveryState,
) notify.Delivery {
	t.Helper()

	return f.seedDeliveryAt(t, ns, sub, state, f.clock.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond))
}

// seedDeliveries stores count pending deliveries of sub with the next time
// nextAt, in one call of the store.
func (f fixture) seedDeliveries(
	t *testing.T,
	ns namespace.Name,
	sub subscriptionWire,
	nextAt time.Time,
	count int,
) {
	t.Helper()

	n, err := f.namespaces.Get(t.Context(), ns)
	if err != nil {
		t.Fatalf("get namespace %s: %v", ns, err)
	}

	scope := notify.NewNamespaceScope(n.ID, n.Name)

	ds := make([]notify.Delivery, 0, count)
	for range count {
		ds = append(ds, notify.Delivery{
			ID:           ident.NewID(notify.DeliveryIDPrefix),
			Notification: ident.NewID(notify.IDPrefix),
			Scope:        scope,
			Subscription: sub.ID,
			Sink:         sub.Sink,
			Contact:      "",
			Principal:    principalIDOf(sub.CreatedBy),
			State:        notify.DeliveryPending,
			Attempts:     0,
			CreatedAt:    nextAt,
			Redeliveries: 0,
			NextAt:       nextAt,
			LastError:    "",
			DeliveredAt:  time.Time{},
			Owner:        "",
			LeaseUntil:   time.Time{},
			Version:      0,
		})
	}

	routed, err := f.store.Notifications().Subscriptions(t.Context(), scope)
	if err != nil {
		t.Fatalf("read the subscriptions: %v", err)
	}

	if err = f.store.Notifications().Enqueue(t.Context(), n.Fence(), ds, routed); err != nil {
		t.Fatalf("enqueue %d deliveries: %v", count, err)
	}
}

// subscriptionEntries returns the audit entries of the subscription and
// delivery actions, oldest first.
func (f fixture) subscriptionEntries(t *testing.T) []audit.Entry {
	t.Helper()

	return slices.DeleteFunc(f.entries(t), func(e audit.Entry) bool {
		return !strings.HasPrefix(e.Action, "subscription:") && !strings.HasPrefix(e.Action, "delivery:")
	})
}

func TestSubscriptionLifecycle(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	sink := f.makeWebhook(t)

	created := f.do(t, send("admin", http.MethodPost, subscriptionsBase,
		`{"sink":"`+sink.ID+`","filter":{"types":["lock.*"],"minSeverity":"warning"}}`))
	wantCode(t, "create", created, http.StatusCreated)

	sub := decode[subscriptionWire](t, created)
	if sub.Sink != sink.ID || sub.Namespace != "acme" || sub.State != "active" || sub.CreatedBy != "admin" ||
		sub.Version != 1 || sub.Filter.MinSeverity != "warning" || len(sub.Filter.Types) != 1 {
		t.Fatalf("created = %+v, want an active version 1 subscription of admin to %s", sub, sink.ID)
	}

	if loc := created.header.Get("Location"); loc != subscriptionsBase+"/"+sub.ID {
		t.Errorf("Location = %q, want the subscription path", loc)
	}

	// A body with no filter shows the effective filter: every type, every
	// object, from the severity info.
	plain := decode[subscriptionWire](t, f.do(t, send("admin", http.MethodPost, subscriptionsBase,
		`{"sink":"`+sink.ID+`"}`)))
	if plain.Filter.MinSeverity != "info" || plain.Filter.Types == nil || len(plain.Filter.Types) != 0 {
		t.Errorf("default filter = %+v, want empty lists and info", plain.Filter)
	}

	checkReadAndSuspend(t, f, sub, sink)
	checkResumeAndDelete(t, f, sub, sink)
}

// checkReadAndSuspend reads the subscriptions and suspends sub at version 1.
func checkReadAndSuspend(t *testing.T, f fixture, sub subscriptionWire, sink sinkWire) {
	t.Helper()

	list := f.do(t, get("reader", subscriptionsBase))
	wantCode(t, "list", list, http.StatusOK)

	if got := decode[subscriptionListWire](t, list).Subscriptions; len(got) != 2 {
		t.Errorf("list holds %d subscriptions, want 2", len(got))
	}

	one := f.do(t, get("reader", subscriptionsBase+"/"+sub.ID))
	wantCode(t, "get", one, http.StatusOK)

	suspended := f.do(t, send("admin", http.MethodPut, subscriptionsBase+"/"+sub.ID,
		`{"version":1,"sink":"`+sink.ID+`","state":"suspended","filter":{"types":["lock.*"],"minSeverity":"warning"}}`))
	wantCode(t, "suspend", suspended, http.StatusOK)

	if got := decode[subscriptionWire](t, suspended); got.State != "suspended" || got.Version != 2 || got.Reason == "" {
		t.Errorf("suspended = %+v, want version 2, state suspended and a reason", got)
	}
}

// checkResumeAndDelete resumes the suspended subscription sub at version 2,
// deletes it and reads it again.
func checkResumeAndDelete(t *testing.T, f fixture, sub subscriptionWire, sink sinkWire) {
	t.Helper()

	resumed := f.do(t, send("admin", http.MethodPut, subscriptionsBase+"/"+sub.ID,
		`{"version":2,"sink":"`+sink.ID+`","state":"active"}`))
	wantCode(t, "resume", resumed, http.StatusOK)

	if got := decode[subscriptionWire](t, resumed); got.State != "active" || got.Version != 3 || got.Reason != "" {
		t.Errorf("resumed = %+v, want version 3, state active and no reason", got)
	}

	wantCode(t, "delete", f.do(t, send("admin", http.MethodDelete, subscriptionsBase+"/"+sub.ID, "")),
		http.StatusNoContent)

	gone := f.do(t, get("admin", subscriptionsBase+"/"+sub.ID))
	wantCode(t, "get after delete", gone, http.StatusNotFound)
	errcodetest.CheckAnswer(t, errcodetest.ShapeCamelCase, http.StatusNotFound, []byte(gone.body),
		errcodetest.Want{Code: errcode.SinkSubscriptionNotFound, Args: nil, RequestBody: nil})
}

func TestSubscriptionRefusals(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	sink := f.makeWebhook(t)

	// A sink of the namespace other, made by the same administrator.
	foreign := f.do(
		t,
		send("admin", http.MethodPost, "/api/dustpan/v1/namespaces/other/sinks", webhookBody(t, "Other")),
	)
	wantCode(t, "create foreign sink", foreign, http.StatusCreated)

	foreignID := decode[sinkWire](t, foreign).ID
	sub := f.makeSubscriptionTo(t, sink.ID)
	path := subscriptionsBase + "/" + sub.ID

	tests := []struct {
		name   string
		req    request
		status int
		code   string
	}{
		{
			"sink of another namespace", send("admin", http.MethodPost, subscriptionsBase, `{"sink":"`+foreignID+`"}`),
			http.StatusUnprocessableEntity, errcode.SinkSubscriptionSinkNotFound,
		},
		{
			"unknown sink", send("admin", http.MethodPost, subscriptionsBase, `{"sink":"snk-aaaaaaaaaaaaaaaaaaaa"}`),
			http.StatusUnprocessableEntity, errcode.SinkSubscriptionSinkNotFound,
		},
		{
			"replace to a sink of another namespace",
			send("admin", http.MethodPut, path, `{"version":1,"sink":"`+foreignID+`","state":"active"}`),
			http.StatusUnprocessableEntity, errcode.SinkSubscriptionSinkNotFound,
		},
		{
			"stale version", send("admin", http.MethodPut, path,
				`{"version":7,"sink":"`+sink.ID+`","state":"active"}`),
			http.StatusConflict, errcode.SinkSubscriptionConflict,
		},
		{
			"no sink", send("admin", http.MethodPost, subscriptionsBase, `{}`),
			http.StatusBadRequest, errcode.SinkSubscriptionInvalid,
		},
		{
			"unknown severity", send("admin", http.MethodPost, subscriptionsBase,
				`{"sink":"`+sink.ID+`","filter":{"minSeverity":"loud"}}`),
			http.StatusBadRequest, errcode.SinkSubscriptionInvalid,
		},
		{
			"unknown type in the filter", send("admin", http.MethodPost, subscriptionsBase,
				`{"sink":"`+sink.ID+`","filter":{"types":["no.such.type"]}}`),
			http.StatusBadRequest, errcode.SinkSubscriptionInvalid,
		},
		{
			"unknown state", send("admin", http.MethodPut, path, `{"version":1,"sink":"`+sink.ID+`","state":"paused"}`),
			http.StatusBadRequest, errcode.SinkSubscriptionInvalid,
		},
		{
			"replace with no version", send("admin", http.MethodPut, path, `{"sink":"`+sink.ID+`","state":"active"}`),
			http.StatusBadRequest, errcode.SinkSubscriptionInvalid,
		},
		{
			"unknown field", send("admin", http.MethodPost, subscriptionsBase, `{"sink":"`+sink.ID+`","owner":"x"}`),
			http.StatusBadRequest, errcode.RequestBodyInvalid,
		},
		{
			"unknown subscription", get("admin", subscriptionsBase+"/sub-aaaaaaaaaaaaaaaaaaaa"),
			http.StatusNotFound, errcode.SinkSubscriptionNotFound,
		},
		{
			"delete of an unknown subscription", send("admin", http.MethodDelete,
				subscriptionsBase+"/sub-aaaaaaaaaaaaaaaaaaaa", ""),
			http.StatusNotFound, errcode.SinkSubscriptionNotFound,
		},
		{
			"history of an unknown subscription",
			get("admin", subscriptionsBase+"/sub-aaaaaaaaaaaaaaaaaaaa/deliveries"),
			http.StatusNotFound,
			errcode.SinkSubscriptionNotFound,
		},
		{
			"write without the manage action",
			send("reader", http.MethodPost, subscriptionsBase, `{"sink":"`+sink.ID+`"}`),
			http.StatusForbidden,
			errcode.AccessDenied,
		},
		{
			"read without the read action", get("manageonly", subscriptionsBase),
			http.StatusForbidden, errcode.AccessDenied,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := f.do(t, tc.req)
			wantCode(t, tc.name, got, tc.status)
			errcodetest.CheckAnswer(t, errcodetest.ShapeCamelCase, tc.status, []byte(got.body),
				errcodetest.Want{Code: tc.code, Args: nil, RequestBody: []byte(tc.req.body)})

			// The refusal never says which namespace holds a sink.
			if strings.Contains(got.body, "other") {
				t.Errorf("answer %q names the other namespace", got.body)
			}
		})
	}

	if n := len(f.subscriptionEntries(t)); n != 1 {
		t.Errorf("audit holds %d subscription entries, want only the create of the setup", n)
	}
}

func TestDeliveryHistoryPages(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	sub := f.makeSubscription(t)
	other := f.makeSubscription(t)

	for range 3 {
		f.seedDelivery(t, "acme", sub, notify.DeliveryDone)
	}

	path := subscriptionsBase + "/" + sub.ID + "/deliveries"

	first := f.do(t, get("reader", path+"?pageSize=2"))
	wantCode(t, "first page", first, http.StatusOK)

	page := decode[historyWire](t, first)
	if len(page.Deliveries) != 2 || page.NextPageToken == "" {
		t.Fatalf("first page = %+v, want 2 deliveries and a token", page)
	}

	second := f.do(t, get("reader", path+"?pageSize=2&pageToken="+page.NextPageToken))
	wantCode(t, "second page", second, http.StatusOK)

	last := decode[historyWire](t, second)
	if len(last.Deliveries) != 1 || last.NextPageToken != "" {
		t.Fatalf("second page = %+v, want 1 delivery and no token", last)
	}

	seen := map[string]bool{}
	for _, d := range slices.Concat(page.Deliveries, last.Deliveries) {
		if seen[d.ID] || d.Subscription != sub.ID || d.State != "delivered" {
			t.Errorf("delivery %+v is repeated or not a delivered one of the subscription", d)
		}

		seen[d.ID] = true
	}

	tests := []struct {
		name   string
		target string
		code   string
	}{
		{"page size zero", path + "?pageSize=0", errcode.RequestInvalidQuery},
		{"page size over the limit", path + "?pageSize=201", errcode.RequestInvalidQuery},
		{"page size that is no number", path + "?pageSize=many", errcode.RequestInvalidQuery},
		{"token that is no token", path + "?pageToken=abc", errcode.RequestPageTokenInvalid},
		{
			"token of another subscription",
			subscriptionsBase + "/" + other.ID + "/deliveries?pageToken=" + page.NextPageToken,
			errcode.RequestPageTokenInvalid,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := f.do(t, get("reader", tc.target))
			wantCode(t, tc.name, got, http.StatusBadRequest)
			errcodetest.CheckAnswer(t, errcodetest.ShapeCamelCase, http.StatusBadRequest, []byte(got.body),
				errcodetest.Want{Code: tc.code, Args: nil, RequestBody: nil})
		})
	}
}

// historyTokenWire is the page token of the delivery history, for a test that
// forges one.
type historyTokenWire struct {
	CreatedAt   int64  `json:"t"`
	ID          string `json:"i"`
	Fingerprint string `json:"f"`
}

// historyTokenFor encodes a page token of the history of sub at the cursor
// (createdAt, id). The fingerprint of the history is the namespace and the
// subscription ID.
func historyTokenFor(t *testing.T, sub subscriptionWire, createdAt int64, id string) string {
	t.Helper()

	raw, err := pagetoken.Encode(historyTokenWire{
		CreatedAt: createdAt, ID: id, Fingerprint: "acme\x00" + sub.ID,
	})
	if err != nil {
		t.Fatalf("encode page token: %v", err)
	}

	return raw
}

// TestDeliveryHistoryRefusesBadTokens checks the cursor guards of a history
// token: an empty cursor ID, a next time before the Unix epoch and a cursor
// ID that is not a delivery ID answer the refusal of a token that is not
// valid.
func TestDeliveryHistoryRefusesBadTokens(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	sub := f.makeSubscription(t)

	nextAtMs := f.clock.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond).UnixMilli()

	tests := []struct {
		name  string
		token string
	}{
		{"empty cursor ID", historyTokenFor(t, sub, nextAtMs, "")},
		{"creation time before the Unix epoch", historyTokenFor(t, sub, -1, "dlv-aaaaaaaaaaaaaaaaaaaa")},
		{"cursor ID that is not a delivery ID", historyTokenFor(t, sub, nextAtMs, "sub-aaaaaaaaaaaaaaaaaaaa")},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			target := subscriptionsBase + "/" + sub.ID + "/deliveries?pageToken=" + tc.token

			got := f.do(t, get("reader", target))
			wantCode(t, tc.name, got, http.StatusBadRequest)
			errcodetest.CheckAnswer(t, errcodetest.ShapeCamelCase, http.StatusBadRequest, []byte(got.body),
				errcodetest.Want{Code: errcode.RequestPageTokenInvalid, Args: nil, RequestBody: nil})
		})
	}
}

// TestDeliveryHistoryStopsAtTheBound pages a history that holds more
// deliveries than the history reaches, and checks that the chain of pages
// stops at the bound and never repeats a delivery.
func TestDeliveryHistoryStopsAtTheBound(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	sub := f.makeSubscription(t)

	nextAt := f.clock.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
	f.seedDeliveries(t, "acme", sub, nextAt, subscriptionsvc.MaxHistory+5)

	path := subscriptionsBase + "/" + sub.ID + "/deliveries"

	var (
		seen  int
		ids   = map[string]bool{}
		token string
	)

	for pages := 0; ; pages++ {
		if pages > subscriptionsvc.MaxHistory/200+1 {
			t.Fatalf("the history does not stop: %d deliveries", seen)
		}

		target := path + "?pageSize=200"
		if token != "" {
			target += "&pageToken=" + token
		}

		answer := f.do(t, get("reader", target))
		wantCode(t, fmt.Sprintf("page %d", pages+1), answer, http.StatusOK)

		resp := decode[historyWire](t, answer)
		for _, d := range resp.Deliveries {
			if ids[d.ID] {
				t.Fatalf("the page repeats the delivery %s", d.ID)
			}

			ids[d.ID] = true
			seen++
		}

		if resp.NextPageToken == "" {
			break
		}

		token = resp.NextPageToken
	}

	if seen != subscriptionsvc.MaxHistory {
		t.Fatalf("the history returned %d deliveries, want %d", seen, subscriptionsvc.MaxHistory)
	}
}

// TestDeliveryHistorySameCreatedAt pages the history of many deliveries that
// share one creation time, with a page edge between them. Every delivery comes
// back once, in the order of the history.
func TestDeliveryHistorySameCreatedAt(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	sub := f.makeSubscription(t)

	nextAt := f.clock.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)

	want := make([]string, 0, 5)
	for range 5 {
		want = append(want, f.seedDeliveryAt(t, "acme", sub, notify.DeliveryDone, nextAt).ID)
	}

	// The history orders the rows of one creation time by ID, greatest first.
	slices.SortFunc(want, func(a, b string) int { return strings.Compare(b, a) })

	path := subscriptionsBase + "/" + sub.ID + "/deliveries"

	var (
		got   []string
		token string
	)

	for page := 1; ; page++ {
		if page > 6 {
			t.Fatalf("the history does not end: %v", got)
		}

		target := path + "?pageSize=2"
		if token != "" {
			target += "&pageToken=" + token
		}

		answer := f.do(t, get("reader", target))
		wantCode(t, fmt.Sprintf("page %d", page), answer, http.StatusOK)

		resp := decode[historyWire](t, answer)
		for _, d := range resp.Deliveries {
			if !d.CreatedAt.Equal(nextAt) {
				t.Fatalf("createdAt of %s = %s, want %s", d.ID, d.CreatedAt, nextAt)
			}

			got = append(got, d.ID)
		}

		if resp.NextPageToken == "" {
			break
		}

		token = resp.NextPageToken
	}

	if !slices.Equal(got, want) {
		t.Fatalf("history = %v, want %v: every delivery once, in order", got, want)
	}
}

func TestRedeliver(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	base := time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC)
	f.clock.Set(base)

	sub := f.makeSubscription(t)
	pending := f.seedDelivery(t, "acme", sub, notify.DeliveryPending)
	done := f.seedDelivery(t, "acme", sub, notify.DeliveryDone)

	// A delivery of another namespace: this namespace reads it as unknown.
	foreign := f.seedDelivery(t, "other", subscriptionWire{
		ID:        "sub-aaaaaaaaaaaaaaaaaaaa",
		Namespace: "other",
		Sink:      "snk-aaaaaaaaaaaaaaaaaaaa",
		Filter:    filterWire{Types: nil, Objects: nil, Tools: nil, MinSeverity: "info"},
		State:     "active",
		Reason:    "",
		CreatedBy: "admin",
		Version:   1,
	}, notify.DeliveryDone)

	f.clock.Set(base.Add(notify.RetryWait(1)))

	tests := []struct {
		name   string
		id     string
		status int
		code   string
	}{
		{"pending delivery", pending.ID, http.StatusConflict, errcode.SinkDeliveryNotRedeliverable},
		{"unknown delivery", "dlv-aaaaaaaaaaaaaaaaaaaa", http.StatusNotFound, errcode.SinkDeliveryNotFound},
		{"delivery of another namespace", foreign.ID, http.StatusNotFound, errcode.SinkDeliveryNotFound},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := f.do(t, send("admin", http.MethodPost, deliveriesBase+"/"+tc.id+"/redeliver", ""))
			wantCode(t, tc.name, got, tc.status)
			errcodetest.CheckAnswer(t, errcodetest.ShapeCamelCase, tc.status, []byte(got.body),
				errcodetest.Want{Code: tc.code, Args: nil, RequestBody: nil})
		})
	}

	wantCode(t, "reader redelivers", f.do(t, send("reader", http.MethodPost,
		deliveriesBase+"/"+done.ID+"/redeliver", "")), http.StatusForbidden)

	// The suspended subscription no longer sends: the delivery from before
	// stays stopped.
	suspend := f.do(t, send("admin", http.MethodPut, subscriptionsBase+"/"+sub.ID,
		`{"version":1,"sink":"`+sub.Sink+`","state":"suspended"}`))
	wantCode(t, "suspend", suspend, http.StatusOK)

	blocked := f.do(t, send("admin", http.MethodPost, deliveriesBase+"/"+done.ID+"/redeliver", ""))
	wantCode(t, "redeliver for a suspended subscription", blocked, http.StatusConflict)

	resume := f.do(t, send("admin", http.MethodPut, subscriptionsBase+"/"+sub.ID,
		fmt.Sprintf(`{"version":2,"sink":%q,"state":"active"}`, sub.Sink)))
	wantCode(t, "resume", resume, http.StatusOK)

	again := f.do(t, send("admin", http.MethodPost, deliveriesBase+"/"+done.ID+"/redeliver", ""))
	wantCode(t, "redeliver", again, http.StatusOK)

	checkRedelivered(t, decode[deliveryWire](t, again), done.ID)

	entries := f.entries(t)
	if last := entries[len(entries)-1]; last.ObjectID != done.ID || len(last.Changes) != 1 ||
		last.Changes[0].Key != "sink" || last.Changes[0].New != sub.Sink {
		t.Errorf("the audit entry of the redelivery = %+v, want the delivery and its sink %s", last, sub.Sink)
	}

	history := decode[historyWire](t, f.do(t, get("admin", subscriptionsBase+"/"+sub.ID+"/deliveries")))

	for _, d := range history.Deliveries {
		if d.ID == done.ID && (d.State != "pending" || d.Attempts != 0) {
			t.Errorf("delivery after redeliver = %+v, want pending with no attempts", d)
		}
	}
}

// checkRedelivered checks the answer of the first redelivery of the delivery id.
func checkRedelivered(t *testing.T, got deliveryWire, id string) {
	t.Helper()

	if got.ID != id || got.State != "pending" || got.Attempts != 0 ||
		got.RedeliveriesRemaining != notify.MaxAttempts-1 {
		t.Errorf("answer of the redelivery = %+v, want %s pending, with one redelivery less", got, id)
	}
}

func TestRedeliverTooSoon(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name       string
		wait       time.Duration
		retryAfter string
	}{
		{"the full wait", notify.RetryWait(1), "30"},
		{"one millisecond left", time.Millisecond, "1"},
		{"a wait above the cap", 2 * time.Hour, "3600"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.clock.Set(base)

			done := f.seedDelivery(t, "acme", f.makeSubscription(t), notify.DeliveryDone)
			f.clock.Set(base.Add(notify.RetryWait(1) - tc.wait))

			got := f.do(t, send("admin", http.MethodPost, deliveriesBase+"/"+done.ID+"/redeliver", ""))
			wantCode(t, tc.name, got, http.StatusTooManyRequests)

			if header := got.header.Get("Retry-After"); header != tc.retryAfter {
				t.Fatalf("Retry-After = %q, want %q", header, tc.retryAfter)
			}

			errcodetest.CheckAnswer(t, errcodetest.ShapeCamelCase, http.StatusTooManyRequests, []byte(got.body),
				errcodetest.Want{Code: errcode.SinkDeliveryTooSoon, Args: nil, RequestBody: nil})
		})
	}
}

// TestRedeliverTooSoonRecorded checks that a redeliver that comes too soon
// writes one denied audit entry, and that the repeats of the refusal in one
// window write no entry of their own.
func TestRedeliverTooSoonRecorded(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC)
	f := newFixture(t)
	f.clock.Set(base)

	sub := f.makeSubscription(t)
	done := f.seedDelivery(t, "acme", sub, notify.DeliveryDone)
	f.clock.Set(base.Add(time.Millisecond))

	before := len(f.entries(t))

	for range 3 {
		got := f.do(t, send("admin", http.MethodPost, deliveriesBase+"/"+done.ID+"/redeliver", ""))
		wantCode(t, "too soon", got, http.StatusTooManyRequests)
		errcodetest.CheckAnswer(t, errcodetest.ShapeCamelCase, http.StatusTooManyRequests, []byte(got.body),
			errcodetest.Want{Code: errcode.SinkDeliveryTooSoon, Args: nil, RequestBody: nil})

		if got.header.Get("Retry-After") == "" {
			t.Fatal("Retry-After is empty, want the wait")
		}
	}

	added := f.entries(t)[before:]
	if len(added) != 1 {
		t.Fatalf("audit entries after 3 refusals = %d, want 1: %+v", len(added), added)
	}

	e := added[0]
	if e.Outcome != audit.OutcomeDenied || e.Action != string(identity.ActionNamespaceManageNotifications) ||
		!strings.HasPrefix(e.Reason, errcode.SinkDeliveryTooSoon) {
		t.Errorf("entry = outcome %q action %q reason %q, want denied, manage-notifications, %q",
			e.Outcome, e.Action, e.Reason, errcode.SinkDeliveryTooSoon)
	}

	history := decode[historyWire](t, f.do(t, get("admin", subscriptionsBase+"/"+sub.ID+"/deliveries")))

	for _, d := range history.Deliveries {
		if d.ID == done.ID && d.State != "delivered" {
			t.Errorf("delivery state after refusals = %q, want delivered", d.State)
		}
	}
}

// checkDeliveryLimits checks the redelivery fields of a delivery with no
// manual redeliveries.
func checkDeliveryLimits(t *testing.T, d deliveryWire) {
	t.Helper()

	if d.RedeliveryLimit != notify.MaxAttempts {
		t.Errorf("redeliveryLimit = %d, want %d", d.RedeliveryLimit, notify.MaxAttempts)
	}

	if d.RedeliveriesRemaining != notify.MaxAttempts {
		t.Errorf("redeliveriesRemaining = %d, want %d", d.RedeliveriesRemaining, notify.MaxAttempts)
	}
}

func TestDeliveryRedeliverableAt(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC)
	f := newFixture(t)
	f.clock.Set(base)

	sub := f.makeSubscription(t)
	pending := f.seedDelivery(t, "acme", sub, notify.DeliveryPending)
	done := f.seedDelivery(t, "acme", sub, notify.DeliveryDone)

	got := decode[historyWire](t, f.do(t, get("admin", subscriptionsBase+"/"+sub.ID+"/deliveries")))

	seen := map[string]bool{}

	for _, d := range got.Deliveries {
		checkDeliveryLimits(t, d)

		switch d.ID {
		case pending.ID:
			seen[d.ID] = true

			if d.RedeliverableAt != nil {
				t.Errorf("a pending delivery answers redeliverableAt = %s, want none", d.RedeliverableAt)
			}
		case done.ID:
			seen[d.ID] = true

			if d.RedeliverableAt == nil {
				t.Fatal("a stopped delivery answers no redeliverableAt")
			}

			want := base.Add(notify.RetryWait(1))
			if !d.RedeliverableAt.Equal(want) {
				t.Errorf("redeliverableAt = %s, want %s", d.RedeliverableAt, want)
			}
		default:
		}
	}

	if len(seen) != 2 {
		t.Fatalf("history holds %d of the two deliveries", len(seen))
	}
}

func TestDeliveryRedeliveryLimit(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC)
	f := newFixture(t)
	f.clock.Set(base)

	sub := f.makeSubscription(t)
	done := f.seedDelivery(t, "acme", sub, notify.DeliveryDone)

	ns, err := f.namespaces.Get(t.Context(), "acme")
	if err != nil {
		t.Fatalf("get namespace acme: %v", err)
	}

	at := base

	for n := range notify.MaxAttempts {
		at = at.Add(notify.RetryWait(n + 1))
		f.redeliverAndStop(t, ns, done, at)
	}

	f.clock.Set(at)
	f.checkDeliveryAtLimit(t, sub, done)

	got := f.do(t, send("admin", http.MethodPost, deliveriesBase+"/"+done.ID+"/redeliver", ""))
	wantCode(t, "redeliver at the limit", got, http.StatusConflict)
	errcodetest.CheckAnswer(t, errcodetest.ShapeCamelCase, http.StatusConflict, []byte(got.body),
		errcodetest.Want{Code: errcode.SinkDeliveryRedeliverLimit, Args: nil, RequestBody: nil})
}

// redeliverRefusal is one kind of refusal of the redeliver route.
type redeliverRefusal struct {
	name   string
	status int
	code   string
	// atLimit is true when the delivery has no manual redeliveries left. It is
	// false when the delivery stopped less than the retry wait ago.
	atLimit bool
}

// makeSubscriptionIn creates a webhook sink and a subscription to it in the
// namespace ns as admin.
func (f fixture) makeSubscriptionIn(t *testing.T, ns namespace.Name) subscriptionWire {
	t.Helper()

	root := "/api/dustpan/v1/namespaces/" + ns.String()

	sinkAnswer := f.do(t, send("admin", http.MethodPost, root+"/sinks", webhookBody(t, "Ops")))
	wantCode(t, "create webhook in "+ns.String(), sinkAnswer, http.StatusCreated)

	sink := decode[sinkWire](t, sinkAnswer)

	got := f.do(t, send("admin", http.MethodPost, root+"/subscriptions", `{"sink":"`+sink.ID+`"}`))
	wantCode(t, "create subscription in "+ns.String(), got, http.StatusCreated)

	return decode[subscriptionWire](t, got)
}

// refusedDelivery returns a stopped delivery in ns that the route refuses in
// the way of kind, and moves the clock of the fixture to the time of the
// refusal.
func (f fixture) refusedDelivery(t *testing.T, ns namespace.Name, kind redeliverRefusal) notify.Delivery {
	t.Helper()

	base := time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC)
	f.clock.Set(base)

	done := f.seedDelivery(t, ns, f.makeSubscriptionIn(t, ns), notify.DeliveryDone)

	if !kind.atLimit {
		f.clock.Set(base.Add(time.Millisecond))

		return done
	}

	n, err := f.namespaces.Get(t.Context(), ns)
	if err != nil {
		t.Fatalf("get namespace %s: %v", ns, err)
	}

	at := base

	for i := range notify.MaxAttempts {
		at = at.Add(notify.RetryWait(i + 1))
		f.redeliverAndStop(t, n, done, at)
	}

	f.clock.Set(at)

	return done
}

// refuse sends the redeliver of d in ns as token and checks the refusal.
func (f fixture) refuse(
	t *testing.T, token string, ns namespace.Name, d notify.Delivery, kind redeliverRefusal,
) {
	t.Helper()

	target := "/api/dustpan/v1/namespaces/" + ns.String() + "/deliveries/" + d.ID + "/redeliver"
	got := f.do(t, send(token, http.MethodPost, target, ""))
	wantCode(t, kind.name, got, kind.status)
	errcodetest.CheckAnswer(t, errcodetest.ShapeCamelCase, kind.status, []byte(got.body),
		errcodetest.Want{Code: kind.code, Args: nil, RequestBody: nil})
}

// entriesIn returns the audit entries of the namespace ns, oldest first.
func (f fixture) entriesIn(t *testing.T, ns namespace.Name) []audit.Entry {
	t.Helper()

	listing, err := f.store.List(t.Context(), ns, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list audit of %s: %v", ns, err)
	}

	out := slices.Clone(listing.Entries)
	slices.SortFunc(out, func(a, b audit.Entry) int { return int(a.Sequence - b.Sequence) })

	return out
}

// checkDeniedRefusal checks that e is the denied entry of kind by subject.
func checkDeniedRefusal(t *testing.T, e audit.Entry, kind redeliverRefusal, subject string) {
	t.Helper()

	if e.Outcome != audit.OutcomeDenied || e.Subject != subject || e.Action != string(manage) ||
		!strings.HasPrefix(e.Reason, kind.code) {
		t.Errorf("entry = outcome %q subject %q action %q reason %q, want denied, %s, %s, %q",
			e.Outcome, e.Subject, e.Action, e.Reason, subject, manage, kind.code)
	}
}

// TestRedeliverRefusalsThroughDenialLimiter checks that the refusal of a
// redeliver at the limit and the refusal that comes too soon both go through
// the denial limiter of the adapter: repeats in one window write one entry,
// and the next entry of the key carries the count.
func TestRedeliverRefusalsThroughDenialLimiter(t *testing.T) {
	t.Parallel()

	kinds := []redeliverRefusal{
		{name: "at the limit", status: http.StatusConflict, code: errcode.SinkDeliveryRedeliverLimit, atLimit: true},
		{name: "too soon", status: http.StatusTooManyRequests, code: errcode.SinkDeliveryTooSoon, atLimit: false},
	}

	t.Run("both kinds share one key", func(t *testing.T) { t.Parallel(); checkRefusalMixedKinds(t) })

	for _, kind := range kinds {
		t.Run(kind.name, func(t *testing.T) {
			t.Parallel()

			t.Run("repeats in one window", func(t *testing.T) { t.Parallel(); checkRefusalRepeats(t, kind) })
			t.Run("another person", func(t *testing.T) { t.Parallel(); checkRefusalOtherPerson(t, kind) })
			t.Run("another namespace", func(t *testing.T) { t.Parallel(); checkRefusalOtherNamespace(t, kind) })
		})
	}
}

// newLimiterFixture returns a fixture whose denial limiter reads the clock
// that the second result moves.
func newLimiterFixture(t *testing.T) (fixture, *testClock) {
	t.Helper()

	clock := &testClock{mu: sync.Mutex{}, now: time.Now()}
	limiter := denylimit.New(denylimit.Config{
		Window: 0, MaxKeys: 0, MaxFlush: 0, MaxKeysPerPrincipal: 0, Now: clock.Now,
	})

	return newFixtureWithLimiter(t, limiter), clock
}

// checkRefusalRepeats checks that n identical refusals in one window write one
// entry, that the next entry of the key counts n-1, and that no delivery
// changes.
func checkRefusalRepeats(t *testing.T, kind redeliverRefusal) {
	t.Helper()

	const n = 4

	f, limiterClock := newLimiterFixture(t)
	d := f.refusedDelivery(t, "acme", kind)
	before := len(f.entriesIn(t, "acme"))

	for range n {
		f.refuse(t, "admin", "acme", d, kind)
	}

	added := f.entriesIn(t, "acme")[before:]
	if len(added) != 1 {
		t.Fatalf("audit entries after %d refusals = %d, want 1: %+v", n, len(added), added)
	}

	checkDeniedRefusal(t, added[0], kind, "admin")

	limiterClock.advance(2 * time.Minute)
	f.refuse(t, "admin", "acme", d, kind)

	added = f.entriesIn(t, "acme")[before:]
	if len(added) != 2 {
		t.Fatalf("audit entries after the next window = %d, want 2: %+v", len(added), added)
	}

	checkDeniedRefusal(t, added[1], kind, "admin")

	want := fmt.Sprintf("%d further refusals since the last entry", n-1)
	if !strings.Contains(added[1].Reason, want) {
		t.Errorf("reason of the next entry = %q, want it to hold %q", added[1].Reason, want)
	}

	if state := f.stateOf(t, d); state != "delivered" {
		t.Errorf("delivery state after refusals = %q, want delivered", state)
	}
}

// checkRefusalOtherPerson checks that a refusal by another person writes an
// entry of its own.
func checkRefusalOtherPerson(t *testing.T, kind redeliverRefusal) {
	t.Helper()

	f, _ := newLimiterFixture(t)
	d := f.refusedDelivery(t, "acme", kind)
	before := len(f.entriesIn(t, "acme"))

	f.refuse(t, "admin", "acme", d, kind)
	f.refuse(t, "manageonly", "acme", d, kind)
	f.refuse(t, "admin", "acme", d, kind)

	added := f.entriesIn(t, "acme")[before:]
	if len(added) != 2 {
		t.Fatalf("audit entries for two people = %d, want 2: %+v", len(added), added)
	}

	checkDeniedRefusal(t, added[0], kind, "admin")
	checkDeniedRefusal(t, added[1], kind, "manageonly")

	if state := f.stateOf(t, d); state != "delivered" {
		t.Errorf("delivery state after refusals = %q, want delivered", state)
	}
}

// checkRefusalMixedKinds checks that one person who gets both kinds of refusal
// in one window has one entry: the key of the limiter holds no reason.
func checkRefusalMixedKinds(t *testing.T) {
	t.Helper()

	atLimit := redeliverRefusal{
		name: "at the limit", status: http.StatusConflict, code: errcode.SinkDeliveryRedeliverLimit, atLimit: true,
	}
	tooSoon := redeliverRefusal{
		name: "too soon", status: http.StatusTooManyRequests, code: errcode.SinkDeliveryTooSoon, atLimit: false,
	}

	f, _ := newLimiterFixture(t)
	limited := f.refusedDelivery(t, "acme", atLimit)
	soon := f.refusedDelivery(t, "acme", tooSoon)
	before := len(f.entriesIn(t, "acme"))

	f.refuse(t, "admin", "acme", limited, atLimit)
	f.refuse(t, "admin", "acme", soon, tooSoon)
	f.refuse(t, "admin", "acme", limited, atLimit)

	added := f.entriesIn(t, "acme")[before:]
	if len(added) != 1 {
		t.Fatalf("audit entries for two kinds of refusal = %d, want 1: %+v", len(added), added)
	}

	checkDeniedRefusal(t, added[0], atLimit, "admin")

	for _, d := range []*notify.Delivery{&limited, &soon} {
		if state := f.stateOf(t, *d); state != "delivered" {
			t.Errorf("delivery %s state after refusals = %q, want delivered", d.ID, state)
		}
	}
}

// checkRefusalOtherNamespace checks that a refusal in another namespace writes
// an entry in the scope of that namespace.
func checkRefusalOtherNamespace(t *testing.T, kind redeliverRefusal) {
	t.Helper()

	f, _ := newLimiterFixture(t)
	inAcme := f.refusedDelivery(t, "acme", kind)
	inOther := f.refusedDelivery(t, "other", kind)

	// The refused delivery of the second namespace sets the clock: the first
	// one must still be refused in the same way at that time.
	acmeBefore, otherBefore := len(f.entriesIn(t, "acme")), len(f.entriesIn(t, "other"))

	f.refuse(t, "admin", "acme", inAcme, kind)
	f.refuse(t, "admin", "other", inOther, kind)

	for ns, before := range map[namespace.Name]int{"acme": acmeBefore, "other": otherBefore} {
		added := f.entriesIn(t, ns)[before:]
		if len(added) != 1 {
			t.Fatalf("audit entries of %s = %d, want 1: %+v", ns, len(added), added)
		}

		checkDeniedRefusal(t, added[0], kind, "admin")
	}

	if state := f.stateOf(t, inAcme); state != "delivered" {
		t.Errorf("delivery state of %s after refusals = %q, want delivered", inAcme.ID, state)
	}

	if state := f.stateOfIn(t, "other", inOther); state != "delivered" {
		t.Errorf("delivery state of %s after refusals = %q, want delivered", inOther.ID, state)
	}
}

// stateOf returns the state that the history of the subscription of d gives
// for d. d must be in the namespace acme.
func (f fixture) stateOf(t *testing.T, d notify.Delivery) string {
	t.Helper()

	return f.stateOfIn(t, "acme", d)
}

// stateOfIn returns the state that the history of the subscription of d gives
// for d, read in the namespace ns.
func (f fixture) stateOfIn(t *testing.T, ns namespace.Name, d notify.Delivery) string {
	t.Helper()

	target := "/api/dustpan/v1/namespaces/" + ns.String() + "/subscriptions/" + d.Subscription + "/deliveries"
	history := decode[historyWire](t, f.do(t, get("admin", target)))

	for i := range history.Deliveries {
		if history.Deliveries[i].ID == d.ID {
			return history.Deliveries[i].State
		}
	}

	t.Fatalf("history holds no delivery %s", d.ID)

	return ""
}

// redeliverAndStop makes the delivery d pending again at the time at and
// records it as delivered.
func (f fixture) redeliverAndStop(t *testing.T, ns namespace.Namespace, d notify.Delivery, at time.Time) {
	t.Helper()

	store := f.store.Notifications()
	entry := audit.Entry{
		At: at, Namespace: ns.Name, Subject: "admin", IDPSubject: "", TokenID: "",
		Action: "delivery:redeliver", Object: ns.Name.String(), Version: "", ValuePath: "", ValueCount: nil,
		Changes: nil, SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange,
		Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: d.ID, PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: 0, Reason: "", PrincipalKind: "", JobID: "", Origin: nil,
	}

	if _, _, err := store.Redeliver(t.Context(), d.ID, at, ns.Fence(), entry); err != nil {
		t.Fatalf("Redeliver at %s: %v", at, err)
	}

	claimed, err := store.Claim(t.Context(), ns.Fence(), notify.ClaimRequest{
		Scope: notify.NewNamespaceScope(ns.ID, ns.Name), Owner: "test", Now: at, Lease: time.Minute, Limit: 10,
	})
	if err != nil {
		t.Fatalf("Claim at %s: %v", at, err)
	}

	for i := range claimed {
		if claimed[i].ID != d.ID {
			continue
		}

		recordErr := store.Record(t.Context(), ns.Fence(), notify.Attempt{
			ID: d.ID, Owner: "test", Version: claimed[i].Version, Now: at, State: notify.DeliveryDone,
			Attempts: 1, NextAt: time.Time{}, LastError: "", DeliveredAt: at,
		})
		if recordErr != nil {
			t.Fatalf("Record at %s: %v", at, recordErr)
		}

		return
	}

	t.Fatalf("Claim at %s returned no delivery %s", at, d.ID)
}

// checkDeliveryAtLimit checks the document of a delivery that has no manual
// redeliveries left.
func (f fixture) checkDeliveryAtLimit(t *testing.T, sub subscriptionWire, d notify.Delivery) {
	t.Helper()

	history := decode[historyWire](t, f.do(t, get("admin", subscriptionsBase+"/"+sub.ID+"/deliveries")))

	for i := range history.Deliveries {
		got := history.Deliveries[i]
		if got.ID != d.ID {
			continue
		}

		if got.RedeliveriesRemaining != 0 {
			t.Errorf("redeliveriesRemaining = %d, want 0", got.RedeliveriesRemaining)
		}

		if got.RedeliveryLimit != notify.MaxAttempts {
			t.Errorf("redeliveryLimit = %d, want %d", got.RedeliveryLimit, notify.MaxAttempts)
		}

		if got.RedeliverableAt != nil {
			t.Errorf("redeliverableAt = %s, want none at the limit", got.RedeliverableAt)
		}

		return
	}

	t.Fatalf("history holds no delivery %s", d.ID)
}

func TestSubscriptionWritesAreIdempotent(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	sink := f.makeWebhook(t)

	body := `{"sink":"` + sink.ID + `"}`
	first := f.do(t, keyed(send("admin", http.MethodPost, subscriptionsBase, body), "create-1"))
	again := f.do(t, keyed(send("admin", http.MethodPost, subscriptionsBase, body), "create-1"))

	wantCode(t, "first create", first, http.StatusCreated)
	wantCode(t, "replayed create", again, http.StatusCreated)

	if first.body != again.body {
		t.Errorf("replay body %q differs from %q", again.body, first.body)
	}

	if got := decode[subscriptionListWire](t, f.do(t, get("admin", subscriptionsBase))).Subscriptions; len(got) != 1 {
		t.Errorf("list holds %d subscriptions after a replay, want 1", len(got))
	}

	sub := decode[subscriptionWire](t, first)
	done := f.seedDelivery(t, "acme", sub, notify.DeliveryDone)
	f.clock.Set(f.clock.Now().Add(notify.RetryWait(1)))
	target := deliveriesBase + "/" + done.ID + "/redeliver"

	for range 2 {
		wantCode(t, "keyed redeliver", f.do(t, keyed(send("admin", http.MethodPost, target, ""), "redeliver-1")),
			http.StatusOK)
	}

	entries := f.subscriptionEntries(t)
	actions := make([]string, 0, len(entries))

	for _, e := range entries {
		actions = append(actions, e.Action)
	}

	if want := []string{"subscription:create", "delivery:redeliver"}; !slices.Equal(actions, want) {
		t.Errorf("audit actions = %v, want %v: a replay writes no second entry", actions, want)
	}
}

func TestSubscriptionWritesAreAudited(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	sub := f.makeSubscription(t)
	done := f.seedDelivery(t, "acme", sub, notify.DeliveryDone)
	f.clock.Set(f.clock.Now().Add(notify.RetryWait(1)))

	wantCode(t, "replace", f.do(t, send("admin", http.MethodPut, subscriptionsBase+"/"+sub.ID,
		`{"version":1,"sink":"`+sub.Sink+`","state":"active","filter":{"types":["lock.*"]}}`)), http.StatusOK)
	again := f.do(t, send("admin", http.MethodPost, deliveriesBase+"/"+done.ID+"/redeliver", ""))
	wantCode(t, "redeliver", again, http.StatusOK)

	wantCode(t, "delete", f.do(t, send("admin", http.MethodDelete, subscriptionsBase+"/"+sub.ID, "")),
		http.StatusNoContent)

	want := []struct{ action, id string }{
		{"subscription:create", sub.ID},
		{"subscription:update", sub.ID},
		{"delivery:redeliver", done.ID},
		{"subscription:delete", sub.ID},
	}

	entries := f.subscriptionEntries(t)
	if len(entries) != len(want) {
		t.Fatalf("audit holds %d entries, want %d: %+v", len(entries), len(want), entries)
	}

	for i, e := range entries {
		if e.Action != want[i].action || e.ObjectID != want[i].id || e.Subject != "admin" ||
			e.Outcome != audit.OutcomeSuccess || e.Namespace != "acme" {
			t.Errorf("entry %d = %+v, want %+v by admin", i, e, want[i])
		}

		if strings.Contains(fmt.Sprint(e), "lock.*") {
			t.Errorf("entry %d holds the text of the filter", i)
		}
	}
}
