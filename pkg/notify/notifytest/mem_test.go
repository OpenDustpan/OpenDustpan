package notifytest_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/opsmem"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/notify/notifytest"
)

// TestMemConformance runs the suite against the reference adapter in
// memory, so that the cases of the suite run before the first SQL adapter.
func TestMemConformance(t *testing.T) {
	t.Parallel()

	notifytest.Run(t, func(*testing.T) notifytest.Harness {
		db := &memStore{
			Domain:        opsmem.New(),
			notifications: nil,
			sequences:     map[namespace.ID]int64{},
			cursors:       map[cursorKey]int64{},
			sinks:         map[string]notify.Sink{},
			subs:          map[string]notify.Subscription{},
			deliveries:    map[string]notify.Delivery{},
			secrets:       map[secretKey]storedSecret{},
			usedRefs:      map[secretKey]bool{},
		}

		return notifytest.Harness{
			Outbox: db, Subscriptions: db, Sinks: db, Deliveries: db, Domain: db, Objects: nil, Units: nil,
		}
	})
}

// TestFetcherFound runs the Fetcher suite against the reference adapter in
// memory.
func TestFetcherFound(t *testing.T) {
	t.Parallel()

	notifytest.RunFetcher(t, func(*testing.T) notifytest.FetcherHarness {
		db := &memStore{
			Domain:        opsmem.New(),
			notifications: nil,
			sequences:     map[namespace.ID]int64{},
			cursors:       map[cursorKey]int64{},
			sinks:         map[string]notify.Sink{},
			subs:          map[string]notify.Subscription{},
			deliveries:    map[string]notify.Delivery{},
			secrets:       map[secretKey]storedSecret{},
			usedRefs:      map[secretKey]bool{},
		}

		return notifytest.FetcherHarness{Outbox: db, Fetcher: db, Domain: db}
	})
}

// TestMemSinkConformance runs the suite of the sink store against the
// reference adapter in memory.
func TestMemSinkConformance(t *testing.T) {
	t.Parallel()

	notifytest.RunSinks(t, func(*testing.T) notifytest.SinkHarness {
		db := &memStore{
			Domain:        opsmem.New(),
			notifications: nil,
			sequences:     map[namespace.ID]int64{},
			cursors:       map[cursorKey]int64{},
			sinks:         map[string]notify.Sink{},
			subs:          map[string]notify.Subscription{},
			deliveries:    map[string]notify.Delivery{},
			secrets:       map[secretKey]storedSecret{},
			usedRefs:      map[secretKey]bool{},
		}

		return notifytest.SinkHarness{Sinks: db, Domain: db}
	})
}

type cursorKey struct {
	name  string
	scope namespace.ID
}

// secretKey names a secret item of a sink: the namespace ID of its scope and
// its ref. A name is a label; a deleted namespace's ref is never held by a
// namespace made again under that name.
type secretKey struct {
	scope namespace.ID
	ref   string
}

// storedSecret is the sealed value of a secret item and the sink that
// names it. The store never holds a plaintext value.
type storedSecret struct {
	sink       string
	ciphertext []byte
}

// memStore is the reference adapter of the notification ports in memory.
type memStore struct {
	*opsmem.Domain

	notifications []notify.Notification
	sequences     map[namespace.ID]int64
	cursors       map[cursorKey]int64
	sinks         map[string]notify.Sink
	subs          map[string]notify.Subscription
	deliveries    map[string]notify.Delivery
	// secrets holds the sealed values of the secret items of the sinks.
	// usedRefs holds each ref that a scope ever held, so a ref never
	// gets a second value, also after a delete.
	secrets  map[secretKey]storedSecret
	usedRefs map[secretKey]bool
}

// scoped translates the error of a fence of another scope into sentinel.
func scoped(err, sentinel error) error {
	if errors.Is(err, opsmem.ErrScope) {
		return fmt.Errorf("%w: %w", sentinel, err)
	}

	return err
}

// scopedID is scoped for a write that names a stored row by its ID. A fence of
// another scope answers with the text of an unknown row, so a caller learns
// nothing of the rows of another scope.
func scopedID(err error, label string) error {
	if errors.Is(err, opsmem.ErrScope) {
		return fmt.Errorf("%s: %w", label, notify.ErrNotFound)
	}

	return err
}

