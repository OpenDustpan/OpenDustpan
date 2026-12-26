// Package notifytest is the conformance suite for notify.Outbox,
// notify.Subscriptions and notify.Deliveries implementations. Every store
// adapter runs it:
//
//	func TestNotifyConformance(t *testing.T) {
//		t.Parallel()
//		notifytest.Run(t, func(t *testing.T) notifytest.Harness { return newHarness(t) })
//	}
//
// A reference adapter in memory, in the tests of this package, runs the
// suite, so each case runs before the first SQL adapter. RunContacts is the
// suite of notify.Contacts, which the identity package runs; a reference
// adapter in memory runs it here too. RunSender is the suite of notify.Sender,
// which each sender adapter runs against a test receiver.
package notifytest

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/fakecred"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
)

// Harness is one fresh, empty database for one case. Objects and Units are
// for RunFilterObjects only: Run does not read them, and they can be nil.
// Units makes the units and the collections in the database of Objects. Sinks
// reads the sealed secret items of the sinks that Subscriptions writes.
type Harness struct {
	Outbox        notify.Outbox
	Subscriptions notify.Subscriptions
	Sinks         notify.SinkStore
	Deliveries    notify.Deliveries
	Domain        Domain
	Objects       notify.FilterObjects
	Units         filterUnitStore
}

// Domain makes the rows that notifications need and that other ports own,
// and reads the audit entries that the stores append.
type Domain interface {
	// CreateNamespace creates the namespace name and returns its fence. The
	// namespace ID is namespace.ID("ns-" + name), so the suite builds the
	// scope of a name without a second read. An implementation with a
	// random ID would hide the ID-keyed rows that this suite checks. An
	// existing namespace keeps its row and its ID.
	CreateNamespace(ctx context.Context, name namespace.Name) (namespace.Fence, error)
	// RemakeNamespace deletes the namespace row name, keeps its rows, and
	// creates a new namespace with the same name and a new ID, as a delete
	// and a create do. It returns the new namespace.
	RemakeNamespace(ctx context.Context, name namespace.Name) (namespace.Namespace, error)
	// BumpFence increments the failover version of the namespace of fence.
	BumpFence(ctx context.Context, fence namespace.Fence) (namespace.Fence, error)
	// AuditEntries returns the audit entries of scope, in append order.
	AuditEntries(ctx context.Context, scope namespace.Name) ([]audit.Entry, error)
}

// Factory returns a fresh harness for one case.
type Factory func(t *testing.T) Harness

// Run executes the conformance suite against harnesses from newHarness.
func Run(t *testing.T, newHarness Factory) {
	t.Helper()

	cases := []struct {
		name string
		run  func(t *testing.T, h Harness)
	}{
		{"each scope has its own increasing sequence", testAppendAfter},
		{"append skips a repeated dedupe key of a scope", testAppendDedupe},
		{"append refuses an invalid notification and two scopes", testAppendInvalid},
		{"a cursor moves only from where it is", testCursor},
		{"a sink in use cannot be deleted", testSinkInUse},
		{"a subscription names a sink of its scope", testSubscriptionScope},
		{"a second put on an older version is ErrConflict", testSubscriptionConflict},
		{"a row of the server scope takes the zero fence only", testServerScope},
		{"enqueue skips a delivery that exists", testEnqueueOnce},
		{"enqueue refuses a delivery that was routed before a change", testEnqueueAfterChange},
		{"enqueue stores a delivery that was routed before a rotation", testEnqueueAfterRotation},
		{"enqueue stores the delivery of a deleted subscription", testEnqueueDeletedSubscription},
		{"enqueue and a new URL at the same time leave nothing pending", testEnqueueDuringSinkChange},
		{"claim takes due deliveries once until the lease passes", testClaim},
		{"record after a later claim is ErrConflict", testRecordConflict},
		{"the holder of a claim reads its sink", testReadClaim},
		{"read claim refuses all but the live claim of the scope", testReadClaimRefuses},
		{"a claim reads nothing when its subscription no longer sends it", testReadClaimStopped},
		{"a claim whose sink is gone is ErrPermanent", testReadClaimNoSink},
		{"the stored delivery names the sink of a claim", testReadClaimStoredSink},
		{"a new URL skips a delivery whose subscription moved away and back", testSinkChangeSkipsMoved},
		{"a recorded delivery has no claim to read", testReadClaimAfterRecord},
		{"a claim from before a new URL reads nothing", testReadClaimAfterSinkChange},
		{"a read of a claim during a rotation has one version", testReadClaimDuringRotation},
		{"redeliver makes a delivery pending again", testRedeliver},
		{"redeliver takes the sink of the audit entry from the store", testRedeliverEntry},
		{"redeliver waits after a delivery stops", testRedeliverWait},
		{"redeliver waits after a delivery is abandoned", testRedeliverWaitAbandoned},
		{"record refuses a stopped delivery with no delivered time", testRecordNeedsDeliveredAt},
		{"redeliver stops at its limit", testRedeliverLimit},
		{"redeliver follows the retry schedule", testRedeliverSchedule},
		{"redeliver counts manual redeliveries only", testRedeliveriesCount},
		{"append refuses a repeated notification ID", testAppendRepeatedID},
		{"enqueue refuses a repeated or invalid delivery", testEnqueueID},
		{"history shows only the deliveries of its scope", testHistoryScope},
		{"history pages by the keyset cursor", testHistoryCursor},
		{"history counts the deliveries at or before a cursor", testHistoryCountBefore},
		{"a retry between two pages of the history skips and repeats no delivery", testHistoryRetryBetweenPages},
		{"record needs a live claim and changes only the result", testRecordClaim},
		{"redeliver of a pending delivery is ErrConflict", testRedeliverPending},
		{"put subscription refuses an invalid subscription", testSubscriptionValidate},
		{"an audit entry of another scope changes nothing", testEntryScope},
		{"each put of a subscription makes its subject the creator", testSubscriptionCreator},
		{"a change of the target or the secrets of a sink suspends its subscriptions", testSinkChangeSuspends},
		{"a put of a subscription read before a sink change does not undo the suspend", testSinkChangeRace},
		{"a sink change skips the pending deliveries of its subscriptions", testSinkChangeSkipsPending},
		{"a rotation of the signing keys keeps the subscriptions and their deliveries", testKeyRotationKeepsSending},
		{"a change of a signing key tells the administrators", testSigningKeyNotice},
		{"a new URL and a new signing key together suspend and skip", testKeyAndURLChangeSuspends},
		{"a new access token of a chat sink suspends and skips", testChatTokenChangeSuspends},
		{"redeliver refuses a delivery that its subscription no longer sends", testRedeliverAfterSinkChange},
		{"a sink change appends one notice for each subscription it suspends", testSinkChangeNotices},
		{"a ref of a sink names one value for good", testSinkSecretRefs},
		{"the store keeps only values sealed for the sink", testSinkSecretsSealed},
		{"concurrent appends make one gap-free sequence", testConcurrentAppend},
		{"concurrent token warnings have one sequence", testConcurrentWarning},
		{"concurrent moves of one cursor have one winner", testConcurrentCursor},
		{"concurrent writes with an audit entry all succeed", testConcurrentEntries},
		{"refused writes next to writes with an entry lose nothing", testConcurrentRefusals},
		{"an audited write in a missing namespace is not found", testEntryOfMissingNamespace},
		{"concurrent claims never take one delivery twice", testConcurrentClaim},
		{"concurrent redelivers at the last redelivery: exactly one wins", testConcurrentRedeliver},
		{"enqueue refuses a delivery that names a row of another scope", testEnqueueReferences},
		{"a row of another scope answers like a row that does not exist", testNotFoundIsUniform},
		{"a new subscription with a version above 0 is ErrConflict", testSubscriptionNewVersion},
		{"a put over a subscription of another scope is ErrNotFound", testSubscriptionOtherScope},
		{"a namespace made again gets no notification rows", testNamespaceMadeAgain},
		{"a namespace made again gets no sink refs and no sink secrets", testRemadeNamespaceHasNoSinkRefs},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.run(t, newHarness(t))
		})
	}

	runFences(t, newHarness)
}

const (
	shop  = namespace.Name("shop")
	other = namespace.Name("other")
	owner = "instance-1"
	lease = time.Minute
)

// scopeFor returns the scope of the namespace name. The suite's Domain
// creates each namespace with the ID namespace.ID("ns-" + name), so the
// helper builds the scope without a read. The installation scope has its
// own value.
func scopeFor(name namespace.Name) notify.Scope {
	if name == audit.ServerScope {
		return notify.ServerScope()
	}

	return notify.NewNamespaceScope(namespace.ID("ns-"+name.String()), name)
}

// scopeOfShop and scopeOfOther return the scopes of the two namespaces of
// the suite.
func scopeOfShop() notify.Scope { return scopeFor(shop) }

func scopeOfOther() notify.Scope { return scopeFor(other) }

func now() time.Time { return time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC) }

// entry returns a valid audit entry of the kind change.
func entry(scope namespace.Name) audit.Entry {
	return audit.Entry{
		At:            now(),
		Namespace:     scope,
		Subject:       "alice",
		IDPSubject:    "",
		TokenID:       "",
		Action:        "namespace:manage-notifications",
		Object:        scope.String(),
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "192.0.2.1",
		UserAgent:     "suite",
		Channel:       audit.ChannelAPI,
		Kind:          audit.KindChange,
		Outcome:       audit.OutcomeSuccess,
		RequestID:     "req-suite",
		ObjectID:      "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		Reason:        "",
		PrincipalKind: "",
		JobID:         "",
		Origin:        nil,
	}
}

// manageBy returns the audit entry of a change of the principal subject to
// the notifications of the namespace shop.
func manageBy(subject string) audit.Entry {
	e := manage()
	e.Subject = subject

	return e
}

// manage returns the audit entry of a change to the notifications of the
// namespace shop.
func manage() audit.Entry { return entry(shop) }

func zeroFence() namespace.Fence { return namespace.Fence{Namespace: "", FailoverVersion: 0} }

func setup(t *testing.T, h Harness) namespace.Fence {
	t.Helper()

	fence, err := h.Domain.CreateNamespace(t.Context(), shop)
	if err != nil {
		t.Fatalf("CreateNamespace: %v", err)
	}

	return fence
}

func sample(id string, scope namespace.Name) notify.Notification {
	return notify.Notification{
		ID:         id,
		Type:       notify.JobFailed,
		Scope:      scopeFor(scope),
		Object:     "opentofu:" + scope.String() + "/network",
		ObjectID:   "u-1",
		Subject:    "alice",
		Agent:      "",
		Severity:   notify.SeverityWarning,
		Summary:    "The apply of network failed.",
		Links:      nil,
		Attributes: nil,
		Recipients: nil,
		DedupeKey:  id,
		At:         now(),
		Sequence:   0,
	}
}

func sink(id string, scope namespace.Name) notify.Sink {
	return notify.Sink{
		ID:         id,
		Scope:      scopeFor(scope),
		Kind:       notify.SinkWebhook,
		Name:       "Ops",
		Platform:   "",
		Target:     "hooks.example.com",
		SecretRefs: []string{"itm-" + id + "-url", "itm-" + id},
		CreatedBy:  "alice",
		Version:    0,
	}
}

