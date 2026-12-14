package notifications_test

import (
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/notify"
)

// storedSubscriptions returns the subscriptions of acme as the store keeps
// them, with the creator that the dispatcher reads.
func (f fixture) storedSubscriptions(t *testing.T) []notify.Subscription {
	t.Helper()

	port, ok := f.store.NotificationSinks().(notify.Subscriptions)
	if !ok {
		t.Fatal("the sink store is not a notify.Subscriptions")
	}

	subs, err := port.Subscriptions(t.Context(), f.scope(t))
	if err != nil {
		t.Fatalf("Subscriptions: %v", err)
	}

	return subs
}

// TestSubscriptionKeepsTheStableIDOfItsCreator proves that a create and a
// replace store the stable ID of the principal record of the caller, never the
// subject, and that the answers, the list and the read still show the subject.
// The dispatcher reads the creator by its stable ID, so a subject in the store
// would never match a principal. Layer: the handler. Remove the PrincipalID of
// subscriptionWriter and this test fails.
func TestSubscriptionKeepsTheStableIDOfItsCreator(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	made := f.makeSubscription(t)

	if made.CreatedBy != "admin" {
		t.Errorf("created answer createdBy = %q, want the subject admin", made.CreatedBy)
	}

	subs := f.storedSubscriptions(t)
	if len(subs) != 1 || subs[0].CreatedBy != principalIDOf("admin") {
		t.Fatalf("stored subscriptions = %+v, want one with the creator %q", subs, principalIDOf("admin"))
	}

	// A replace by another stored principal moves the creator to that ID.
	body := `{"version":1,"sink":"` + made.Sink + `","state":"suspended"}`
	replaced := f.do(t, send("manageonly", http.MethodPut, subscriptionsBase+"/"+made.ID, body))
	wantCode(t, "replace", replaced, http.StatusOK)

	if got := decode[subscriptionWire](t, replaced); got.CreatedBy != "manageonly" {
		t.Errorf("replaced answer createdBy = %q, want the subject manageonly", got.CreatedBy)
	}

	subs = f.storedSubscriptions(t)
	if len(subs) != 1 || subs[0].CreatedBy != principalIDOf("manageonly") {
		t.Fatalf("stored subscriptions after the replace = %+v, want the creator %q",
			subs, principalIDOf("manageonly"))
	}

	read := decode[subscriptionWire](t, f.do(t, get("admin", subscriptionsBase+"/"+made.ID)))
	listed := decode[subscriptionListWire](t, f.do(t, get("admin", subscriptionsBase))).Subscriptions

	if read.CreatedBy != "manageonly" || len(listed) != 1 || listed[0].CreatedBy != "manageonly" {
		t.Errorf("read createdBy = %q, list = %+v, want the subject manageonly", read.CreatedBy, listed)
	}
}

// TestSubscriptionWriterNeedsAStoredPrincipal proves that a caller with the
// grants and no stored principal record, as the bootstrap administrator has
// none, is refused on create and on replace with a denial entry, and stores
// nothing. Layer: the handler. Remove the refusal of subscriptionWriter and the
// create succeeds with no creator that the dispatcher could read.
func TestSubscriptionWriterNeedsAStoredPrincipal(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	made := f.makeSubscription(t)
	sink := made.Sink

	callers := []string{"norecord", "disabled"}

	for _, caller := range callers {
		for name, req := range map[string]request{
			"create": send(caller, http.MethodPost, subscriptionsBase, `{"sink":"`+sink+`"}`),
			"replace": send(caller, http.MethodPut, subscriptionsBase+"/"+made.ID,
				`{"version":1,"sink":"`+sink+`","state":"suspended"}`),
		} {
			got := f.do(t, req)
			wantCode(t, caller+" "+name, got, http.StatusForbidden)

			if strings.Contains(got.body, "prn-") {
				t.Errorf("%s %s answer holds a principal ID: %s", caller, name, got.body)
			}
		}
	}

	subs := f.storedSubscriptions(t)
	if len(subs) != 1 || subs[0].CreatedBy != principalIDOf("admin") ||
		subs[0].State != notify.SubscriptionStateActive {
		t.Fatalf("stored subscriptions = %+v, want the one of admin, active and unchanged", subs)
	}

	denied := map[string]int{}

	for _, e := range f.entries(t) {
		if e.Outcome == audit.OutcomeDenied {
			denied[e.Subject]++
		}
	}

	for _, caller := range callers {
		if denied[caller] == 0 {
			t.Errorf("no denied entry for the caller %q", caller)
		}
	}
}