// scopeOf returns a scope function for a row in scope that is known before
// the write, for example the row of a create.
func scopeOf(scope notify.Scope) func() (namespace.Name, error) {
	return func() (namespace.Name, error) { return scope.Name(), nil }
}

// common returns a scope function for rows that all have one scope, and
// ErrInvalid for rows of two scopes.
func common(scopes []notify.Scope) func() (namespace.Name, error) {
	return func() (namespace.Name, error) {
		for _, s := range scopes {
			if !s.SameID(scopes[0]) {
				return "", fmt.Errorf("%w: rows of two scopes", notify.ErrInvalid)
			}
		}

		return scopes[0].Name(), nil
	}
}

func (m *memStore) Append(_ context.Context, fence namespace.Fence, ns []notify.Notification) error {
	if len(ns) == 0 {
		return nil
	}

	scopes := make([]notify.Scope, 0, len(ns))

	for i := range ns {
		if err := ns[i].Validate(); err != nil {
			return err
		}

		scopes = append(scopes, ns[i].Scope)
	}

	return scoped(m.Write(fence, common(scopes), nil, func() error { return m.appendLocked(ns) }), notify.ErrInvalid)
}

func (m *memStore) Scopes(_ context.Context, name string) ([]notify.Scope, error) {
	var out []notify.Scope

	m.Read(func() {
		for i := range m.notifications {
			n := m.notifications[i]
			if n.Sequence > m.cursors[cursorKey{name, n.Scope.ID()}] &&
				!slices.ContainsFunc(out, func(s notify.Scope) bool { return s.SameID(n.Scope) }) {
				out = append(out, n.Scope)
			}
		}
	})

	slices.SortFunc(out, func(a, b notify.Scope) int { return strings.Compare(a.ID().String(), b.ID().String()) })

	return out, nil
}

func (m *memStore) After(_ context.Context, scope notify.Scope, seq int64, limit int) ([]notify.Notification, error) {
	var out []notify.Notification

	m.Read(func() {
		for i := range m.notifications {
			if n := m.notifications[i]; n.Scope.SameID(scope) && n.Sequence > seq && len(out) < limit {
				out = append(out, n)
			}
		}
	})

	return out, nil
}

func (m *memStore) Cursor(_ context.Context, name string, scope notify.Scope) (int64, error) {
	var c int64

	m.Read(func() { c = m.cursors[cursorKey{name, scope.ID()}] })

	return c, nil
}

func (m *memStore) Notification(_ context.Context, scope notify.Scope, id string) (notify.Notification, error) {
	var (
		out   notify.Notification
		found bool
	)

	m.Read(func() {
		for i := range m.notifications {
			if n := m.notifications[i]; n.Scope.SameID(scope) && n.ID == id {
				out, found = n, true

				return
			}
		}
	})

	if !found {
		return notify.Notification{}, fmt.Errorf("notification %s: %w", id, notify.ErrNotFound)
	}

	return out, nil
}

func (m *memStore) MoveCursor(_ context.Context, fence namespace.Fence, mv notify.CursorMove) error {
	return scoped(m.Write(fence, scopeOf(mv.Scope), nil, func() error {
		k := cursorKey{mv.Name, mv.Scope.ID()}
		if m.cursors[k] != mv.From {
			return fmt.Errorf("move cursor %s: %w", mv.Name, notify.ErrConflict)
		}

		m.cursors[k] = mv.To

		return nil
	}), notify.ErrInvalid)
}

func (m *memStore) PutSink(
	_ context.Context,
	s notify.Sink,
	secrets []notify.SealedSecret,
	fence namespace.Fence,
	e audit.Entry,
) error {
	if err := s.Validate(); err != nil {
		return err
	}

	if err := s.ValidateSealed(secrets); err != nil {
		return err
	}

	return scoped(m.writeEntry(fence, scopeOf(s.Scope), e, func() error {
		old, ok := m.sinks[s.ID]
		if err := checkSinkWrite(old, ok, s); err != nil {
			return err
		}

		if err := m.checkSecrets(s, secrets); err != nil {
			return err
		}

		if err := m.appendKeyNotice(old, s, e); err != nil {
			return err
		}

		if ok && destinationChanged(old, s) {
			if err := m.suspendSubscriptionsOf(s.ID, s.Version+1, e); err != nil {
				return err
			}
		}

		m.storeSecrets(s, secrets)
		s.Version++
		m.sinks[s.ID] = s

		return nil
	}), notify.ErrInvalid)
}