func subscription(sinkID string) notify.Subscription { return subscriptionIn(shop, sinkID) }

func subscriptionIn(scope namespace.Name, sinkID string) notify.Subscription {
	return notify.Subscription{
		ID: "sub-1", Scope: scopeFor(scope), Sink: sinkID,
		Filter: notify.Filter{Types: []string{"job.*"}, Objects: nil, Tools: nil, MinSeverity: 0},
		State:  notify.SubscriptionStateActive, Reason: "", CreatedBy: creatorID("alice"), Version: 0,
	}
}

// delivery returns a new pending delivery of the subscription sub-1 in shop.
// Its creation time and its next time are both next.
func delivery(id, ntf string, next time.Time) notify.Delivery { return deliveryIn(shop, id, ntf, next) }

func deliveryIn(scope namespace.Name, id, ntf string, next time.Time) notify.Delivery {
	return notify.Delivery{
		ID:           id,
		Notification: ntf,
		Scope:        scopeFor(scope),
		Subscription: "sub-1",
		Sink:         "snk-1",
		Contact:      "",
		Principal:    creatorID("alice"),
		State:        notify.DeliveryPending,
		Attempts:     0,
		CreatedAt:    next,
		Redeliveries: 0,
		NextAt:       next,
		LastError:    "",
		DeliveredAt:  time.Time{},
		Owner:        "",
		LeaseUntil:   time.Time{},
		Version:      0,
	}
}

func putSink(t *testing.T, h Harness, fence namespace.Fence) {
	t.Helper()

	s := sink("snk-1", shop)
	if err := h.Subscriptions.PutSink(t.Context(), s, fresh(t.Context(), s), fence, manage()); err != nil {
		t.Fatalf("PutSink: %v", err)
	}
}

func subscribe(t *testing.T, h Harness, fence namespace.Fence) {
	t.Helper()
	putSink(t, h, fence)

	err := h.Subscriptions.PutSubscription(t.Context(), subscription("snk-1"), fence, manage())
	if err != nil {
		t.Fatalf("PutSubscription: %v", err)
	}
}

// routedFor returns the stored subscriptions of scope, as a route reads them.
func routedFor(t *testing.T, h Harness, scope notify.Scope) []notify.Subscription {
	t.Helper()

	subs, err := h.Subscriptions.Subscriptions(t.Context(), scope)
	if err != nil {
		t.Fatalf("Subscriptions: %v", err)
	}

	return subs
}

func enqueue(t *testing.T, h Harness, fence namespace.Fence, ds ...notify.Delivery) {
	t.Helper()

	if len(ds) == 0 {
		t.Fatal("enqueue needs a delivery")
	}

	if err := h.Deliveries.Enqueue(t.Context(), fence, ds, routedFor(t, h, ds[0].Scope)); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
}

func claim(t *testing.T, h Harness, fence namespace.Fence, at time.Time, limit int) []notify.Delivery {
	t.Helper()

	got, err := h.Deliveries.Claim(t.Context(), fence, claimAt(at, limit))
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}

	return got
}

func move(from, to int64) notify.CursorMove { return moveIn(shop, from, to) }

func moveIn(scope namespace.Name, from, to int64) notify.CursorMove {
	return notify.CursorMove{Name: "dispatch", Scope: scopeFor(scope), From: from, To: to}
}

func claimAt(at time.Time, limit int) notify.ClaimRequest { return claimIn(shop, at, limit) }

func claimIn(scope namespace.Name, at time.Time, limit int) notify.ClaimRequest {
	return notify.ClaimRequest{Scope: scopeFor(scope), Owner: owner, Now: at, Lease: lease, Limit: limit}
}

// attempt returns the result of an attempt of the claimed delivery d at
// the time at: delivered at its first attempt.
func attempt(d notify.Delivery, at time.Time) notify.Attempt {
	return notify.Attempt{
		ID: d.ID, Owner: d.Owner, Version: d.Version, Now: at, State: notify.DeliveryDone, Attempts: 1,
		NextAt: time.Time{}, LastError: "", DeliveredAt: at,
	}
}

func history(t *testing.T, h Harness, scope namespace.Name) []notify.Delivery {
	t.Helper()

	got, err := h.Deliveries.History(t.Context(), scopeFor(scope), "sub-1", nil, 10)
	if err != nil {
		t.Fatalf("History: %v", err)
	}

	return got
}

func ids(ds []notify.Delivery) string {
	out := make([]string, 0, len(ds))
	for i := range ds {
		out = append(out, ds[i].ID)
	}

	return fmt.Sprint(out)
}

func testAppendAfter(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)

	otherFence, err := h.Domain.CreateNamespace(t.Context(), other)
	if err != nil {
		t.Fatalf("CreateNamespace: %v", err)
	}

	for i := range 3 {
		appendOne(t, h, fence, sample(fmt.Sprintf("ntf-%d", i), shop))
	}

	appendOne(t, h, otherFence, sample("ntf-9", other))

	all, err := h.Outbox.After(t.Context(), scopeOfShop(), 0, 10)
	if err != nil || len(all) != 3 || all[0].ID != "ntf-0" || all[2].ID != "ntf-2" {
		t.Fatalf("After(shop, 0) = %d notifications (%v), want ntf-0 to ntf-2", len(all), err)
	}

	if all[0].Sequence >= all[1].Sequence || all[1].Sequence >= all[2].Sequence {
		t.Fatalf("sequences %d, %d, %d do not increase", all[0].Sequence, all[1].Sequence, all[2].Sequence)
	}

	rest, err := h.Outbox.After(t.Context(), scopeOfShop(), all[0].Sequence, 1)
	if err != nil || len(rest) != 1 || rest[0].ID != "ntf-1" {
		t.Fatalf("After(shop, first, 1) = %v (%v), want ntf-1", rest, err)
	}

	checkOtherScope(t, h)
}

// checkOtherScope checks that the scope other holds ntf-9 only, and that
// both scopes have notifications for a new cursor.
func checkOtherScope(t *testing.T, h Harness) {
	t.Helper()

	others, err := h.Outbox.After(t.Context(), scopeOfOther(), 0, 10)
	if err != nil || len(others) != 1 || others[0].ID != "ntf-9" {
		t.Fatalf("After(other, 0) = %v (%v), want ntf-9 only", others, err)
	}

	scopes, err := h.Outbox.Scopes(t.Context(), "dispatch")
	if err != nil || fmt.Sprint(scopes) != "[other shop]" {
		t.Fatalf("Scopes = %v (%v), want [other shop]", scopes, err)
	}
}

func appendOne(t *testing.T, h Harness, fence namespace.Fence, n notify.Notification) {
	t.Helper()

	if err := h.Outbox.Append(t.Context(), fence, []notify.Notification{n}); err != nil {
		t.Fatalf("Append %s: %v", n.ID, err)
	}
}

func testAppendDedupe(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	first, again, repeat := sample("ntf-1", shop), sample("ntf-2", shop), sample("ntf-3", shop)
	again.DedupeKey, repeat.DedupeKey = first.DedupeKey, first.DedupeKey

	if err := h.Outbox.Append(t.Context(), fence, []notify.Notification{first, again}); err != nil {
		t.Fatalf("Append: %v", err)
	}

	if err := h.Outbox.Append(t.Context(), fence, []notify.Notification{repeat}); err != nil {
		t.Fatalf("Append of a repeat: %v", err)
	}

	all, err := h.Outbox.After(t.Context(), scopeOfShop(), 0, 10)
	if err != nil || len(all) != 1 || all[0].ID != "ntf-1" {
		t.Fatalf("After = %+v (%v), want ntf-1 only", all, err)
	}
}

func testAppendInvalid(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	bad := sample("ntf-bad", shop)
	bad.Summary = ""

	cases := []struct {
		name string
		ns   []notify.Notification
	}{
		{"an invalid notification", []notify.Notification{bad}},
		{"two scopes", []notify.Notification{sample("ntf-1", shop), sample("ntf-2", other)}},
	}

	for _, tc := range cases {
		if err := h.Outbox.Append(t.Context(), fence, tc.ns); !errors.Is(err, notify.ErrInvalid) {
			t.Fatalf("Append of %s: err = %v, want ErrInvalid", tc.name, err)
		}
	}

	all, err := h.Outbox.After(t.Context(), scopeOfShop(), 0, 10)
	if err != nil || len(all) != 0 {
		t.Fatalf("After = %d notifications (%v), want none", len(all), err)
	}
}

func testCursor(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	appendOne(t, h, fence, sample("ntf-1", shop))

	all, err := h.Outbox.After(t.Context(), scopeOfShop(), 0, 10)
	if err != nil || len(all) != 1 {
		t.Fatalf("After = %v (%v)", all, err)
	}

	checkCursor(t, h, 0)

	seq := all[0].Sequence
	if err := h.Outbox.MoveCursor(t.Context(), fence, move(0, seq)); err != nil {
		t.Fatalf("MoveCursor: %v", err)
	}

	if err := h.Outbox.MoveCursor(t.Context(), fence, move(0, seq+1)); !errors.Is(err, notify.ErrConflict) {
		t.Fatalf("MoveCursor from 0 again: err = %v, want ErrConflict", err)
	}

	checkCursor(t, h, seq)

	if scopes, err := h.Outbox.Scopes(t.Context(), "dispatch"); err != nil || len(scopes) != 0 {
		t.Fatalf("Scopes after the cursor moved to the end = %v (%v), want none", scopes, err)
	}

	if scopes, err := h.Outbox.Scopes(t.Context(), "audit-hook"); err != nil || fmt.Sprint(scopes) != "[shop]" {
		t.Fatalf("Scopes of another cursor = %v (%v), want [shop]", scopes, err)
	}
}

func checkCursor(t *testing.T, h Harness, want int64) {
	t.Helper()

	if c, err := h.Outbox.Cursor(t.Context(), "dispatch", scopeOfShop()); err != nil || c != want {
		t.Fatalf("Cursor = %d (%v), want %d", c, err, want)
	}
}

func testSinkInUse(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	subscribe(t, h, fence)

	err := h.Subscriptions.DeleteSink(t.Context(), "snk-1", fence, manage())
	if !errors.Is(err, notify.ErrInUse) {
		t.Fatalf("DeleteSink: err = %v, want ErrInUse", err)
	}

	err = h.Subscriptions.DeleteSubscription(t.Context(), "sub-1", fence, manage())
	if err != nil {
		t.Fatalf("DeleteSubscription: %v", err)
	}

	err = h.Subscriptions.DeleteSink(t.Context(), "snk-1", fence, manage())
	if err != nil {
		t.Fatalf("DeleteSink after the subscription: %v", err)
	}

	entries, err := h.Domain.AuditEntries(t.Context(), shop)
	if err != nil || len(entries) != 4 {
		t.Fatalf("audit entries = %d (%v), want 4", len(entries), err)
	}
}

