package quotatest_test

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/quota"
	"opendustpan.org/opendustpan/internal/quota/quotatest"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// memCounter is the reference counter. One mutex stands for the row lock
// of the default adapter.
type memCounter struct {
	mu           sync.Mutex
	fences       map[namespace.Name]int64
	settled      map[quota.Key]int
	reservations map[quota.ReservationID]quota.Reservation
	requests     map[quota.Key][]time.Time
}

func newMemCounter() *memCounter {
	return &memCounter{
		mu:           sync.Mutex{},
		fences:       map[namespace.Name]int64{},
		settled:      map[quota.Key]int{},
		reservations: map[quota.ReservationID]quota.Reservation{},
		requests:     map[quota.Key][]time.Time{},
	}
}

func (m *memCounter) CreateNamespace(_ context.Context, name namespace.Name) (namespace.Fence, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.fences[name] = 1

	return namespace.Fence{Namespace: name, FailoverVersion: 1}, nil
}

func (m *memCounter) BumpFence(_ context.Context, fence namespace.Fence) (namespace.Fence, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.fences[fence.Namespace]++

	return namespace.Fence{Namespace: fence.Namespace, FailoverVersion: m.fences[fence.Namespace]}, nil
}

// CountRequestRows implements quotatest.Domain.
func (m *memCounter) CountRequestRows(_ context.Context, k quota.Key) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	return len(m.requests[k]), nil
}

// InTx runs fn under the mutex, on a copy of the state that replaces the
// state only when fn returns nil: the rollback of a SQL transaction.
func (m *memCounter) InTx(_ context.Context, fence namespace.Fence, fn func(tx quota.Tx) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.checkFence(fence); err != nil {
		return err
	}

	tx := &memTx{
		namespace:    fence.Namespace,
		settled:      maps.Clone(m.settled),
		reservations: maps.Clone(m.reservations),
		requests:     map[quota.Key][]time.Time{},
	}
	for k, v := range m.requests {
		tx.requests[k] = slices.Clone(v)
	}

	if err := fn(tx); err != nil {
		return err
	}

	m.settled, m.reservations, m.requests = tx.settled, tx.reservations, tx.requests

	return nil
}

func (m *memCounter) Settle(_ context.Context, id quota.ReservationID, fence namespace.Fence) error {
	return m.end(id, fence, quota.ReservationSettled)
}

func (m *memCounter) Release(_ context.Context, id quota.ReservationID, fence namespace.Fence) error {
	return m.end(id, fence, quota.ReservationReleased)
}

func (m *memCounter) Usage(_ context.Context, checks []quota.Check, at time.Time) ([]quota.Usage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	return usages(m.settled, m.reservations, m.requests, checks, at), nil
}