// checkSinkWrite checks the write of s against the stored sink old, which is
// the zero sink when ok is false.
func checkSinkWrite(old notify.Sink, ok bool, s notify.Sink) error {
	switch {
	case ok && !old.Scope.SameID(s.Scope):
		return fmt.Errorf("put sink %s: %w", s.ID, notify.ErrNotFound)
	case old.Version != s.Version:
		return fmt.Errorf("put sink %s: %w", s.ID, notify.ErrConflict)
	case ok && (old.Kind != s.Kind || old.Platform != s.Platform):
		return fmt.Errorf("put sink %s: %w: a new kind or platform is a new sink", s.ID, notify.ErrInvalid)
	default:
		return nil
	}
}

func (m *memStore) SinkSecrets(_ context.Context, scope notify.Scope, id string) ([]notify.SealedSecret, error) {
	var (
		out   []notify.SealedSecret
		found bool
	)

	m.Read(func() {
		s, ok := m.sinks[id]
		if !ok || !s.Scope.SameID(scope) {
			return
		}

		found = true

		out = sealedOf(m, s)
	})

	if !found {
		return nil, fmt.Errorf("secrets of sink %s: %w", id, notify.ErrNotFound)
	}

	return out, nil
}

func (m *memStore) DeleteSink(_ context.Context, id string, fence namespace.Fence, e audit.Entry) error {
	return scopedID(m.writeEntry(fence, m.sinkScope(id), e, func() error {
		for sid := range m.subs {
			if m.subs[sid].Sink == id {
				return fmt.Errorf("delete sink %s: %w", id, notify.ErrInUse)
			}
		}

		scope := m.sinks[id].Scope
		maps.DeleteFunc(m.secrets, func(k secretKey, v storedSecret) bool {
			return k.scope == scope.ID() && v.sink == id
		})
		delete(m.sinks, id)

		return nil
	}), "sink "+id)
}

func (m *memStore) RecordSinkTest(_ context.Context, id string, fence namespace.Fence, e audit.Entry) error {
	return scopedID(m.writeEntry(fence, m.sinkScope(id), e, func() error {
		if _, ok := m.sinks[id]; !ok {
			return fmt.Errorf("record test of sink %s: %w", id, notify.ErrNotFound)
		}

		return nil
	}), "sink "+id)
}

func (m *memStore) Sinks(_ context.Context, scope notify.Scope) ([]notify.Sink, error) {
	var out []notify.Sink

	m.Read(func() {
		for _, id := range slices.Sorted(maps.Keys(m.sinks)) {
			if s := m.sinks[id]; s.Scope.SameID(scope) {
				out = append(out, s)
			}
		}
	})

	return out, nil
}

func (m *memStore) PutSubscription(
	_ context.Context,
	s notify.Subscription,
	fence namespace.Fence,
	e audit.Entry,
) error {
	if err := s.Validate(); err != nil {
		return err
	}

	return scoped(m.writeEntry(fence, scopeOf(s.Scope), e, func() error {
		if sk, ok := m.sinks[s.Sink]; !ok || !sk.Scope.SameID(s.Scope) {
			return fmt.Errorf("put subscription %s: sink %s: %w", s.ID, s.Sink, notify.ErrNotFound)
		}

		old, ok := m.subs[s.ID]
		if ok && !old.Scope.SameID(s.Scope) {
			return fmt.Errorf("put subscription %s: %w", s.ID, notify.ErrNotFound)
		}

		if old.Version != s.Version {
			return fmt.Errorf("put subscription %s: %w", s.ID, notify.ErrConflict)
		}

		s.Version++
		m.subs[s.ID] = s

		return nil
	}), notify.ErrInvalid)
}

func (m *memStore) DeleteSubscription(_ context.Context, id string, fence namespace.Fence, e audit.Entry) error {
	scope := func() (namespace.Name, error) {
		s, ok := m.subs[id]
		if !ok {
			return "", fmt.Errorf("subscription %s: %w", id, notify.ErrNotFound)
		}

		return s.Scope.Name(), nil
	}

	return scopedID(m.writeEntry(fence, scope, e, func() error {
		delete(m.subs, id)
		maps.DeleteFunc(m.deliveries, func(_ string, d notify.Delivery) bool {
			return d.Subscription == id && d.State == notify.DeliveryPending
		})

		return nil
	}), "subscription "+id)
}