func testSubscriptionScope(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)

	otherFence, err := h.Domain.CreateNamespace(t.Context(), other)
	if err != nil {
		t.Fatalf("CreateNamespace: %v", err)
	}

	err = h.Subscriptions.PutSink(
		t.Context(),
		sink("snk-9", other),
		fresh(t.Context(), sink("snk-9", other)),
		otherFence,
		entry(other),
	)
	if err != nil {
		t.Fatalf("PutSink: %v", err)
	}

	err = h.Subscriptions.PutSubscription(t.Context(), subscription("snk-9"), fence, manage())
	if !errors.Is(err, notify.ErrNotFound) {
		t.Fatalf("PutSubscription with a sink of another scope: err = %v, want ErrNotFound", err)
	}

	moved := sink("snk-9", shop)
	moved.Version = 1

	if err := h.Subscriptions.PutSink(t.Context(), moved, nil, fence, manage()); !errors.Is(err, notify.ErrNotFound) {
		t.Fatalf("PutSink over a sink of another scope: err = %v, want ErrNotFound", err)
	}
}

func testSubscriptionConflict(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	subscribe(t, h, fence)

	s := subscription("snk-1")
	s.Version = 1
	s.Filter.MinSeverity = notify.SeverityCritical

	if err := h.Subscriptions.PutSubscription(t.Context(), s, fence, manage()); err != nil {
		t.Fatalf("PutSubscription: %v", err)
	}

	if err := h.Subscriptions.PutSubscription(t.Context(), s, fence, manage()); !errors.Is(err, notify.ErrConflict) {
		t.Fatalf("second PutSubscription: err = %v, want ErrConflict", err)
	}

	subs, err := h.Subscriptions.Subscriptions(t.Context(), scopeOfShop())
	if err != nil || len(subs) != 1 || subs[0].Filter.MinSeverity != notify.SeverityCritical {
		t.Fatalf("Subscriptions = %+v (%v), want the changed filter", subs, err)
	}
}

func testServerScope(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	s := sink("snk-1", audit.ServerScope)

	serverEntry := entry(audit.ServerScope)

	refused := h.Subscriptions.PutSink(t.Context(), s, fresh(t.Context(), s), fence, serverEntry)
	if !errors.Is(refused, notify.ErrInvalid) {
		t.Fatalf("PutSink in the server scope with a namespace fence: err = %v, want ErrInvalid", refused)
	}

	put := fresh(t.Context(), s)
	if err := h.Subscriptions.PutSink(t.Context(), s, put, zeroFence(), entry(audit.ServerScope)); err != nil {
		t.Fatalf("PutSink in the server scope with the zero fence: %v", err)
	}

	n := sample("ntf-1", audit.ServerScope)
	if err := h.Outbox.Append(t.Context(), zeroFence(), []notify.Notification{n}); err != nil {
		t.Fatalf("Append in the server scope: %v", err)
	}

	if err := h.Subscriptions.DeleteSink(t.Context(), "snk-1", fence, manage()); !errors.Is(err, notify.ErrNotFound) {
		t.Fatalf("DeleteSink of a server sink with a namespace fence: err = %v, want ErrNotFound", err)
	}

	sinks, err := h.Subscriptions.Sinks(t.Context(), notify.ServerScope())
	if err != nil || len(sinks) != 1 {
		t.Fatalf("Sinks(@server) = %v (%v), want one", sinks, err)
	}
}

func testEnqueueOnce(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	enqueue(t, h, fence, delivery("dlv-1", "ntf-1", now()))
	enqueue(t, h, fence, delivery("dlv-2", "ntf-1", now()))

	if got := claim(t, h, fence, now(), 10); ids(got) != "[dlv-1]" {
		t.Fatalf("Claim = %s, want [dlv-1]", ids(got))
	}

	stray := delivery("dlv-3", "ntf-2", now())
	stray.Scope = scopeOfOther()

	mixed := []notify.Delivery{delivery("dlv-4", "ntf-3", now()), stray}
	if err := h.Deliveries.Enqueue(t.Context(), fence, mixed, nil); !errors.Is(err, notify.ErrInvalid) {
		t.Fatalf("Enqueue of two scopes: err = %v, want ErrInvalid", err)
	}
}

func testClaim(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	enqueue(t, h, fence,
		delivery("dlv-1", "ntf-1", now().Add(-time.Minute)),
		delivery("dlv-2", "ntf-2", now().Add(-time.Hour)),
		delivery("dlv-3", "ntf-3", now().Add(time.Hour)))

	if scopes, err := h.Deliveries.DueScopes(t.Context(), now()); err != nil || fmt.Sprint(scopes) != "[shop]" {
		t.Fatalf("DueScopes = %v (%v), want [shop]", scopes, err)
	}

	got := claim(t, h, fence, now(), 10)
	if ids(got) != "[dlv-2 dlv-1]" || got[0].Owner != owner || !got[0].LeaseUntil.Equal(now().Add(lease)) {
		t.Fatalf("Claim = %+v, want dlv-2 then dlv-1 with the claim of %s", got, owner)
	}

	if again := claim(t, h, fence, now().Add(lease/2), 10); len(again) != 0 {
		t.Fatalf("Claim under a live lease = %s, want none", ids(again))
	}

	if scopes, err := h.Deliveries.DueScopes(t.Context(), now().Add(lease/2)); err != nil || len(scopes) != 0 {
		t.Fatalf("DueScopes under a live lease = %v (%v), want none", scopes, err)
	}

	if later := claim(t, h, fence, now().Add(lease), 10); ids(later) != "[dlv-2 dlv-1]" {
		t.Fatalf("Claim after the lease = %s, want dlv-2 then dlv-1", ids(later))
	}

	bad := []struct {
		name  string
		owner string
		lease time.Duration
	}{{"no owner", "", lease}, {"no lease", owner, 0}}

	for _, tc := range bad {
		req := claimAt(now(), 1)
		req.Owner, req.Lease = tc.owner, tc.lease

		_, err := h.Deliveries.Claim(t.Context(), fence, req)
		if !errors.Is(err, notify.ErrInvalid) {
			t.Fatalf("Claim with %s: err = %v, want ErrInvalid", tc.name, err)
		}
	}
}

func testRecordConflict(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	enqueue(t, h, fence, delivery("dlv-1", "ntf-1", now()))

	lost := claim(t, h, fence, now(), 1)
	if len(lost) != 1 {
		t.Fatalf("Claim = %s, want one", ids(lost))
	}

	live := claim(t, h, fence, now().Add(lease), 1)
	if len(live) != 1 {
		t.Fatalf("Claim after the lease = %s, want one", ids(live))
	}

	at := now().Add(lease)
	if err := h.Deliveries.Record(t.Context(), fence, attempt(lost[0], at)); !errors.Is(err, notify.ErrConflict) {
		t.Fatalf("Record by the lost claim: err = %v, want ErrConflict", err)
	}

	if err := h.Deliveries.Record(t.Context(), fence, attempt(live[0], at)); err != nil {
		t.Fatalf("Record: %v", err)
	}

	if err := h.Deliveries.Record(t.Context(), fence, attempt(live[0], at)); !errors.Is(err, notify.ErrConflict) {
		t.Fatalf("second Record: err = %v, want ErrConflict", err)
	}

	hist := history(t, h, shop)
	if len(hist) != 1 || hist[0].State != notify.DeliveryDone || hist[0].Owner != "" {
		t.Fatalf("History = %+v, want one delivered with no claim", hist)
	}
}

// abandon claims the delivery dlv-1 and records it as abandoned.
func abandon(t *testing.T, h Harness, fence namespace.Fence, scope namespace.Name) {
	t.Helper()

	got, err := h.Deliveries.Claim(t.Context(), fence, claimIn(scope, now(), 1))
	if err != nil || len(got) != 1 {
		t.Fatalf("Claim = %s (%v), want one", ids(got), err)
	}

	a := attempt(got[0], now())
	a.State, a.Attempts, a.LastError, a.DeliveredAt = notify.DeliveryAbandoned, notify.MaxAttempts,
		notify.ClassTemporary, now()

	if err := h.Deliveries.Record(t.Context(), fence, a); err != nil {
		t.Fatalf("Record: %v", err)
	}
}

// checkRedelivery checks that got is the stored delivery, pending again, and that sink
// is its stored sink.
func checkRedelivery(t *testing.T, h Harness, got notify.Delivery, sink notify.Sink) {
	t.Helper()

	want := mustDelivery(t, h, got.ID)
	if want.State != notify.DeliveryPending || want.Attempts != 0 || want.Redeliveries != 1 {
		t.Fatalf("the stored delivery after Redeliver = %+v, want pending, with one manual redelivery", want)
	}

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Redeliver returned the delivery %+v, want the stored one %+v", got, want)
	}

	sinks, err := h.Sinks.Sinks(t.Context(), scopeFor(shop))
	if err != nil {
		t.Fatalf("Sinks: %v", err)
	}

	i := slices.IndexFunc(sinks, func(s notify.Sink) bool { return s.ID == want.Sink })
	if i < 0 || !reflect.DeepEqual(sink, sinks[i]) {
		t.Fatalf("Redeliver returned the sink %+v, want %s of %+v", sink, want.Sink, sinks)
	}
}

// redeliverErr returns the error of a redelivery, for a case that needs no result.
func redeliverErr(_ notify.Delivery, _ notify.Sink, err error) error { return err }

func testRedeliver(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	subscribe(t, h, fence)
	enqueue(t, h, fence, delivery("dlv-1", "ntf-1", now()))
	abandon(t, h, fence, shop)

	stored, sink, err := h.Deliveries.Redeliver(
		t.Context(), "dlv-1", now().Add(notify.RetryWait(1)), fence, manage(),
	)
	if err != nil {
		t.Fatalf("Redeliver: %v", err)
	}

	checkRedelivery(t, h, stored, sink)

	entries := entriesOf(t, h)
	last := entries[len(entries)-1]

	if len(last.Changes) != 1 || last.Changes[0].Key != "sink" || last.Changes[0].New != "snk-1" {
		t.Fatalf("changes of the entry of Redeliver = %+v, want the sink snk-1", last.Changes)
	}

	got := claim(t, h, fence, now().Add(time.Minute), 10)
	if len(got) != 1 || got[0].Attempts != 0 || got[0].State != notify.DeliveryPending {
		t.Fatalf("Claim after Redeliver = %+v, want one pending with no attempts", got)
	}

	err = redeliverErr(h.Deliveries.Redeliver(t.Context(), "dlv-none", now(), fence, manage()))
	if !errors.Is(err, notify.ErrNotFound) {
		t.Fatalf("Redeliver unknown: err = %v, want ErrNotFound", err)
	}
}

