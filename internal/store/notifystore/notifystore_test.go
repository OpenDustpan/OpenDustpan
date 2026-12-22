package notifystore_test

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/notifystore"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/notify"
)

func goodNotification() notifystore.NotificationRow {
	return notifystore.NotificationRow{
		Scope: "ns-shop", ScopeName: "shop", Sequence: 1, ID: "ntf-1", Type: string(notify.JobFailed),
		Object:   "opentofu:shop/network",
		ObjectID: "u-1", Subject: "alice", Agent: "", Severity: int64(notify.SeverityWarning), Summary: "Failed.",
		Links:      `[{"title":"Run","url":"https://console.example.com/run","kind":"console"}]`,
		Attributes: `{"job":"job-1"}`, Recipients: `[{"admins":true}]`, DedupeKey: "job-1/failed",
		AtMs: time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC).UnixMilli(),
	}
}

func TestNotificationRoundTrip(t *testing.T) {
	t.Parallel()

	want := goodNotification()

	n, err := notifystore.Notification(want)
	if err != nil {
		t.Fatalf("Notification: %v", err)
	}

	got, err := notifystore.EncodeNotification(n, want.Sequence)
	if err != nil {
		t.Fatalf("EncodeNotification: %v", err)
	}

	if got != want {
		t.Fatalf("round trip = %+v, want %+v", got, want)
	}
}

// TestStoredRowsAreUntrusted gives each reader a row that a restore or another
// version could have written, as if every other check had failed.
func TestStoredRowsAreUntrusted(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		change func(r *notifystore.NotificationRow)
	}{
		{"a list that does not decode", func(r *notifystore.NotificationRow) { r.Links = `{` }},
		{"a link with a scheme that is not http", func(r *notifystore.NotificationRow) {
			r.Links = `[{"title":"x","url":"javascript:alert(1)","kind":"console"}]`
		}},
		{"an unknown type", func(r *notifystore.NotificationRow) { r.Type = "nope" }},
		{"no dedupe key", func(r *notifystore.NotificationRow) { r.DedupeKey = "" }},
		{"an unknown severity", func(r *notifystore.NotificationRow) { r.Severity = 9 }},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := goodNotification()
			tc.change(&r)

			if _, err := notifystore.Notification(r); !errors.Is(err, notifystore.ErrCorrupt) {
				t.Fatalf("Notification = %v, want ErrCorrupt", err)
			}
		})
	}

	subs := []notifystore.SubscriptionRow{
		{
			ID:          "sub-1",
			Scope:       "ns-shop",
			ScopeName:   "shop",
			SinkID:      "snk-1",
			Types:       `["nope.*"]`,
			Objects:     `[]`,
			Tools:       `[]`,
			MinSeverity: 0,
			State:       "active",
			Reason:      "",
			CreatedBy:   "alice",
			Version:     1,
		},
		{
			ID: "sub-1", Scope: "ns-shop", ScopeName: "shop", SinkID: "snk-1", Types: `[]`, Objects: `[]`, Tools: `[]`,
			MinSeverity: 0, State: "active", Reason: "", CreatedBy: "alice", Version: 0,
		},
		{
			ID: "sub-1", Scope: "ns-shop", ScopeName: "shop", SinkID: "snk-1", Types: `[]`, Objects: `[]`, Tools: `[]`,
			MinSeverity: 0, State: "weird", Reason: "", CreatedBy: "alice", Version: 1,
		},
	}

	for _, r := range subs {
		if _, err := notifystore.Subscription(r); !errors.Is(err, notifystore.ErrCorrupt) {
			t.Fatalf("Subscription(%+v) = %v, want ErrCorrupt", r, err)
		}
	}

	d := notifystore.DeliveryRow{
		ID:             "dlv-1",
		Scope:          "ns-shop",
		ScopeName:      "shop",
		NotificationID: "ntf-1",
		SubscriptionID: "sub-1",
		SinkID:         "snk-1",
		Contact:        "",
		Principal:      "alice",
		State:          "pending",
		Attempts:       0,
		CreatedAtMs:    1,
		Redeliveries:   0,
		NextAtMs:       1,
		LastError:      "dial tcp 10.0.0.1: refused",
		DeliveredAtMs:  0,
		Owner:          "",
		LeaseUntilMs:   0,
		Version:        1,
	}

	if _, err := notifystore.Delivery(d); !errors.Is(err, notifystore.ErrCorrupt) {
		t.Fatalf("Delivery with the text of a network error = %v, want ErrCorrupt", err)
	}

	d.LastError, d.CreatedAtMs = "", 0

	if _, err := notifystore.Delivery(d); !errors.Is(err, notifystore.ErrCorrupt) {
		t.Fatalf("Delivery with no creation time = %v, want ErrCorrupt", err)
	}
}