func (m *memStore) Subscriptions(_ context.Context, scope notify.Scope) ([]notify.Subscription, error) {
	var out []notify.Subscription

	m.Read(func() {
		for _, id := range slices.Sorted(maps.Keys(m.subs)) {
			if s := m.subs[id]; s.Scope.SameID(scope) {
				out = append(out, s)
			}
		}
	})

	return out, nil
}

func (m *memStore) Enqueue(
	_ context.Context, fence namespace.Fence, ds []notify.Delivery, routed []notify.Subscription,
) error {
	if len(ds) == 0 {
		return nil
	}

	scopes := make([]notify.Scope, 0, len(ds))

	for i := range ds {
		if err := newDelivery(ds[i]); err != nil {
			return err
		}

		scopes = append(scopes, ds[i].Scope)
	}

	return scoped(m.Write(fence, common(scopes), nil, func() error {
		add := map[string]notify.Delivery{}

		for i := range ds {
			if err := checkRouted(m.subs, ds[i], routed); err != nil {
				return err
			}

			skip, err := m.check(ds[i], add)
			if err != nil {
				return err
			}

			if !skip {
				d := ds[i]
				d.Owner, d.LeaseUntil, d.Version = "", time.Time{}, 1
				add[d.ID] = d
			}
		}

		maps.Copy(m.deliveries, add)

		return nil
	}), notify.ErrInvalid)
}

// checkRouted returns ErrConflict when the stored subscription of d is not in
// routed with its stored version.
func checkRouted(subs map[string]notify.Subscription, d notify.Delivery, routed []notify.Subscription) error {
	stored, ok := subs[d.Subscription]
	if !ok || !stored.Scope.SameID(d.Scope) || slices.ContainsFunc(routed, func(s notify.Subscription) bool {
		return s.ID == stored.ID && s.Version == stored.Version
	}) {
		return nil
	}

	return fmt.Errorf("enqueue %s: %w: the subscription changed", d.ID, notify.ErrConflict)
}

// newDelivery returns ErrInvalid for a delivery that fails Validate or is
// not pending with no attempts.
func newDelivery(d notify.Delivery) error {
	if err := d.Validate(); err != nil {
		return err
	}

	if d.State != notify.DeliveryPending || d.Attempts != 0 {
		return fmt.Errorf("enqueue %s: %w: a new delivery is pending with no attempts", d.ID, notify.ErrInvalid)
	}

	return nil
}

// claimable reports whether Claim can take d at now.
func claimable(d notify.Delivery, now time.Time) bool {
	return d.State == notify.DeliveryPending && !d.NextAt.After(now) && !d.LeaseUntil.After(now)
}

func (m *memStore) DueScopes(_ context.Context, now time.Time) ([]notify.Scope, error) {
	var out []notify.Scope

	m.Read(func() {
		for id := range m.deliveries {
			if d := m.deliveries[id]; claimable(d, now) &&
				!slices.ContainsFunc(out, func(s notify.Scope) bool { return s.SameID(d.Scope) }) {
				out = append(out, d.Scope)
			}
		}
	})

	slices.SortFunc(out, func(a, b notify.Scope) int { return strings.Compare(a.ID().String(), b.ID().String()) })

	return out, nil
}

func (m *memStore) Claim(_ context.Context, fence namespace.Fence, req notify.ClaimRequest) ([]notify.Delivery, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}

	var out []notify.Delivery

	err := m.Write(fence, scopeOf(req.Scope), nil, func() error {
		for id := range m.deliveries {
			if d := m.deliveries[id]; d.Scope.SameID(req.Scope) && claimable(d, req.Now) {
				out = append(out, d)
			}
		}

		slices.SortFunc(out, func(a, b notify.Delivery) int {
			return cmp.Or(a.NextAt.Compare(b.NextAt), strings.Compare(a.ID, b.ID))
		})
		out = out[:min(req.Limit, len(out))]

		for i := range out {
			out[i].Owner, out[i].LeaseUntil = req.Owner, req.Now.Add(req.Lease)
			out[i].Version++
			m.deliveries[out[i].ID] = out[i]
		}

		return nil
	})
	if err != nil {
		return nil, scoped(err, notify.ErrInvalid)
	}

	return out, nil
}