// testRedeliverEntry checks that a caller cannot name the sink in the audit
// entry of a redelivery, and that the other changes of the caller stay.
func testRedeliverEntry(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	subscribe(t, h, fence)
	enqueue(t, h, fence, delivery("dlv-1", "ntf-1", now()))
	abandon(t, h, fence, shop)

	change := func(key, value string) audit.Change {
		return audit.Change{Key: key, Old: nil, New: value, Layer: "", TakesEffect: ""}
	}

	at, before := now().Add(notify.RetryWait(1)), len(entriesOf(t, h))

	forged := manage()
	forged.Changes = []audit.Change{change("cause", "test"), change("sink", "snk-forged")}

	err := redeliverErr(h.Deliveries.Redeliver(t.Context(), "dlv-1", at, fence, forged))
	if !errors.Is(err, notify.ErrInvalid) {
		t.Fatalf("Redeliver with a forged sink: err = %v, want ErrInvalid", err)
	}

	if got := len(entriesOf(t, h)); got != before || mustDelivery(t, h, "dlv-1").State != notify.DeliveryAbandoned {
		t.Fatalf("a refused Redeliver changed the store: %d entries, want %d", got, before)
	}

	e := manage()
	e.Changes = []audit.Change{change("cause", "test")}

	if err = redeliverErr(h.Deliveries.Redeliver(t.Context(), "dlv-1", at, fence, e)); err != nil {
		t.Fatalf("Redeliver: %v", err)
	}

	entries := entriesOf(t, h)

	got := entries[len(entries)-1].Changes
	if len(got) != 2 || got[0] != change("cause", "test") || got[1] != change("sink", "snk-1") {
		t.Fatalf("changes = %+v, want the cause of the caller and the sink snk-1", got)
	}
}

func testRedeliverWait(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	subscribe(t, h, fence)

	stop := now()
	all := []notify.Delivery{
		delivery("dlv-1", "ntf-1", stop),
		delivery("dlv-2", "ntf-2", stop),
		delivery("dlv-3", "ntf-3", stop),
	}
	enqueue(t, h, fence, all...)

	claimed := claim(t, h, fence, stop, len(all))
	if len(claimed) != len(all) {
		t.Fatalf("Claim = %s, want %d", ids(claimed), len(all))
	}

	for i := range claimed {
		if err := h.Deliveries.Record(t.Context(), fence, attempt(claimed[i], stop)); err != nil {
			t.Fatalf("Record %s: %v", claimed[i].ID, err)
		}
	}

	cases := []struct {
		name    string
		id      string
		at      time.Time
		tooSoon bool
	}{
		{
			"one millisecond before the wait ends", "dlv-1",
			stop.Add(notify.RetryWait(1) - time.Millisecond), true,
		},
		{"when the wait ends", "dlv-2", stop.Add(notify.RetryWait(1)), false},
		{"after the wait ends", "dlv-3", stop.Add(notify.RetryWait(1) + time.Millisecond), false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.tooSoon {
				checkRedeliverTooSoon(t, h, fence, tc.id, tc.at)

				return
			}

			checkRedeliverAccepted(t, h, fence, tc.id, tc.at)
		})
	}
}

// testRedeliverWaitAbandoned checks that the wait before a redeliver also
// applies to a delivery that the dispatcher abandons.
func testRedeliverWaitAbandoned(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	subscribe(t, h, fence)
	enqueue(t, h, fence, delivery("dlv-1", "ntf-1", now()))
	abandon(t, h, fence, shop)

	if got := mustDelivery(t, h, "dlv-1"); got.DeliveredAt.IsZero() {
		t.Fatalf("abandoned delivery = %+v, want a delivered time", got)
	}

	checkRedeliverTooSoon(t, h, fence, "dlv-1", now().Add(notify.RetryWait(1)-time.Millisecond))
	checkRedeliverAccepted(t, h, fence, "dlv-1", now().Add(notify.RetryWait(1)))
}

// testRecordNeedsDeliveredAt checks that Record refuses each stopped state
// with no delivered time, and changes no row.
func testRecordNeedsDeliveredAt(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	subscribe(t, h, fence)
	enqueue(t, h, fence, delivery("dlv-1", "ntf-1", now()))

	got := claim(t, h, fence, now(), 1)
	if len(got) != 1 {
		t.Fatalf("Claim = %s, want one", ids(got))
	}

	before := mustDelivery(t, h, "dlv-1")

	for _, state := range []notify.DeliveryState{notify.DeliveryAbandoned, notify.DeliveryDone, notify.DeliverySkipped} {
		a := attempt(got[0], now())
		a.State, a.DeliveredAt = state, time.Time{}

		if err := h.Deliveries.Record(t.Context(), fence, a); !errors.Is(err, notify.ErrInvalid) {
			t.Fatalf("Record %s with no delivered time: err = %v, want ErrInvalid", state, err)
		}
	}

	checkDeliveryUnchanged(t, mustDelivery(t, h, "dlv-1"), before)
}

// checkRedeliverTooSoon checks a redeliver of id at the time at that the wait
// refuses.
func checkRedeliverTooSoon(t *testing.T, h Harness, fence namespace.Fence, id string, at time.Time) {
	t.Helper()

	before := mustDelivery(t, h, id)
	entries := entriesOf(t, h)
	checkTooSoonWait(t, redeliverErr(h.Deliveries.Redeliver(t.Context(), id, at, fence, manage())))
	checkDeliveryUnchanged(t, mustDelivery(t, h, id), before)

	if got := len(entriesOf(t, h)); got != len(entries) {
		t.Fatalf("audit entries after a refused redeliver = %d, want %d", got, len(entries))
	}
}

// checkRedeliverAccepted checks a redeliver of id at the time at that the wait
// accepts.
func checkRedeliverAccepted(t *testing.T, h Harness, fence namespace.Fence, id string, at time.Time) {
	t.Helper()

	if err := redeliverErr(h.Deliveries.Redeliver(t.Context(), id, at, fence, manage())); err != nil {
		t.Fatalf("Redeliver = %v, want no error", err)
	}

	after := mustDelivery(t, h, id)
	if after.State != notify.DeliveryPending || after.Attempts != 0 {
		t.Fatalf("delivery after an accepted redeliver = %+v, want pending with no attempts", after)
	}
}

// checkTooSoonWait checks that err is an ErrTooSoon with a wait of 1ms.
func checkTooSoonWait(t *testing.T, err error) {
	t.Helper()

	if !errors.Is(err, notify.ErrTooSoon) {
		t.Fatalf("Redeliver = %v, want ErrTooSoon", err)
	}

	tooSoon, ok := errors.AsType[*notify.TooSoonError](err)
	if !ok || tooSoon.Wait != time.Millisecond {
		t.Fatalf("Redeliver = %v, want a TooSoonError of 1ms", err)
	}
}

// checkDeliveryUnchanged checks that after holds the state, attempts, count of
// redeliveries, version and stop time of before.
func checkDeliveryUnchanged(t *testing.T, after, before notify.Delivery) {
	t.Helper()

	if after.State != before.State || after.Attempts != before.Attempts ||
		after.Redeliveries != before.Redeliveries ||
		after.Version != before.Version || !after.DeliveredAt.Equal(before.DeliveredAt) {
		t.Fatalf("delivery after a refused redeliver = %+v, want %+v", after, before)
	}
}

// stopDelivery claims the delivery id at the time at and records it as
// delivered.
func stopDelivery(t *testing.T, h Harness, fence namespace.Fence, at time.Time) {
	t.Helper()

	const id = "dlv-1"

	got := claim(t, h, fence, at, 10)

	for i := range got {
		if got[i].ID != id {
			continue
		}

		if err := h.Deliveries.Record(t.Context(), fence, attempt(got[i], at)); err != nil {
			t.Fatalf("Record %s: %v", id, err)
		}

		return
	}

	t.Fatalf("Claim = %s, want %s", ids(got), id)
}

// testRedeliverLimit checks that a delivery refuses a redelivery after
// MaxAttempts manual redeliveries, with no change to the row and no audit
// entry.
func testRedeliverLimit(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	subscribe(t, h, fence)
	enqueue(t, h, fence, delivery("dlv-1", "ntf-1", now()))

	stopAt := now()
	stopDelivery(t, h, fence, stopAt)

	for n := range notify.MaxAttempts {
		at := stopAt.Add(notify.RetryWait(n + 1))
		checkRedeliverAccepted(t, h, fence, "dlv-1", at)

		if d := mustDelivery(t, h, "dlv-1"); d.Redeliveries != n+1 {
			t.Fatalf("Redeliveries after %d redeliveries = %d, want %d", n+1, d.Redeliveries, n+1)
		}

		stopAt = at
		stopDelivery(t, h, fence, stopAt)
	}

	before := mustDelivery(t, h, "dlv-1")
	entries := entriesOf(t, h)

	// The delivery is also too soon for a redelivery: the limit comes first.
	err := redeliverErr(h.Deliveries.Redeliver(t.Context(), "dlv-1", stopAt, fence, manage()))
	if !errors.Is(err, notify.ErrRedeliverLimit) {
		t.Fatalf("Redeliver at the limit: err = %v, want ErrRedeliverLimit", err)
	}

	checkDeliveryUnchanged(t, mustDelivery(t, h, "dlv-1"), before)

	if got := len(entriesOf(t, h)); got != len(entries) {
		t.Fatalf("audit entries after a refused redeliver = %d, want %d", got, len(entries))
	}
}

// testRedeliverSchedule checks the wait after the n-th manual redelivery
// against RetryWait(n+1), and that the wait stops at MaxRetryWait.
func testRedeliverSchedule(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	subscribe(t, h, fence)
	enqueue(t, h, fence, delivery("dlv-1", "ntf-1", now()))

	stopAt := now()
	stopDelivery(t, h, fence, stopAt)

	cases := []struct {
		name         string
		redeliveries int
	}{
		{"first redelivery", 0},
		{"second redelivery", 1},
		{"redelivery at the cap", 7},
	}

	current := 0

	for _, tc := range cases {
		for current < tc.redeliveries {
			at := stopAt.Add(notify.RetryWait(current + 1))
			checkRedeliverAccepted(t, h, fence, "dlv-1", at)

			stopAt = at
			stopDelivery(t, h, fence, stopAt)
			current++
		}

		at := stopAt.Add(notify.RetryWait(current + 1))
		want := current + 1

		t.Run(tc.name, func(t *testing.T) {
			checkRedeliverTooSoon(t, h, fence, "dlv-1", at.Add(-time.Millisecond))
			checkRedeliverAccepted(t, h, fence, "dlv-1", at)

			if d := mustDelivery(t, h, "dlv-1"); d.Redeliveries != want {
				t.Fatalf("Redeliveries = %d, want %d", d.Redeliveries, want)
			}
		})

		stopAt = at
		stopDelivery(t, h, fence, stopAt)
		current++
	}
}

// testRedeliveriesCount checks that the count of manual redeliveries reads
// back after each redelivery, and that an automatic retry does not change it.
func testRedeliveriesCount(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	subscribe(t, h, fence)
	enqueue(t, h, fence, delivery("dlv-1", "ntf-1", now()))

	got := claim(t, h, fence, now(), 1)
	if len(got) != 1 {
		t.Fatalf("Claim = %s, want one", ids(got))
	}

	retry := attempt(got[0], now())
	retry.State, retry.Attempts = notify.DeliveryPending, 1
	retry.NextAt, retry.DeliveredAt = now().Add(notify.RetryWait(1)), time.Time{}

	if err := h.Deliveries.Record(t.Context(), fence, retry); err != nil {
		t.Fatalf("Record an automatic retry: %v", err)
	}

	if d := mustDelivery(t, h, "dlv-1"); d.Redeliveries != 0 {
		t.Fatalf("Redeliveries after an automatic retry = %d, want 0", d.Redeliveries)
	}

	stopAt := retry.NextAt
	stopDelivery(t, h, fence, stopAt)

	for n := 1; n <= 3; n++ {
		at := stopAt.Add(notify.RetryWait(n))
		checkRedeliverAccepted(t, h, fence, "dlv-1", at)

		if d := mustDelivery(t, h, "dlv-1"); d.Redeliveries != n {
			t.Fatalf("Redeliveries after %d redeliveries = %d, want %d", n, d.Redeliveries, n)
		}

		stopAt = at
		stopDelivery(t, h, fence, stopAt)
	}
}