func (m *memCounter) SetSettled(_ context.Context, key quota.Key, count int, fence namespace.Fence) error {
	if key.Kind != quota.KindUnits || count < 0 {
		return fmt.Errorf("%w: settled count %d of %s", quota.ErrInvalid, count, key)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.checkFence(fence); err != nil {
		return err
	}

	if key.Namespace != fence.Namespace {
		return fmt.Errorf(
			"quota: %w: key names %q, fence names %q",
			namespace.ErrFenced,
			key.Namespace,
			fence.Namespace,
		)
	}

	m.settled[key] = count

	return nil
}

func (m *memCounter) checkFence(fence namespace.Fence) error {
	if m.fences[fence.Namespace] != fence.FailoverVersion {
		return fmt.Errorf("quota: %w", namespace.ErrFenced)
	}

	return nil
}

func usageOf(settled map[quota.Key]int, reservations map[quota.ReservationID]quota.Reservation,
	requests map[quota.Key][]time.Time, c quota.Check, at time.Time,
) quota.Usage {
	u := quota.Usage{Key: c.Key, Settled: 0, Reserved: 0, Requests: 0}

	if c.Key.Kind == quota.KindUnits {
		u.Settled = settled[c.Key]

		for _, r := range reservations {
			if r.State == quota.ReservationOpen && r.EndsAt.After(at) && slices.Contains(r.Keys, c.Key) {
				u.Reserved++
			}
		}
	}

	if c.Key.Kind == quota.KindRequests {
		for _, t := range requests[c.Key] {
			if t.After(at.Add(-c.Window)) && !t.After(at) {
				u.Requests++
			}
		}
	}

	return u
}

func usages(settled map[quota.Key]int, reservations map[quota.ReservationID]quota.Reservation,
	requests map[quota.Key][]time.Time, checks []quota.Check, at time.Time,
) []quota.Usage {
	out := make([]quota.Usage, 0, len(checks))
	for _, c := range checks {
		out = append(out, usageOf(settled, reservations, requests, c, at))
	}

	return out
}

// memTx is the state of one transaction of the reference counter.
type memTx struct {
	namespace    namespace.Name
	settled      map[quota.Key]int
	reservations map[quota.ReservationID]quota.Reservation
	requests     map[quota.Key][]time.Time
}

func (tx *memTx) Reserve(_ context.Context, r quota.Reservation, checks []quota.Check) (quota.Reservation, error) {
	if err := r.Validate(); err != nil {
		return quota.Reservation{}, err
	}

	if r.Namespace != tx.namespace {
		return quota.Reservation{}, fmt.Errorf(
			"quota: %w: reservation %s names %q, fence names %q", namespace.ErrFenced, r.ID, r.Namespace, tx.namespace,
		)
	}

	if err := tx.checkKeys(checks); err != nil {
		return quota.Reservation{}, err
	}

	// Each key of the reservation must be the key of one of the checks, so a
	// caller cannot count a key that no limit checked.
	for _, k := range r.Keys {
		if !slices.ContainsFunc(checks, func(c quota.Check) bool { return c.Key == k }) {
			return quota.Reservation{}, fmt.Errorf(
				"%w: no check covers key %s of reservation %s",
				quota.ErrInvalid,
				k,
				r.ID,
			)
		}
	}

	if have, ok := tx.reservations[r.ID]; ok {
		if !slices.Equal(have.Keys, r.Keys) {
			return quota.Reservation{}, fmt.Errorf("%w: %s", quota.ErrConflict, r.ID)
		}

		return have, nil
	}

	if x := quota.Evaluate(checks, usages(tx.settled, tx.reservations, tx.requests, checks, r.At), 1); x != nil {
		return quota.Reservation{}, &quota.ExceededError{Exceeded: x}
	}

	tx.reservations[r.ID] = r

	return r, nil
}

func (tx *memTx) Record(_ context.Context, at time.Time, checks []quota.Check) error {
	if err := tx.checkKeys(checks); err != nil {
		return err
	}

	for _, c := range checks {
		if c.Key.Kind != quota.KindRequests {
			return fmt.Errorf("%w: record of %s", quota.ErrInvalid, c.Key)
		}
	}

	// Prune once for each key, with the largest window among the checks that
	// share the key: a smaller window must not delete a row that a larger
	// window still counts.
	var keys []quota.Key

	windows := make(map[quota.Key]time.Duration, len(checks))
	for _, c := range checks {
		if _, ok := windows[c.Key]; !ok {
			keys = append(keys, c.Key)
		}

		if c.Window > windows[c.Key] {
			windows[c.Key] = c.Window
		}
	}

	for _, k := range keys {
		window := windows[k]
		tx.requests[k] = slices.DeleteFunc(tx.requests[k], func(t time.Time) bool {
			return !t.After(at.Add(-window))
		})
	}

	if x := quota.Evaluate(checks, usages(tx.settled, tx.reservations, tx.requests, checks, at), 1); x != nil {
		return &quota.ExceededError{Exceeded: x}
	}

	for _, c := range checks {
		tx.requests[c.Key] = append(tx.requests[c.Key], at)
	}

	return nil
}

func (tx *memTx) SetEnd(_ context.Context, id quota.ReservationID, endsAt time.Time) error {
	r, ok := tx.reservations[id]

	switch {
	case !ok:
		return fmt.Errorf("%w: %s", quota.ErrNotFound, id)
	case r.State != quota.ReservationOpen:
		return fmt.Errorf("%w: %s is %s", quota.ErrEnded, id, r.State)
	case !endsAt.After(r.At):
		return fmt.Errorf("%w: %s cannot end at %v, before its time %v", quota.ErrInvalid, id, endsAt, r.At)
	default:
	}

	r.EndsAt = endsAt
	tx.reservations[id] = r

	return nil
}

// checkKeys refuses a check whose key is of another namespace than the fence.
func (tx *memTx) checkKeys(checks []quota.Check) error {
	for _, c := range checks {
		if c.Key.Namespace != tx.namespace {
			return fmt.Errorf(
				"quota: %w: key %s names %q, fence names %q", namespace.ErrFenced, c.Key, c.Key.Namespace, tx.namespace,
			)
		}
	}

	return nil
}

func (m *memCounter) end(id quota.ReservationID, fence namespace.Fence, to quota.ReservationState) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.checkFence(fence); err != nil {
		return err
	}

	r, ok := m.reservations[id]

	switch {
	case !ok:
		return fmt.Errorf("%w: %s", quota.ErrNotFound, id)
	case r.State == to:
		return nil
	case r.State != quota.ReservationOpen:
		return fmt.Errorf("%w: %s is %s", quota.ErrEnded, id, r.State)
	default:
	}

	r.State = to
	m.reservations[id] = r

	if to == quota.ReservationSettled {
		for _, k := range r.Keys {
			m.settled[k]++
		}
	}

	return nil
}

func TestMemCounterConformance(t *testing.T) {
	t.Parallel()

	quotatest.Run(t, func(_ *testing.T) quotatest.Harness {
		c := newMemCounter()

		return quotatest.Harness{Counter: c, Domain: c}
	})
}