func (m *memStore) ReadClaim(
	_ context.Context, scope notify.Scope, held notify.Delivery, now time.Time,
) (notify.Sink, []notify.SealedSecret, error) {
	var (
		sink   notify.Sink
		sealed []notify.SealedSecret
		err    error
	)

	if held.Owner == "" || now.IsZero() {
		return sink, nil, fmt.Errorf("read claim of %s: %w", held.ID, notify.ErrInvalid)
	}

	m.Read(func() {
		d, ok := m.deliveries[held.ID]

		switch {
		case !ok || !d.Scope.SameID(scope):
			err = notify.ErrNotFound
		case !holds(m, held, now):
			err = notify.ErrConflict
		case d.Subscription != "" && !notify.SendsFor(m.subs[d.Subscription], d):
			err = notify.ErrNoAccess
		case !m.sinks[d.Sink].Scope.SameID(scope):
			err = notify.ErrPermanent
		default:
			sink = m.sinks[d.Sink]
			sealed = sealedOf(m, sink)
		}
	})

	if err != nil {
		return sink, nil, fmt.Errorf("read claim of %s: %w", held.ID, err)
	}

	return sink, sealed, nil
}

func (m *memStore) Record(_ context.Context, fence namespace.Fence, a notify.Attempt) error {
	if err := a.Validate(); err != nil {
		return err
	}

	return scopedID(m.Write(fence, m.deliveryScope(a.ID), nil, func() error {
		d := m.deliveries[a.ID]
		if d.Version != a.Version || d.Owner != a.Owner || !d.LeaseUntil.After(a.Now) {
			return fmt.Errorf("record %s: %w: no live claim", a.ID, notify.ErrConflict)
		}

		d.State, d.Attempts, d.NextAt, d.LastError, d.DeliveredAt = a.State, a.Attempts, a.NextAt, a.LastError,
			a.DeliveredAt
		d.Owner, d.LeaseUntil = "", time.Time{}
		d.Version++
		m.deliveries[a.ID] = d

		return nil
	}), "delivery "+a.ID)
}

func (m *memStore) History(
	_ context.Context, scope notify.Scope, id string, after *notify.DeliveryCursor, limit int,
) ([]notify.Delivery, error) {
	var (
		out   []notify.Delivery
		other bool
	)

	m.Read(func() {
		if s, ok := m.subs[id]; ok && !s.Scope.SameID(scope) {
			other = true

			return
		}

		for did := range m.deliveries {
			if d := m.deliveries[did]; d.Subscription == id && d.Scope.SameID(scope) {
				out = append(out, d)
			}
		}
	})

	if other {
		return nil, fmt.Errorf("history of %s: %w", id, notify.ErrNotFound)
	}

	slices.SortFunc(out, func(a, b notify.Delivery) int {
		return cmp.Or(b.CreatedAt.Compare(a.CreatedAt), strings.Compare(b.ID, a.ID))
	})

	if after != nil {
		out = slices.DeleteFunc(out, func(d notify.Delivery) bool { return !afterCursor(d, *after) })
	}

	return out[:min(limit, len(out))], nil
}

// afterCursor reports whether d comes after the cursor c in the history
// order: an older CreatedAt, or the same CreatedAt and a smaller ID.
func afterCursor(d notify.Delivery, c notify.DeliveryCursor) bool {
	if order := d.CreatedAt.Compare(c.CreatedAt); order != 0 {
		return order < 0
	}

	return d.ID < c.ID
}

func (m *memStore) CountBefore(
	_ context.Context, scope notify.Scope, id string, after *notify.DeliveryCursor, maxCount int,
) (int, error) {
	var (
		count int
		other bool
	)

	m.Read(func() {
		if s, ok := m.subs[id]; ok && !s.Scope.SameID(scope) {
			other = true

			return
		}

		if after == nil {
			return
		}

		for did := range m.deliveries {
			if d := m.deliveries[did]; d.Subscription == id && d.Scope.SameID(scope) && !afterCursor(d, *after) {
				count++
			}
		}
	})

	if other {
		return 0, fmt.Errorf("count deliveries of %s: %w", id, notify.ErrNotFound)
	}

	if maxCount <= 0 {
		return 0, nil
	}

	return min(count, maxCount), nil
}