// entriesOf returns the audit entries of the namespace shop.
func entriesOf(t *testing.T, h Harness) []audit.Entry {
	t.Helper()

	entries, err := h.Domain.AuditEntries(t.Context(), shop)
	if err != nil {
		t.Fatalf("AuditEntries: %v", err)
	}

	return entries
}

// mustDelivery returns the delivery id of the history of sub-1.
func mustDelivery(t *testing.T, h Harness, id string) notify.Delivery {
	t.Helper()

	d, ok := deliveryByID(t, h, id)
	if !ok {
		t.Fatalf("history holds no delivery %s", id)
	}

	return d
}

// deliveryByID returns the delivery id of the history of sub-1.
func deliveryByID(t *testing.T, h Harness, id string) (notify.Delivery, bool) {
	t.Helper()

	ds := history(t, h, shop)
	for i := range ds {
		if ds[i].ID == id {
			return ds[i], true
		}
	}

	var none notify.Delivery

	return none, false
}

func testAppendRepeatedID(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)

	otherFence, err := h.Domain.CreateNamespace(t.Context(), other)
	if err != nil {
		t.Fatalf("CreateNamespace: %v", err)
	}

	appendOne(t, h, fence, sample("ntf-1", shop))

	again := sample("ntf-1", shop)
	again.DedupeKey = "another-fact"

	elsewhere := sample("ntf-1", other)
	elsewhere.DedupeKey = "another-fact"

	twice := sample("ntf-2", shop)
	twiceAgain := sample("ntf-2", shop)
	twiceAgain.DedupeKey = "another-fact"

	cases := []struct {
		name  string
		fence namespace.Fence
		ns    []notify.Notification
	}{
		{"a stored ID with another dedupe key", fence, []notify.Notification{again}},
		{"a stored ID in another scope", otherFence, []notify.Notification{elsewhere}},
		{"one ID twice in a call", fence, []notify.Notification{twice, twiceAgain}},
	}

	for _, tc := range cases {
		if err := h.Outbox.Append(t.Context(), tc.fence, tc.ns); !errors.Is(err, notify.ErrInvalid) {
			t.Fatalf("Append of %s: err = %v, want ErrInvalid", tc.name, err)
		}
	}

	for _, scope := range []namespace.Name{shop, other} {
		all, err := h.Outbox.After(t.Context(), scopeFor(scope), 0, 10)
		if err != nil || (scope == shop) != (len(all) == 1) || (scope == other) != (len(all) == 0) {
			t.Fatalf("After(%s) = %+v (%v), want ntf-1 in shop only", scope, all, err)
		}
	}
}

func testEnqueueID(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)

	otherFence, err := h.Domain.CreateNamespace(t.Context(), other)
	if err != nil {
		t.Fatalf("CreateNamespace: %v", err)
	}

	enqueue(t, h, fence, delivery("dlv-1", "ntf-1", now()))

	theirs := deliveryIn(other, "dlv-1", "ntf-9", now())
	err = h.Deliveries.Enqueue(
		t.Context(),
		otherFence,
		[]notify.Delivery{theirs},
		nil,
	)
	if !errors.Is(err, notify.ErrNotFound) {
		t.Fatalf("Enqueue of an ID of another scope: err = %v, want ErrNotFound", err)
	}

	bad := invalidDeliveries()
	for i := range bad {
		err := h.Deliveries.Enqueue(
			t.Context(),
			fence,
			[]notify.Delivery{bad[i].d, delivery("dlv-8", "ntf-8", now())},
			nil,
		)
		if !errors.Is(err, notify.ErrInvalid) {
			t.Fatalf("Enqueue of %s: err = %v, want ErrInvalid", bad[i].name, err)
		}
	}

	hist := history(t, h, shop)
	if len(hist) != 1 || hist[0].Notification != "ntf-1" || !hist[0].Scope.SameID(scopeOfShop()) {
		t.Fatalf("History = %+v, want dlv-1 of ntf-1 in shop only", hist)
	}

	if got, err := h.Deliveries.History(t.Context(), scopeOfOther(), "sub-1", nil, 10); err != nil || len(got) != 0 {
		t.Fatalf("History(other) = %+v (%v), want none", got, err)
	}
}

func invalidDeliveries() []struct {
	name string
	d    notify.Delivery
} {
	change := func(f func(d *notify.Delivery)) notify.Delivery {
		d := delivery("dlv-2", "ntf-2", now())
		f(&d)

		return d
	}

	return []struct {
		name string
		d    notify.Delivery
	}{
		{"a stored ID", change(func(d *notify.Delivery) { d.ID = "dlv-1" })},
		{"an ID with no prefix", change(func(d *notify.Delivery) { d.ID = "x-2" })},
		{"no principal", change(func(d *notify.Delivery) { d.Principal = "" })},
		{"no creation time", change(func(d *notify.Delivery) { d.CreatedAt = time.Time{} })},
		{"no subscription and no contact", change(func(d *notify.Delivery) { d.Subscription = "" })},
		{"an unknown state", change(func(d *notify.Delivery) { d.State = "bogus" })},
		{"a delivered state", change(func(d *notify.Delivery) { d.State = notify.DeliveryDone })},
		{"the text of an error", change(func(d *notify.Delivery) { d.LastError = "dial tcp 10.0.0.1" })},
	}
}

func testHistoryScope(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)

	if _, err := h.Domain.CreateNamespace(t.Context(), other); err != nil {
		t.Fatalf("CreateNamespace: %v", err)
	}

	subscribe(t, h, fence)
	enqueue(t, h, fence, delivery("dlv-1", "ntf-1", now()))

	got, err := h.Deliveries.History(t.Context(), scopeOfOther(), "sub-1", nil, 10)
	if !errors.Is(err, notify.ErrNotFound) {
		t.Fatalf("History of a subscription of another scope = %+v (%v), want ErrNotFound", got, err)
	}

	if got := history(t, h, shop); ids(got) != "[dlv-1]" {
		t.Fatalf("History(shop) = %s, want [dlv-1]", ids(got))
	}
}

// testHistoryCursor pages the history with the keyset cursor. Many rows share
// one CreatedAt, so a page edge between them is the case that a cursor of the
// creation time alone would skip or repeat.
func testHistoryCursor(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	subscribe(t, h, fence)

	next := now()
	rows := make([]notify.Delivery, 0, 6)
	for i := 1; i <= 5; i++ {
		rows = append(rows, delivery(fmt.Sprintf("dlv-%d", i), fmt.Sprintf("ntf-%d", i), next))
	}

	rows = append(rows, delivery("dlv-0", "ntf-0", next.Add(-time.Minute)))
	enqueue(t, h, fence, rows...)

	// The newest creation time comes first, and the greatest ID first among
	// the rows that share it.
	var (
		seen  []string
		sizes []int
		after *notify.DeliveryCursor
	)

	for pages := 0; ; pages++ {
		if pages > 4 {
			t.Fatalf("the history by cursor does not end: %s", seen)
		}

		got, err := h.Deliveries.History(t.Context(), scopeOfShop(), "sub-1", after, 2)
		if err != nil {
			t.Fatalf("History: %v", err)
		}

		if len(got) == 0 {
			break
		}

		sizes = append(sizes, len(got))
		for i := range got {
			seen = append(seen, got[i].ID)
		}

		last := got[len(got)-1]
		after = &notify.DeliveryCursor{CreatedAt: last.CreatedAt, ID: last.ID}
	}

	if want := "[2 2 2]"; fmt.Sprint(sizes) != want {
		t.Fatalf("page sizes = %s, want %s: a page edge skips or repeats rows of one creation time",
			fmt.Sprint(sizes), want)
	}

	if want := "[dlv-5 dlv-4 dlv-3 dlv-2 dlv-1 dlv-0]"; fmt.Sprint(seen) != want {
		t.Fatalf("history by cursor = %s, want %s", fmt.Sprint(seen), want)
	}
}

// testHistoryCountBefore counts the deliveries at or before a cursor, capped
// at the limit. The count bounds a read of the history.
func testHistoryCountBefore(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	subscribe(t, h, fence)

	next := now()
	rows := make([]notify.Delivery, 0, 6)
	for i := 1; i <= 5; i++ {
		rows = append(rows, delivery(fmt.Sprintf("dlv-%d", i), fmt.Sprintf("ntf-%d", i), next))
	}

	rows = append(rows, delivery("dlv-0", "ntf-0", next.Add(-time.Minute)))
	enqueue(t, h, fence, rows...)

	// The history order is dlv-5, dlv-4, dlv-3, dlv-2, dlv-1, dlv-0.
	cursor := func(id string, at time.Time) *notify.DeliveryCursor {
		return &notify.DeliveryCursor{CreatedAt: at, ID: id}
	}

	cases := []struct {
		name  string
		after *notify.DeliveryCursor
		max   int
		want  int
	}{
		{"no cursor", nil, 10, 0},
		{"a cursor in the middle", cursor("dlv-3", next), 10, 3},
		{"a cursor at the oldest", cursor("dlv-0", next.Add(-time.Minute)), 10, 6},
		{"a cursor past the oldest", cursor("dlv-9", next.Add(-time.Hour)), 10, 6},
		{"a cursor newer than every delivery", cursor("dlv-9", next.Add(time.Hour)), 10, 0},
		{"the cap", cursor("dlv-3", next), 2, 2},
		{"a cap above the rows", cursor("dlv-3", next), 100, 3},
	}

	for i := range cases {
		got, err := h.Deliveries.CountBefore(t.Context(), scopeOfShop(), "sub-1", cases[i].after, cases[i].max)
		if err != nil {
			t.Fatalf("CountBefore of %s: %v", cases[i].name, err)
		}

		if got != cases[i].want {
			t.Fatalf("CountBefore of %s = %d, want %d", cases[i].name, got, cases[i].want)
		}
	}

	got, err := h.Deliveries.CountBefore(t.Context(), scopeOfOther(), "sub-1", cursor("dlv-3", next), 10)
	if !errors.Is(err, notify.ErrNotFound) {
		t.Fatalf("CountBefore of a subscription of another scope = %d (%v), want ErrNotFound", got, err)
	}
}