// TestDeliveryStoppedWithNoTimeIsCorrupt gives the reader a stopped row with
// delivered_at_ms 0, as if every other check had failed.
func TestDeliveryStoppedWithNoTimeIsCorrupt(t *testing.T) {
	t.Parallel()

	for _, state := range []notify.DeliveryState{notify.DeliveryDone, notify.DeliveryAbandoned, notify.DeliverySkipped} {
		t.Run(string(state), func(t *testing.T) {
			t.Parallel()

			d := notifystore.DeliveryRow{
				ID: "dlv-1", Scope: "ns-shop", ScopeName: "shop", NotificationID: "ntf-1", SubscriptionID: "sub-1",
				SinkID:  "snk-1",
				Contact: "", Principal: "alice", State: string(state), Attempts: 1, CreatedAtMs: 1, Redeliveries: 0,
				NextAtMs: 1, LastError: "", DeliveredAtMs: 0, Owner: "", LeaseUntilMs: 0, Version: 1,
			}

			if _, err := notifystore.Delivery(d); !errors.Is(err, notifystore.ErrCorrupt) {
				t.Fatalf("Delivery %s with delivered_at_ms 0 = %v, want ErrCorrupt", state, err)
			}

			d.DeliveredAtMs = 2

			if _, err := notifystore.Delivery(d); err != nil {
				t.Fatalf("Delivery %s with a time = %v, want nil", state, err)
			}
		})
	}
}

// TestFenceDenial checks the denial entry of a refused write with and
// without an audit entry: with one, it names the actor and the action of the
// write; with none, it names the server and the store write. Remove the
// fallback to the server and the write with no entry has no actor.
func TestFenceDenial(t *testing.T) {
	t.Parallel()

	scope := notify.NewNamespaceScope("ns-shop", "shop")
	at := time.UnixMilli(1)
	e := notifystore.FenceDenial(at, scope, nil)
	e.Subject, e.Action, e.Object, e.ObjectID = "alice", "sink:delete", "sink", "snk-1"
	notifications := notify.NotificationsObject(scope)

	cases := []struct {
		name                        string
		entry                       *audit.Entry
		subject, action, obj, objID string
	}{
		{"the write has an entry", &e, "alice", "sink:delete", "sink", "snk-1"},
		{"a write of the server", nil, history.ServerSubject, notify.ActionStoreWrite, notifications, ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := notifystore.FenceDenial(at, scope, tc.entry)
			if got.Subject != tc.subject || got.Action != tc.action || got.Object != tc.obj ||
				got.ObjectID != tc.objID || got.Namespace != "shop" || got.Reason != notify.ReasonFenceMismatch ||
				got.Outcome != audit.OutcomeDenied {
				t.Fatalf("FenceDenial = %+v, want %s %s %s", got, tc.subject, tc.action, tc.obj)
			}
		})
	}
}

// goodSubscriptionRow returns a stored subscription row that decodes.
func goodSubscriptionRow() notifystore.SubscriptionRow {
	return notifystore.SubscriptionRow{
		ID: "sub-1", Scope: "ns-shop", ScopeName: "shop", SinkID: "snk-1", Types: `[]`,
		Objects: `[{"kind":"unit","id":"ws-network1","reference":"opentofu:shop/network"},` +
			`{"kind":"collection","id":"col-core1","reference":"shop/core"},{"kind":"settings","id":"","reference":""}]`,
		Tools: `["pulumi"]`, MinSeverity: 0, State: "active", Reason: "", CreatedBy: "prn-alice", Version: 1,
	}
}