func (m *memStore) Redeliver(
	_ context.Context, id string, now time.Time, fence namespace.Fence, e audit.Entry,
) (notify.Delivery, notify.Sink, error) {
	var (
		stored notify.Delivery
		sink   notify.Sink
	)

	for i := range e.Changes {
		if e.Changes[i].Key == "sink" {
			return stored, sink, fmt.Errorf("redeliver %s: %w: the entry names a sink", id, notify.ErrInvalid)
		}
	}

	m.Read(func() {
		e.Changes = append(slices.Clone(e.Changes), audit.Change{
			Key: "sink", Old: nil, New: m.deliveries[id].Sink, Layer: "", TakesEffect: "",
		})
	})

	err := scopedID(m.writeEntry(fence, m.deliveryScope(id), e, func() error {
		d := m.deliveries[id]
		if d.State == notify.DeliveryPending {
			return fmt.Errorf("redeliver %s: %w: the delivery is pending", id, notify.ErrConflict)
		}

		if d.Redeliveries >= notify.MaxAttempts {
			return fmt.Errorf("redeliver %s: %w", id, notify.ErrRedeliverLimit)
		}

		at, ok := notify.RedeliverableAt(d)
		if !ok {
			return fmt.Errorf("redeliver %s: %w: the delivery stopped with no time", id, notify.ErrInvalid)
		}

		if now.Before(at) {
			return fmt.Errorf("redeliver %s: %w", id, &notify.TooSoonError{Wait: at.Sub(now)})
		}

		if d.Subscription != "" && !notify.SendsFor(m.subs[d.Subscription], d) {
			return fmt.Errorf("redeliver %s: %w: the subscription no longer sends it", id, notify.ErrConflict)
		}

		d.State, d.Attempts, d.LastError = notify.DeliveryPending, 0, ""
		d.Redeliveries++
		d.Owner, d.LeaseUntil = "", time.Time{}
		d.Version++
		m.deliveries[id] = d
		stored, sink = d, m.sinkOf(d)

		return nil
	}), "delivery "+id)

	return stored, sink, err
}

// sinkOf returns the stored sink of d, and the zero Sink for a delivery to a contact.
func (m *memStore) sinkOf(d notify.Delivery) notify.Sink {
	if d.Contact != "" {
		var none notify.Sink

		return none
	}

	return m.sinks[d.Sink]
}

// appendKeyNotice appends the notice of a write of s that changes the signing
// keys of old, and nothing for another write.
func (m *memStore) appendKeyNotice(old, s notify.Sink, e audit.Entry) error {
	notice, changed := s.SigningKeyNotice(old.SecretRefs, s.Version+1, e)
	if !changed {
		return nil
	}

	add, err := m.planAppend([]notify.Notification{notice})
	if err != nil {
		return err
	}

	m.commitAppend(add)

	return nil
}

// appendLocked appends ns to the outbox, each with the next sequence of
// its scope, and skips a repeated dedupe key. The caller holds the mutex
// of the domain.
func (m *memStore) appendLocked(ns []notify.Notification) error {
	add, err := m.planAppend(ns)
	if err != nil {
		return err
	}

	m.commitAppend(add)

	return nil
}

// planAppend returns the notifications of ns that appendLocked adds, and
// changes nothing. It skips a repeated dedupe key, and returns ErrInvalid
// for an ID that exists. The caller holds the mutex of the domain.
func (m *memStore) planAppend(ns []notify.Notification) ([]notify.Notification, error) {
	var add []notify.Notification

	for i := range ns {
		n := ns[i]
		if slices.ContainsFunc(slices.Concat(m.notifications, add), func(o notify.Notification) bool {
			return o.Scope.SameID(n.Scope) && o.DedupeKey == n.DedupeKey
		}) {
			continue
		}

		if slices.ContainsFunc(slices.Concat(m.notifications, add), func(o notify.Notification) bool {
			return o.ID == n.ID
		}) {
			return nil, fmt.Errorf("append %s: %w: the ID exists", n.ID, notify.ErrInvalid)
		}

		add = append(add, n)
	}

	return add, nil
}

// commitAppend appends add, which planAppend returned, each with the next
// sequence of its scope. The caller holds the mutex of the domain.
func (m *memStore) commitAppend(add []notify.Notification) {
	for i := range add {
		n := add[i]
		m.sequences[n.Scope.ID()]++
		n.Sequence = m.sequences[n.Scope.ID()]
		m.notifications = append(m.notifications, n)
	}
}