// testHistoryRetryBetweenPages pages the history while an attempt of a
// delivery that no page has shown yet sets its next time after every other
// delivery. The attempt changes NextAt and not CreatedAt, so the later pages
// still show that delivery, and each delivery shows exactly once.
func testHistoryRetryBetweenPages(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	subscribe(t, h, fence)

	// dlv-1 is the oldest delivery, so the last page shows it. Its next time
	// is also the oldest, so a claim of one delivery takes it.
	rows := make([]notify.Delivery, 0, 5)
	for i := 1; i <= 5; i++ {
		at := now().Add(time.Duration(i-6) * time.Minute)
		rows = append(rows, delivery(fmt.Sprintf("dlv-%d", i), fmt.Sprintf("ntf-%d", i), at))
	}

	enqueue(t, h, fence, rows...)

	first, err := h.Deliveries.History(t.Context(), scopeOfShop(), "sub-1", nil, 2)
	if err != nil {
		t.Fatalf("History of the first page: %v", err)
	}

	if got := ids(first); got != "[dlv-5 dlv-4]" {
		t.Fatalf("first page = %s, want [dlv-5 dlv-4]", got)
	}

	// An attempt of dlv-1 fails, and the retry is due after every other
	// delivery.
	claimed := claim(t, h, fence, now(), 1)
	if len(claimed) != 1 || claimed[0].ID != "dlv-1" {
		t.Fatalf("claim = %s, want [dlv-1]", ids(claimed))
	}

	retry := attempt(claimed[0], now())
	retry.State, retry.DeliveredAt = notify.DeliveryPending, time.Time{}
	retry.LastError, retry.NextAt = notify.ClassTemporary, now().Add(time.Hour)

	if recErr := h.Deliveries.Record(t.Context(), fence, retry); recErr != nil {
		t.Fatalf("Record of the retry: %v", recErr)
	}

	seen := slices.Clone(first)

	for pages := 0; ; pages++ {
		if pages > 4 {
			t.Fatalf("the history by cursor does not end: %s", ids(seen))
		}

		last := seen[len(seen)-1]
		after := &notify.DeliveryCursor{CreatedAt: last.CreatedAt, ID: last.ID}

		got, histErr := h.Deliveries.History(t.Context(), scopeOfShop(), "sub-1", after, 2)
		if histErr != nil {
			t.Fatalf("History: %v", histErr)
		}

		if len(got) == 0 {
			break
		}

		seen = append(seen, got...)
	}

	if got, want := ids(seen), "[dlv-5 dlv-4 dlv-3 dlv-2 dlv-1]"; got != want {
		t.Fatalf("history by cursor with a retry between pages = %s, want %s", got, want)
	}
}

func testRecordClaim(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	enqueue(t, h, fence, delivery("dlv-1", "ntf-1", now()))

	unclaimed := attempt(delivery("dlv-1", "ntf-1", now()), now())
	unclaimed.Owner, unclaimed.Version = owner, 1

	if err := h.Deliveries.Record(t.Context(), fence, unclaimed); !errors.Is(err, notify.ErrConflict) {
		t.Fatalf("Record with no claim: err = %v, want ErrConflict", err)
	}

	d := claim(t, h, fence, now(), 1)[0]

	stranger := attempt(d, now())
	stranger.Owner = "instance-2"

	leak := attempt(d, now())
	leak.State, leak.LastError = notify.DeliveryAbandoned, "dial tcp 10.0.0.1: "+fakecred.URL(
		"https",
		"user",
		"pw",
		"x",
		"",
	)

	cases := []struct {
		name string
		a    notify.Attempt
		want error
	}{
		{"another owner", stranger, notify.ErrConflict},
		{"a passed lease", attempt(d, now().Add(lease)), notify.ErrConflict},
		{"the text of an error", leak, notify.ErrInvalid},
	}

	for i := range cases {
		if err := h.Deliveries.Record(t.Context(), fence, cases[i].a); !errors.Is(err, cases[i].want) {
			t.Fatalf("Record with %s: err = %v, want %v", cases[i].name, err, cases[i].want)
		}
	}

	if err := h.Deliveries.Record(t.Context(), fence, attempt(d, now())); err != nil {
		t.Fatalf("Record: %v", err)
	}

	got := history(t, h, shop)
	if len(got) != 1 || got[0].Notification != "ntf-1" || got[0].Subscription != "sub-1" ||
		got[0].Sink != "snk-1" || got[0].Principal != creatorID("alice") || got[0].State != notify.DeliveryDone ||
		got[0].LastError != "" {
		t.Fatalf("History = %+v, want dlv-1 delivered with its notification, subscription and principal", got)
	}
}

func testRedeliverPending(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	enqueue(t, h, fence, delivery("dlv-1", "ntf-1", now()))
	claim(t, h, fence, now(), 1)

	err := redeliverErr(h.Deliveries.Redeliver(t.Context(), "dlv-1", now(), fence, manage()))
	if !errors.Is(err, notify.ErrConflict) {
		t.Fatalf("Redeliver of a pending delivery: err = %v, want ErrConflict", err)
	}

	if again := claim(t, h, fence, now().Add(lease/2), 1); len(again) != 0 {
		t.Fatalf("Claim under the live claim after Redeliver = %s, want none", ids(again))
	}

	if entries, err := h.Domain.AuditEntries(t.Context(), shop); err != nil || len(entries) != 0 {
		t.Fatalf("audit entries = %d (%v), want none", len(entries), err)
	}
}

func testSubscriptionValidate(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	putSink(t, h, fence)

	cases := []struct {
		name   string
		change func(s *notify.Subscription)
	}{
		{"an ID with no prefix", func(s *notify.Subscription) { s.ID = "x-1" }},
		{"an unknown state", func(s *notify.Subscription) { s.State = "bogus" }},
	}

	for _, tc := range cases {
		s := subscription("snk-1")
		tc.change(&s)

		if err := h.Subscriptions.PutSubscription(t.Context(), s, fence, manage()); !errors.Is(err, notify.ErrInvalid) {
			t.Fatalf("PutSubscription with %s: err = %v, want ErrInvalid", tc.name, err)
		}
	}

	if subs, err := h.Subscriptions.Subscriptions(t.Context(), scopeOfShop()); err != nil || len(subs) != 0 {
		t.Fatalf("Subscriptions = %+v (%v), want none", subs, err)
	}
}

func testEntryScope(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)

	if _, err := h.Domain.CreateNamespace(t.Context(), other); err != nil {
		t.Fatalf("CreateNamespace: %v", err)
	}

	err := h.Subscriptions.PutSink(
		t.Context(),
		sink("snk-2", shop),
		fresh(t.Context(), sink("snk-2", shop)),
		fence,
		entry(other),
	)
	if !errors.Is(err, notify.ErrInvalid) {
		t.Fatalf("PutSink with an audit entry of another scope: err = %v, want ErrInvalid", err)
	}

	putSink(t, h, fence)

	err = h.Subscriptions.DeleteSink(
		t.Context(),
		"snk-1",
		fence,
		entry(other),
	)
	if !errors.Is(err, notify.ErrInvalid) {
		t.Fatalf("DeleteSink with an audit entry of another scope: err = %v, want ErrInvalid", err)
	}

	sinks, err := h.Subscriptions.Sinks(t.Context(), scopeOfShop())
	if err != nil || len(sinks) != 1 || sinks[0].ID != "snk-1" {
		t.Fatalf("Sinks = %+v (%v), want snk-1 only", sinks, err)
	}

	for _, scope := range []namespace.Name{shop, other} {
		entries, err := h.Domain.AuditEntries(t.Context(), scope)
		if err != nil || len(entries) != map[namespace.Name]int{shop: 1, other: 0}[scope] {
			t.Fatalf("audit entries of %s = %d (%v), want the entry of the one sink in shop", scope, len(entries), err)
		}
	}
}

// write is one write method of the ports, for the fence cases. prepare
// makes the rows of scope that the write needs, with the good fence. do
// runs the write on the rows of scope with fence. check verifies, with
// the good fence, that the refused write changed nothing. scopeErr is the
// error of a fence of another scope.
type write struct {
	name     string
	prepare  func(t *testing.T, h Harness, fence namespace.Fence, scope namespace.Name)
	do       func(ctx context.Context, h Harness, fence namespace.Fence, scope namespace.Name) error
	check    func(t *testing.T, h Harness, fence namespace.Fence, scope namespace.Name)
	scopeErr error
}

func putSinkIn(t *testing.T, h Harness, fence namespace.Fence, scope namespace.Name) {
	t.Helper()

	s := sink("snk-1", scope)
	if err := h.Subscriptions.PutSink(t.Context(), s, fresh(t.Context(), s), fence, entry(scope)); err != nil {
		t.Fatalf("PutSink: %v", err)
	}
}

func subscribeIn(t *testing.T, h Harness, fence namespace.Fence, scope namespace.Name) {
	t.Helper()
	putSinkIn(t, h, fence, scope)

	err := h.Subscriptions.PutSubscription(
		t.Context(),
		subscriptionIn(scope, "snk-1"),
		fence,
		entry(scope),
	)
	if err != nil {
		t.Fatalf("PutSubscription: %v", err)
	}
}

func enqueueIn(t *testing.T, h Harness, fence namespace.Fence, scope namespace.Name) {
	t.Helper()

	err := h.Deliveries.Enqueue(
		t.Context(),
		fence,
		[]notify.Delivery{deliveryIn(scope, "dlv-1", "ntf-1", now())},
		routedFor(t, h, scopeFor(scope)),
	)
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
}

func claimedIn(t *testing.T, h Harness, fence namespace.Fence, scope namespace.Name) {
	t.Helper()
	enqueueIn(t, h, fence, scope)

	if got, err := h.Deliveries.Claim(t.Context(), fence, claimIn(scope, now(), 1)); err != nil || len(got) != 1 {
		t.Fatalf("Claim = %s (%v), want one", ids(got), err)
	}
}

func abandonedIn(t *testing.T, h Harness, fence namespace.Fence, scope namespace.Name) {
	t.Helper()
	enqueueIn(t, h, fence, scope)
	abandon(t, h, fence, scope)
}

// checkSinks returns a check that scope holds n sinks.
func checkSinks(n int) func(*testing.T, Harness, namespace.Fence, namespace.Name) {
	return func(t *testing.T, h Harness, _ namespace.Fence, scope namespace.Name) {
		t.Helper()

		if got, err := h.Subscriptions.Sinks(t.Context(), scopeFor(scope)); err != nil || len(got) != n {
			t.Fatalf("Sinks = %+v (%v), want %d", got, err, n)
		}
	}
}

// checkSubscriptions returns a check that scope holds n subscriptions.
func checkSubscriptions(n int) func(*testing.T, Harness, namespace.Fence, namespace.Name) {
	return func(t *testing.T, h Harness, _ namespace.Fence, scope namespace.Name) {
		t.Helper()

		if got, err := h.Subscriptions.Subscriptions(t.Context(), scopeFor(scope)); err != nil || len(got) != n {
			t.Fatalf("Subscriptions = %+v (%v), want %d", got, err, n)
		}
	}
}

// checkDelivery returns a check that dlv-1 is the one delivery of scope,
// in the state want, with the claim of holder ("" for no claim).
func checkDelivery(
	want notify.DeliveryState,
	holder string,
) func(*testing.T, Harness, namespace.Fence, namespace.Name) {
	return func(t *testing.T, h Harness, _ namespace.Fence, scope namespace.Name) {
		t.Helper()

		got := history(t, h, scope)
		if len(got) != 1 || got[0].State != want || got[0].Owner != holder {
			t.Fatalf("History = %+v, want dlv-1 %s, claim of %q", got, want, holder)
		}
	}
}