// TestStoredFilterEntriesAreUntrusted is the hostile table of the codec: a
// row that a backup, a restore or another version wrote is ErrCorrupt when an
// entry has a name in place of a stable ID, no ID, an unknown kind or an
// unknown tool. The codec fails closed.
func TestStoredFilterEntriesAreUntrusted(t *testing.T) {
	t.Parallel()

	if _, err := notifystore.Subscription(goodSubscriptionRow()); err != nil {
		t.Fatalf("Subscription(good row) = %v, want nil", err)
	}

	tests := []struct {
		name    string
		objects string
		tools   string
	}{
		{"the old text form", `["opentofu:shop/network"]`, `[]`},
		{"a pattern", `["opentofu:shop/*"]`, `[]`},
		{"an entry with a name", `[{"kind":"unit","id":"network","reference":""}]`, `[]`},
		{"an entry with a reference as its ID", `[{"kind":"unit","id":"opentofu:shop/network","reference":""}]`, `[]`},
		{"an entry with no ID", `[{"kind":"unit","id":"","reference":"opentofu:shop/network"}]`, `[]`},
		{"an entry with a hidden character", `[{"kind":"unit","id":"ws-a\u0000b","reference":""}]`, `[]`},
		{"a reference with a line break", `[{"kind":"unit","id":"ws-a1","reference":"a\nb"}]`, `[]`},
		{"an unknown kind", `[{"kind":"tool","id":"opentofu","reference":""}]`, `[]`},
		{"an unknown field", `[{"kind":"unit","id":"ws-a1","reference":"","pattern":"*"}]`, `[]`},
		{"a collection ID as a unit", `[{"kind":"unit","id":"col-core1","reference":""}]`, `[]`},
		{
			"an entry twice",
			`[{"kind":"unit","id":"ws-a1","reference":""},{"kind":"unit","id":"ws-a1","reference":""}]`,
			`[]`,
		},
		{"an unknown tool", `[]`, `["terraform"]`},
		{"tools that do not decode", `[]`, `{`},
		{"objects that do not decode", `{`, `[]`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := goodSubscriptionRow()
			r.Objects, r.Tools = tc.objects, tc.tools

			if _, err := notifystore.Subscription(r); !errors.Is(err, notifystore.ErrCorrupt) {
				t.Fatalf("Subscription = %v, want ErrCorrupt", err)
			}
		})
	}
}

// TestFilterUnitRowsAreUntrusted is the removal test of the checks of
// notifystore.FilterUnit: a row of another ID, of an unknown tool or with a
// collection ID of another grammar never decides a match.
func TestFilterUnitRowsAreUntrusted(t *testing.T) {
	t.Parallel()

	good := notifystore.FilterUnitRow{
		Namespace: "shop", Tool: "opentofu", Name: "network", UnitID: "ws-a1", CollectionID: "col-c1",
	}
	if _, err := notifystore.FilterUnit("ws-a1", good); err != nil {
		t.Fatalf("FilterUnit(good row) = %v, want nil", err)
	}

	for _, change := range []func(r *notifystore.FilterUnitRow){
		func(r *notifystore.FilterUnitRow) { r.UnitID = "ws-a2" },
		func(r *notifystore.FilterUnitRow) { r.Tool = "terraform" },
		func(r *notifystore.FilterUnitRow) { r.CollectionID = "core" },
	} {
		r := good
		change(&r)

		if _, err := notifystore.FilterUnit("ws-a1", r); !errors.Is(err, notifystore.ErrCorrupt) {
			t.Errorf("FilterUnit(%+v) = %v, want ErrCorrupt", r, err)
		}
	}
}

// TestFilterLookupRefusesNames is the removal test of notifystore.FilterLookup:
// a name, a reference or a pattern never reaches the query, and the server
// scope has no units.
func TestFilterLookupRefusesNames(t *testing.T) {
	t.Parallel()

	scope := notify.NewNamespaceScope("ns-shop", "shop")

	for _, id := range []string{"network", "opentofu:shop/network", "opentofu:shop/*", "", "ws-a\nb"} {
		if err := notifystore.FilterLookup(scope, id, notify.ValidUnitID); !errors.Is(err, notify.ErrNotFound) {
			t.Errorf("FilterLookup(%q) = %v, want notify.ErrNotFound", id, err)
		}
	}

	if err := notifystore.FilterLookup(scope, "ws-a1", notify.ValidUnitID); err != nil {
		t.Errorf("FilterLookup(ws-a1) = %v, want nil", err)
	}

	if err := notifystore.FilterLookup(notify.ServerScope(), "ws-a1", notify.ValidUnitID); !errors.Is(err,
		notify.ErrInvalid) {
		t.Errorf("FilterLookup(server scope) = %v, want notify.ErrInvalid", err)
	}
}