// checkSecrets returns ErrInvalid for a new secret item of s whose ref
// the scope holds or held, and for a ref of s with no new item and no
// stored item of the sink s.ID. The caller holds the mutex of the domain.
func (m *memStore) checkSecrets(s notify.Sink, secrets []notify.SealedSecret) error {
	for _, sec := range secrets {
		if m.usedRefs[secretKey{s.Scope.ID(), sec.Ref()}] {
			return fmt.Errorf("put sink %s: %w: the ref %s exists; store a new value under a new ref",
				s.ID, notify.ErrInvalid, sec.Ref())
		}
	}

	for _, ref := range s.SecretRefs {
		isNew := slices.ContainsFunc(secrets, func(sec notify.SealedSecret) bool { return sec.Ref() == ref })
		if stored, ok := m.secrets[secretKey{s.Scope.ID(), ref}]; !isNew && (!ok || stored.sink != s.ID) {
			return fmt.Errorf("put sink %s: %w: the ref %s names no secret of the sink", s.ID, notify.ErrInvalid, ref)
		}
	}

	return nil
}

// storeSecrets stores the new secret items of s and deletes the values of
// the refs of the sink that s no longer names. The caller holds the mutex
// of the domain.
func (m *memStore) storeSecrets(s notify.Sink, secrets []notify.SealedSecret) {
	maps.DeleteFunc(m.secrets, func(k secretKey, v storedSecret) bool {
		return k.scope == s.Scope.ID() && v.sink == s.ID && !slices.Contains(s.SecretRefs, k.ref)
	})

	for _, sec := range secrets {
		k := secretKey{s.Scope.ID(), sec.Ref()}
		m.secrets[k] = storedSecret{sink: s.ID, ciphertext: sec.Ciphertext()}
		m.usedRefs[k] = true
	}
}

// sinkScope returns the scope function of the stored sink id.
func (m *memStore) sinkScope(id string) func() (namespace.Name, error) {
	return func() (namespace.Name, error) {
		s, ok := m.sinks[id]
		if !ok {
			return "", fmt.Errorf("sink %s: %w", id, notify.ErrNotFound)
		}

		return s.Scope.Name(), nil
	}
}

// deliveryScope returns the scope function of the stored delivery id.
func (m *memStore) deliveryScope(id string) func() (namespace.Name, error) {
	return func() (namespace.Name, error) {
		d, ok := m.deliveries[id]
		if !ok {
			return "", fmt.Errorf("delivery %s: %w", id, notify.ErrNotFound)
		}

		return d.Scope.Name(), nil
	}
}

// writeEntry runs change as a write that appends the audit entry e. After
// the fence check, it returns ErrInvalid when e is not in the scope of the
// row, so a fence of another scope still gets the error of its fence.
func (m *memStore) writeEntry(
	fence namespace.Fence,
	scope func() (namespace.Name, error),
	e audit.Entry,
	change func() error,
) error {
	var ns namespace.Name

	return m.WriteEntries(fence, func() (namespace.Name, error) {
		var err error

		ns, err = scope()

		return ns, err
	}, func() ([]audit.Entry, func() error, error) {
		if e.Namespace != ns {
			return nil, nil, fmt.Errorf("%w: the audit entry is not in the scope %q", notify.ErrInvalid, ns)
		}

		return []audit.Entry{e}, change, nil
	})
}

// check reports whether Enqueue skips d, because a stored delivery or one
// of add has its scope, notification, subscription and contact. It
// returns ErrNotFound for the ID of a stored delivery of another scope,
// and ErrInvalid for the ID of a stored delivery of the scope or of add.
func (m *memStore) check(d notify.Delivery, add map[string]notify.Delivery) (bool, error) {
	if err := m.checkReferences(d); err != nil {
		return false, err
	}

	same := func(o notify.Delivery) bool {
		return o.Scope.SameID(d.Scope) && o.Notification == d.Notification && o.Subscription == d.Subscription &&
			o.Contact == d.Contact
	}

	if slices.ContainsFunc(slices.Collect(maps.Values(m.deliveries)), same) ||
		slices.ContainsFunc(slices.Collect(maps.Values(add)), same) {
		return true, nil
	}

	old, stored := m.deliveries[d.ID]
	_, added := add[d.ID]

	switch {
	case stored && !old.Scope.SameID(d.Scope):
		return false, fmt.Errorf("enqueue %s: %w", d.ID, notify.ErrNotFound)
	case stored || added:
		return false, fmt.Errorf("enqueue %s: %w: the ID exists", d.ID, notify.ErrInvalid)
	default:
		return false, nil
	}
}