func checkNoDelivery(t *testing.T, h Harness, _ namespace.Fence, scope namespace.Name) {
	t.Helper()

	if got := history(t, h, scope); len(got) != 0 {
		t.Fatalf("History = %s, want none", ids(got))
	}
}

func checkCursorZero(t *testing.T, h Harness, _ namespace.Fence, scope namespace.Name) {
	t.Helper()

	if c, err := h.Outbox.Cursor(t.Context(), "dispatch", scopeFor(scope)); err != nil || c != 0 {
		t.Fatalf("Cursor = %d (%v), want 0", c, err)
	}
}

// checkClaimable checks that the good fence can still claim dlv-1.
func checkClaimable(t *testing.T, h Harness, fence namespace.Fence, scope namespace.Name) {
	t.Helper()

	got, err := h.Deliveries.Claim(t.Context(), fence, claimIn(scope, now(), 1))
	if err != nil || ids(got) != "[dlv-1]" {
		t.Fatalf("Claim with the good fence = %s (%v), want [dlv-1]", ids(got), err)
	}
}

func writes() []write {
	none := func(*testing.T, Harness, namespace.Fence, namespace.Name) {}

	return []write{
		{"Append", none, func(ctx context.Context, h Harness, f namespace.Fence, s namespace.Name) error {
			return h.Outbox.Append(ctx, f, []notify.Notification{sample("ntf-1", s)})
		}, none, notify.ErrInvalid},
		{"MoveCursor", none, func(ctx context.Context, h Harness, f namespace.Fence, s namespace.Name) error {
			return h.Outbox.MoveCursor(ctx, f, moveIn(s, 0, 1))
		}, checkCursorZero, notify.ErrInvalid},
		{"PutSink", none, func(ctx context.Context, h Harness, f namespace.Fence, s namespace.Name) error {
			return h.Subscriptions.PutSink(ctx, sink("snk-1", s), fresh(ctx, sink("snk-1", s)), f, entry(s))
		}, checkSinks(0), notify.ErrInvalid},
		{"DeleteSink", putSinkIn, func(ctx context.Context, h Harness, f namespace.Fence, s namespace.Name) error {
			return h.Subscriptions.DeleteSink(ctx, "snk-1", f, entry(s))
		}, checkSinks(1), notify.ErrNotFound},
		{"PutSubscription", putSinkIn, func(ctx context.Context, h Harness, f namespace.Fence, s namespace.Name) error {
			return h.Subscriptions.PutSubscription(ctx, subscriptionIn(s, "snk-1"), f, entry(s))
		}, checkSubscriptions(0), notify.ErrInvalid},
		{
			"DeleteSubscription",
			subscribeIn,
			func(ctx context.Context, h Harness, f namespace.Fence, s namespace.Name) error {
				return h.Subscriptions.DeleteSubscription(ctx, "sub-1", f, entry(s))
			},
			checkSubscriptions(1),
			notify.ErrNotFound,
		},
		{"Enqueue", none, func(ctx context.Context, h Harness, f namespace.Fence, s namespace.Name) error {
			return h.Deliveries.Enqueue(ctx, f, []notify.Delivery{deliveryIn(s, "dlv-1", "ntf-1", now())}, nil)
		}, checkNoDelivery, notify.ErrInvalid},
		{"Claim", enqueueIn, func(ctx context.Context, h Harness, f namespace.Fence, s namespace.Name) error {
			_, err := h.Deliveries.Claim(ctx, f, claimIn(s, now(), 1))

			return err
		}, checkClaimable, notify.ErrInvalid},
		{"Record", claimedIn, func(ctx context.Context, h Harness, f namespace.Fence, s namespace.Name) error {
			d := deliveryIn(s, "dlv-1", "ntf-1", now())
			d.Owner, d.Version = owner, 2

			return h.Deliveries.Record(ctx, f, attempt(d, now()))
		}, checkDelivery(notify.DeliveryPending, owner), notify.ErrNotFound},
		{"Redeliver", abandonedIn, func(ctx context.Context, h Harness, f namespace.Fence, s namespace.Name) error {
			return redeliverErr(h.Deliveries.Redeliver(ctx, "dlv-1", now().Add(notify.RetryWait(1)), f, entry(s)))
		}, checkDelivery(notify.DeliveryAbandoned, ""), notify.ErrNotFound},
	}
}

// fenceCase is one kind of wrong fence. server is true for a row of the
// server scope, whose good fence is the zero fence. fence returns the
// wrong fence for the good fence of the namespace shop, and the good fence
// of the row after it, and want returns the error that a write w returns
// for it.
type fenceCase struct {
	name   string
	server bool
	fence  func(t *testing.T, h Harness, good namespace.Fence) (bad, current namespace.Fence)
	want   func(w write) error
}

func fenceCases() []fenceCase {
	return []fenceCase{
		{
			"a zero fence", false,
			func(_ *testing.T, _ Harness, good namespace.Fence) (namespace.Fence, namespace.Fence) {
				return zeroFence(), good
			},
			func(w write) error { return w.scopeErr },
		},
		{
			"the fence of another namespace",
			false,
			func(t *testing.T, h Harness, good namespace.Fence) (namespace.Fence, namespace.Fence) {
				t.Helper()

				f, err := h.Domain.CreateNamespace(t.Context(), other)
				if err != nil {
					t.Fatalf("CreateNamespace: %v", err)
				}

				return f, good
			},
			func(w write) error { return w.scopeErr },
		},
		{
			"a stale fence",
			false,
			func(t *testing.T, h Harness, good namespace.Fence) (namespace.Fence, namespace.Fence) {
				t.Helper()

				bumped, err := h.Domain.BumpFence(t.Context(), good)
				if err != nil {
					t.Fatalf("BumpFence: %v", err)
				}

				return good, bumped
			},
			func(write) error { return namespace.ErrFenced },
		},
		{
			"a namespace fence on a row of the server scope", true,
			func(_ *testing.T, _ Harness, good namespace.Fence) (namespace.Fence, namespace.Fence) {
				return good, zeroFence()
			},
			func(w write) error { return w.scopeErr },
		},
	}
}

// runFences runs every write with a zero fence, the fence of another
// namespace and a stale fence on a row of a namespace, and with a
// namespace fence on a row of the server scope, and checks that each
// fails with nothing written.
func runFences(t *testing.T, newHarness Factory) {
	t.Helper()

	for _, w := range writes() {
		for _, f := range fenceCases() {
			t.Run(w.name+" with "+f.name, func(t *testing.T) {
				t.Parallel()
				testFence(t, newHarness(t), w, f)
			})
		}
	}
}

func testFence(t *testing.T, h Harness, w write, f fenceCase) {
	t.Helper()

	shopFence := setup(t, h)

	scope, good := shop, shopFence
	if f.server {
		scope, good = audit.ServerScope, zeroFence()
	}

	w.prepare(t, h, good, scope)

	before, err := h.Domain.AuditEntries(t.Context(), scope)
	if err != nil {
		t.Fatalf("AuditEntries: %v", err)
	}

	bad, current := f.fence(t, h, shopFence)

	if werr := w.do(t.Context(), h, bad, scope); !errors.Is(werr, f.want(w)) {
		t.Fatalf("%s: err = %v, want %v", w.name, werr, f.want(w))
	}

	after, err := h.Domain.AuditEntries(t.Context(), scope)
	if err != nil || len(after) != len(before) {
		t.Fatalf("audit entries = %d (%v), want %d", len(after), err, len(before))
	}

	all, err := h.Outbox.After(t.Context(), scopeFor(scope), 0, 10)
	if err != nil || len(all) != 0 {
		t.Fatalf("After = %d notifications (%v), want none", len(all), err)
	}

	w.check(t, h, current, scope)
}

// subscriptionOf returns the stored subscription id of the namespace shop.
func subscriptionOf(t *testing.T, h Harness, id string) notify.Subscription {
	t.Helper()

	subs, err := h.Subscriptions.Subscriptions(t.Context(), scopeOfShop())
	if err != nil {
		t.Fatalf("Subscriptions: %v", err)
	}

	i := slices.IndexFunc(subs, func(s notify.Subscription) bool { return s.ID == id })
	if i < 0 {
		t.Fatalf("Subscriptions = %+v, want %s", subs, id)
	}

	return subs[i]
}

// creatorID returns the stable principal ID that the tests use for the person
// with subject. A subscription keeps this ID as its creator, never the subject.
func creatorID(subject string) string { return "prn-" + subject }

func testSubscriptionCreator(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	putSink(t, h, fence)

	s := subscription("snk-1")

	if err := h.Subscriptions.PutSubscription(t.Context(), s, fence, manage()); err != nil {
		t.Fatalf("PutSubscription: %v", err)
	}

	if got := subscriptionOf(t, h, "sub-1"); got.CreatedBy != creatorID("alice") {
		t.Fatalf("CreatedBy after the create = %q, want the ID of alice", got.CreatedBy)
	}

	s.Version, s.CreatedBy, s.State = 1, creatorID("bob"), notify.SubscriptionStateSuspended
	if err := h.Subscriptions.PutSubscription(t.Context(), s, fence, manageBy("bob")); err != nil {
		t.Fatalf("PutSubscription of bob: %v", err)
	}

	if got := subscriptionOf(t, h, "sub-1"); got.CreatedBy != creatorID("bob") {
		t.Fatalf("CreatedBy after the change of bob = %q, want the ID of bob", got.CreatedBy)
	}

	s.Version, s.CreatedBy, s.State = 2, creatorID("carol"), notify.SubscriptionStateActive
	if err := h.Subscriptions.PutSubscription(t.Context(), s, fence, manageBy("carol")); err != nil {
		t.Fatalf("PutSubscription of carol: %v", err)
	}

	got := subscriptionOf(t, h, "sub-1")
	if got.CreatedBy != creatorID("carol") || got.State != notify.SubscriptionStateActive {
		t.Fatalf("after the resume of carol = %+v, want an active subscription of carol", got)
	}

	// The store keeps the CreatedBy of s whatever the subject of the entry is:
	// a write by bob that carries the ID of carol keeps carol.
	s.Version, s.CreatedBy = 3, creatorID("carol")

	if err := h.Subscriptions.PutSubscription(t.Context(), s, fence, manageBy("bob")); err != nil {
		t.Fatalf("PutSubscription of carol by bob: %v", err)
	}

	if got := subscriptionOf(t, h, "sub-1"); got.CreatedBy != creatorID("carol") {
		t.Fatalf("CreatedBy after a write by bob = %q, want the ID of carol: the store takes no creator from the entry",
			got.CreatedBy)
	}

	// A creator that is a subject and no principal ID is refused: the Reader
	// looks a principal up by its stable ID.
	s.Version, s.CreatedBy = 4, "carol"

	err := h.Subscriptions.PutSubscription(t.Context(), s, fence, manageBy("carol"))
	if !errors.Is(err, notify.ErrInvalid) {
		t.Fatalf("PutSubscription with a subject as creator = %v, want ErrInvalid", err)
	}
}

func testSinkChangeSuspends(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	subscribe(t, h, fence)
	putSecond(t, h, fence)

	two := subscription("snk-2")
	two.ID = "sub-2"

	if err := h.Subscriptions.PutSubscription(t.Context(), two, fence, manage()); err != nil {
		t.Fatalf("PutSubscription sub-2: %v", err)
	}

	renamed := sink("snk-1", shop)
	renamed.Version, renamed.Name = 1, "Ops team"

	if err := h.Subscriptions.PutSink(t.Context(), renamed, nil, fence, manage()); err != nil {
		t.Fatalf("PutSink with a new name: %v", err)
	}

	if got := subscriptionOf(t, h, "sub-1"); got.State != notify.SubscriptionStateActive || got.Version != 1 {
		t.Fatalf("after a new name of the sink = %+v, want active at version 1", got)
	}

	changeDestination(t, h, fence, renamed)

	if got := subscriptionOf(t, h, "sub-2"); got.State != notify.SubscriptionStateActive {
		t.Fatalf("subscription of another sink = %+v, want active", got)
	}
}

// changeDestination changes the target, then the secrets, of the sink
// renamed, at version 1 and with the subscription sub-1, and checks after
// each change that sub-1 is suspended. It resumes sub-1 after each check.
func changeDestination(t *testing.T, h Harness, fence namespace.Fence, renamed notify.Sink) {
	t.Helper()

	changes := []struct {
		name    string
		change  func(s *notify.Sink)
		secrets []notify.SealedSecret
	}{
		{"a new target", func(s *notify.Sink) { s.Target = "hooks.example.net" }, nil},
		{
			"new secrets", func(s *notify.Sink) { s.SecretRefs = []string{"itm-snk-1", "itm-snk-1-b"} },
			[]notify.SealedSecret{secret(t.Context(), renamed, "itm-snk-1-b")},
		},
	}

	for i, tc := range changes {
		s := renamed
		s.Version = int64(i) + 2
		tc.change(&s)
		renamed = s

		if err := h.Subscriptions.PutSink(t.Context(), s, tc.secrets, fence, manage()); err != nil {
			t.Fatalf("PutSink with %s: %v", tc.name, err)
		}

		got := subscriptionOf(t, h, "sub-1")
		if got.State != notify.SubscriptionStateSuspended || got.Reason != notify.ReasonSinkChanged ||
			got.Version != int64(2*i+2) {
			t.Fatalf("after %s = %+v, want suspended for the sink change at version %d", tc.name, got, 2*i+2)
		}

		resume := got
		resume.State, resume.Reason = notify.SubscriptionStateActive, ""

		if err := h.Subscriptions.PutSubscription(t.Context(), resume, fence, manage()); err != nil {
			t.Fatalf("resume after %s: %v", tc.name, err)
		}
	}
}

func testSinkChangeRace(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	subscribe(t, h, fence)

	stale := subscription("snk-1")
	stale.Version, stale.Filter.MinSeverity = 1, notify.SeverityCritical

	changed := sink("snk-1", shop)
	changed.Version, changed.Target = 1, "hooks.example.net"

	if err := h.Subscriptions.PutSink(t.Context(), changed, nil, fence, manage()); err != nil {
		t.Fatalf("PutSink: %v", err)
	}

	err := h.Subscriptions.PutSubscription(t.Context(), stale, fence, manageBy("bob"))
	if !errors.Is(err, notify.ErrConflict) {
		t.Fatalf("PutSubscription read before the sink change: err = %v, want ErrConflict", err)
	}

	if got := subscriptionOf(t, h, "sub-1"); got.State != notify.SubscriptionStateSuspended {
		t.Fatalf("sub-1 after a refused edit = %+v, want suspended", got)
	}

	for round := 1; round <= 20; round++ {
		raceSinkChange(t, h, fence, round)
	}
}

// raceSinkChange runs a change of the target of a new sink and an edit of
// its subscription, read before the change, at one time. In each order,
// the subscription ends suspended: the edit before the change is
// suspended by it, and the edit after the change gets ErrConflict.
func raceSinkChange(t *testing.T, h Harness, fence namespace.Fence, round int) {
	t.Helper()

	id := fmt.Sprintf("snk-%d", round+1)
	s := sink(id, shop)
	if err := h.Subscriptions.PutSink(t.Context(), s, fresh(t.Context(), s), fence, manage()); err != nil {
		t.Fatalf("PutSink %s: %v", id, err)
	}

	read := subscription(id)
	read.ID = fmt.Sprintf("sub-%d", round+1)

	if err := h.Subscriptions.PutSubscription(t.Context(), read, fence, manage()); err != nil {
		t.Fatalf("PutSubscription %s: %v", read.ID, err)
	}

	changed := sink(id, shop)
	changed.Version, changed.Target = 1, "hooks.example.net"

	edit := read
	edit.Version, edit.Filter.MinSeverity = 1, notify.SeverityCritical

	var wg sync.WaitGroup

	errs := make([]error, 2)

	wg.Go(func() { errs[0] = h.Subscriptions.PutSink(t.Context(), changed, nil, fence, manage()) })
	wg.Go(func() { errs[1] = h.Subscriptions.PutSubscription(t.Context(), edit, fence, manageBy("bob")) })
	wg.Wait()

	if errs[0] != nil {
		t.Fatalf("PutSink %s: %v", id, errs[0])
	}

	if errs[1] != nil && !errors.Is(errs[1], notify.ErrConflict) {
		t.Fatalf("PutSubscription %s: err = %v, want nil or ErrConflict", read.ID, errs[1])
	}

	if got := subscriptionOf(t, h, read.ID); got.State != notify.SubscriptionStateSuspended {
		t.Fatalf("%s after a sink change and an edit read before it = %+v, want suspended", read.ID, got)
	}
}

// testNamespaceMadeAgain proves that the rows of a namespace are keyed by
// its ID: a namespace that is deleted and made again under the same name
// reaches none of the old sinks, subscriptions or notifications, and the
// old rows keep the old ID. The guard under test is the scope ID of every
// notification row: a store that keys a row by the namespace name finds the
// old rows under the new namespace here.
func testNamespaceMadeAgain(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	subscribe(t, h, fence)

	appendOne(t, h, fence, sample("ntf-1", shop))

	enqueue(t, h, fence, delivery("dlv-1", "ntf-1", now()))

	remade, err := h.Domain.RemakeNamespace(t.Context(), shop)
	if err != nil {
		t.Fatalf("RemakeNamespace: %v", err)
	}

	if remade.ID == namespace.ID("ns-"+shop.String()) {
		t.Fatalf("the namespace made again has the old ID %s", remade.ID)
	}

	newScope := notify.NewNamespaceScope(remade.ID, remade.Name)

	checkNewNamespaceEmpty(t, h, newScope)
	checkOldRowsKeepTheID(t, h)
}

// checkNewNamespaceEmpty checks that the namespace made again holds no row of
// the old namespace.
func checkNewNamespaceEmpty(t *testing.T, h Harness, newScope notify.Scope) {
	t.Helper()

	if sinks, err := h.Subscriptions.Sinks(t.Context(), newScope); err != nil || len(sinks) != 0 {
		t.Fatalf("Sinks of the new namespace = %+v (%v), want none", sinks, err)
	}

	if subs, err := h.Subscriptions.Subscriptions(t.Context(), newScope); err != nil || len(subs) != 0 {
		t.Fatalf("Subscriptions of the new namespace = %+v (%v), want none", subs, err)
	}

	if all, err := h.Outbox.After(t.Context(), newScope, 0, 10); err != nil || len(all) != 0 {
		t.Fatalf("After of the new namespace = %+v (%v), want none", all, err)
	}

	if scopes, err := h.Deliveries.DueScopes(t.Context(), now()); err != nil ||
		slices.ContainsFunc(scopes, func(s notify.Scope) bool { return s.SameID(newScope) }) {
		t.Fatalf("DueScopes = %+v (%v), want no delivery of the new namespace", scopes, err)
	}
}

// checkOldRowsKeepTheID checks that the old rows keep the old ID. They are
// not readable by name, because the namespace row is gone, but their ID does
// not change.
func checkOldRowsKeepTheID(t *testing.T, h Harness) {
	t.Helper()

	if sinks, err := h.Subscriptions.Sinks(t.Context(), scopeOfShop()); err != nil || len(sinks) != 1 {
		t.Fatalf("Sinks of the old ID = %+v (%v), want the old sink", sinks, err)
	}

	if subs, err := h.Subscriptions.Subscriptions(t.Context(), scopeOfShop()); err != nil || len(subs) != 1 {
		t.Fatalf("Subscriptions of the old ID = %+v (%v), want the old subscription", subs, err)
	}
}

// testRemadeNamespaceHasNoSinkRefs is the removal test of the scope ID of
// the sink ref and secret rows. A store that writes the namespace name in
// their scope leaves the old rows where a namespace made again under that
// name finds them. Remove the ID in the scope of the ref and secret writes
// and this case fails: "SinkSecrets with the old ID and another name = 0
// items, want 2".
func testRemadeNamespaceHasNoSinkRefs(t *testing.T, h Harness) {
	t.Helper()

	fence := setup(t, h)
	old := sink("snk-1", shop)

	if err := h.Subscriptions.PutSink(t.Context(), old, fresh(t.Context(), old), fence, manage()); err != nil {
		t.Fatalf("PutSink %s: %v", old.ID, err)
	}

	remade, err := h.Domain.RemakeNamespace(t.Context(), shop)
	if err != nil {
		t.Fatalf("RemakeNamespace: %v", err)
	}

	// The rows of the old namespace are found by its ID, whatever name the
	// caller holds. A store that keys them by the name finds none.
	oldIDWithOtherName := notify.NewNamespaceScope(scopeOfShop().ID(), other)
	got, err := h.Sinks.SinkSecrets(t.Context(), oldIDWithOtherName, old.ID)
	if err != nil || len(got) != 2 {
		t.Fatalf("SinkSecrets with the old ID and another name = %d items (%v), want 2", len(got), err)
	}

	listed, err := h.Subscriptions.Sinks(t.Context(), oldIDWithOtherName)
	if err != nil || len(listed) != 1 || len(listed[0].SecretRefs) != 2 {
		t.Fatalf("Sinks with the old ID and another name = %+v (%v), want the sink and both refs", listed, err)
	}

	// The refs of the old values must be free for the namespace made again.
	// A ref row keyed by the name makes this put fail with ErrInvalid.
	freshSink := withRefs(sink("snk-2", shop), old.SecretRefs[0], old.SecretRefs[1])
	freshSink.Scope = notify.NewNamespaceScope(remade.ID, remade.Name)

	putErr := h.Subscriptions.PutSink(
		t.Context(), freshSink, fresh(t.Context(), freshSink), remade.Fence(), manage(),
	)
	if putErr != nil {
		t.Fatalf("PutSink %s in the namespace made again: %v", freshSink.ID, putErr)
	}
}