// destinationChanged reports whether s sends to another place than old: a
// new kind, target or secret.
func destinationChanged(old, s notify.Sink) bool {
	return old.Kind != s.Kind || s.SendsElsewhere(old.Target, old.SecretRefs)
}

// suspendSubscriptionsOf suspends each active subscription of the sink id
// and increments its version, so a put that read the subscription before
// the change gets ErrConflict. It appends one notice of each suspend, and
// skips each pending delivery to the sink. The caller holds the mutex of the domain.
func (m *memStore) suspendSubscriptionsOf(id string, version int64, e audit.Entry) error {
	var notices []notify.Notification

	for _, sid := range slices.Sorted(maps.Keys(m.subs)) {
		if sub := m.subs[sid]; sub.Sink == id && sub.State == notify.SubscriptionStateActive {
			notices = append(notices, notify.SinkChangedNotice(sub, version, e))
		}
	}

	// The check of the notices comes first, so a refused append changes
	// nothing. The append comes last, after the changes of the rows.
	add, err := m.planAppend(notices)
	if err != nil {
		return err
	}

	for sid := range m.subs {
		sub := m.subs[sid]
		if sub.Sink != id {
			continue
		}

		if sub.State == notify.SubscriptionStateActive {
			sub.State, sub.Reason = notify.SubscriptionStateSuspended, notify.ReasonSinkChanged
			sub.Version++
			m.subs[sid] = sub
		}
	}

	m.skipPending(id, e.At)

	m.commitAppend(add)

	return nil
}

// skipPending sets each pending delivery to the sink id to
// skipped at the time at, clears its claim, and increments its version. The
// caller holds the mutex of the domain.
func (m *memStore) skipPending(id string, at time.Time) {
	for did := range m.deliveries {
		d := m.deliveries[did]
		if d.Sink != id || !d.Scope.SameID(m.sinks[id].Scope) || d.State != notify.DeliveryPending {
			continue
		}

		d.State, d.Owner, d.LeaseUntil, d.DeliveredAt = notify.DeliverySkipped, "", time.Time{}, at
		d.Version++
		m.deliveries[did] = d
	}
}

// checkReferences returns ErrNotFound for a delivery that names a sink, a
// subscription or a notification of another scope. A row that the store does
// not hold is allowed.
func (m *memStore) checkReferences(d notify.Delivery) error {
	if s, ok := m.sinks[d.Sink]; ok && !s.Scope.SameID(d.Scope) {
		return fmt.Errorf("enqueue %s: sink %s: %w", d.ID, d.Sink, notify.ErrNotFound)
	}

	if s, ok := m.subs[d.Subscription]; ok && !s.Scope.SameID(d.Scope) {
		return fmt.Errorf("enqueue %s: subscription %s: %w", d.ID, d.Subscription, notify.ErrNotFound)
	}

	for i := range m.notifications {
		if n := m.notifications[i]; n.ID == d.Notification && !n.Scope.SameID(d.Scope) {
			return fmt.Errorf("enqueue %s: notification %s: %w", d.ID, d.Notification, notify.ErrNotFound)
		}
	}

	return nil
}

// sealedOf returns the sealed secret items of s in m. The caller holds the lock.
func sealedOf(m *memStore, s notify.Sink) []notify.SealedSecret {
	out := make([]notify.SealedSecret, 0, len(s.SecretRefs))

	for _, ref := range s.SecretRefs {
		out = append(out, notify.StoredSecret(s.Scope.Name(), s.ID, ref,
			m.secrets[secretKey{s.Scope.ID(), ref}].ciphertext))
	}

	return out
}

// holds reports whether the claim that returned held is live in m at now.
func holds(m *memStore, held notify.Delivery, now time.Time) bool {
	d := m.deliveries[held.ID]

	return d.State == notify.DeliveryPending && d.Version == held.Version && d.Owner == held.Owner &&
		d.LeaseUntil.After(now)
}
