package triggertest_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/triggerlimit"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/trigger"
	"opendustpan.org/opendustpan/pkg/trigger/triggertest"
)

type key struct {
	ns namespace.Name
	id trigger.ID
}

// errClockNotSet is the setup error of a fake whose clock no test injected.
var errClockNotSet = errors.New("the clock of the store is not set")

// mem is the reference adapter of Store and Dispatcher. It runs the suite, so
// each case runs before any SQL adapter exists. It keeps the audit log that a
// SQL adapter writes in the same transaction.
type mem struct {
	fences   map[namespace.Name]int64
	triggers map[key]trigger.Trigger
	next     map[key]time.Time
	audited  map[namespace.Name]int
	last     map[namespace.Name]audit.Entry
	// settings holds the installation settings as text, as the settings table
	// does. A missing key gives the default limit.
	settings map[string]string
	// removed holds the source units that a delete took away. Every other
	// source is live.
	removed map[graph.Unit]bool
	// classified holds the IDs of the principals with a classification.
	classified map[string]bool
	// now is the clock of the store. The harness injects a fixed clock, and
	// Harness.Now reads the same one. A mem without a clock fails its writes.
	now func() time.Time
	mu  sync.Mutex
}

func newMem() *mem {
	return &mem{
		fences:   map[namespace.Name]int64{},
		triggers: map[key]trigger.Trigger{},
		next:     map[key]time.Time{},
		audited:  map[namespace.Name]int{},
		last:     map[namespace.Name]audit.Entry{},
		settings: map[string]string{},
		removed:  map[graph.Unit]bool{},
		now:      nil,
		mu:       sync.Mutex{},

		classified: map[string]bool{},
	}
}

// Fence implements trigger.Fences.
func (m *mem) Fence(_ context.Context, ns namespace.Name) (namespace.Fence, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	v, ok := m.fences[ns]
	if !ok {
		return namespace.Fence{}, namespace.ErrNotFound
	}

	return namespace.Fence{Namespace: ns, FailoverVersion: v}, nil
}

func (m *mem) PutWithPool(ctx context.Context, t trigger.Trigger, f namespace.Fence, e audit.Entry) error {
	if err := checkUnbound(t); err != nil {
		return err
	}
	// The memory fixture has no runner pools.
	if t.Enabled {
		return runner.ErrPoolRequired
	}

	return m.Put(ctx, t, f, e)
}

func (*mem) PutBound(context.Context, trigger.Trigger, namespace.Fence, audit.Entry, trigger.Binding) error {
	return trigger.ErrRunAs
}

func checkUnbound(t trigger.Trigger) error {
	if t.RunAsID != "" {
		return trigger.ErrRunAs
	}
	if err := t.Validate(); err != nil {
		return fmt.Errorf("put: %w", err)
	}

	return nil
}

func (m *mem) Put(_ context.Context, t trigger.Trigger, fence namespace.Fence, e audit.Entry) error {
	if err := checkUnbound(t); err != nil {
		return err
	}
	if err := checkEntry(e, t.Unit.Namespace); err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.checkFence(fence, t.Unit.Namespace); err != nil {
		return err
	}

	k := key{ns: t.Unit.Namespace, id: t.ID}

	if err := m.checkCaps(k, t); err != nil {
		return err
	}

	if t.Kind == trigger.KindFollows && m.removed[t.Source] {
		return fmt.Errorf("put: the source: %w", trigger.ErrUnitGone)
	}

	// A stored row that fails Validate starts no plan, so it is no edge.
	valid := slices.DeleteFunc(m.inNamespace(k.ns), func(o trigger.Trigger) bool { return o.Validate() != nil })

	if err := trigger.CheckCycle(valid, t); err != nil {
		return fmt.Errorf("put: %w", err)
	}

	var prev *trigger.Trigger

	if old, found := m.triggers[k]; found {
		prev = &old
	}

	now, err := m.nowTime()
	if err != nil {
		return fmt.Errorf("put: %w", err)
	}

	slot, err := trigger.PutSlot(t, now, prev, m.next[k])
	if err != nil {
		return fmt.Errorf("put: %w", err)
	}

	m.triggers[k] = t
	m.next[k] = slot
	m.audited[k.ns]++

	if e.ObjectID == "" {
		e.ObjectID = t.Unit.ID
	}

	m.last[k.ns] = e

	return nil
}

func (m *mem) Get(_ context.Context, ns namespace.Name, id trigger.ID) (trigger.Trigger, error) {
	if err := id.Validate(); err != nil {
		return trigger.Trigger{}, fmt.Errorf("get: %w", err)
	}

	if _, err := namespace.ParseName(string(ns)); err != nil {
		return trigger.Trigger{}, fmt.Errorf("get: %w: %w", trigger.ErrInvalid, err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	t, ok := m.triggers[key{ns: ns, id: id}]
	if !ok {
		return trigger.Trigger{}, trigger.ErrNotFound
	}

	if err := t.Validate(); err != nil {
		return trigger.Trigger{}, fmt.Errorf("get: %w", err)
	}

	return t, nil
}

func (m *mem) Stored(_ context.Context, ns namespace.Name, id trigger.ID) (trigger.Trigger, error) {
	if err := id.Validate(); err != nil {
		return trigger.Trigger{}, fmt.Errorf("stored: %w", err)
	}

	if _, err := namespace.ParseName(string(ns)); err != nil {
		return trigger.Trigger{}, fmt.Errorf("stored: %w: %w", trigger.ErrInvalid, err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	t, ok := m.triggers[key{ns: ns, id: id}]
	if !ok {
		return trigger.Trigger{}, trigger.ErrNotFound
	}

	return t, nil
}

func (m *mem) List(_ context.Context, unit graph.Unit) ([]trigger.Trigger, error) {
	if err := unit.Validate(); err != nil {
		return nil, fmt.Errorf("list: %w: %w", trigger.ErrInvalid, err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	var out []trigger.Trigger

	all := m.inNamespace(unit.Namespace)
	for i := range all {
		if all[i].Unit == unit {
			if err := all[i].Validate(); err != nil {
				return nil, fmt.Errorf("list: %w", err)
			}

			out = append(out, all[i])
		}
	}

	return out, nil
}

func (m *mem) Followers(_ context.Context, source graph.Unit) ([]trigger.Trigger, error) {
	if err := source.Validate(); err != nil {
		return nil, fmt.Errorf("followers: %w: %w", trigger.ErrInvalid, err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	var out []trigger.Trigger

	all := m.inNamespace(source.Namespace)
	for i := range all {
		if t := &all[i]; t.Kind == trigger.KindFollows && t.Enabled && t.Source == source {
			out = append(out, *t)
		}
	}

	return out, nil
}

func (m *mem) Delete(_ context.Context, ns namespace.Name, id trigger.ID, fence namespace.Fence, e audit.Entry) error {
	if err := id.Validate(); err != nil {
		return fmt.Errorf("delete: %w", err)
	}

	if _, err := namespace.ParseName(string(ns)); err != nil {
		return fmt.Errorf("delete: %w: %w", trigger.ErrInvalid, err)
	}

	if err := checkEntry(e, ns); err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.checkFence(fence, ns); err != nil {
		return err
	}

	k := key{ns: ns, id: id}
	stored, ok := m.triggers[k]
	if !ok {
		return trigger.ErrNotFound
	}

	delete(m.triggers, k)
	delete(m.next, k)
	m.audited[ns]++

	if e.ObjectID == "" {
		e.ObjectID = stored.Unit.ID
	}

	m.last[ns] = e

	return nil
}

// NextSlot implements trigger.Store.
func (m *mem) NextSlot(_ context.Context, ns namespace.Name, id trigger.ID) (time.Time, error) {
	if err := id.Validate(); err != nil {
		return time.Time{}, fmt.Errorf("next slot: %w", err)
	}

	if _, err := namespace.ParseName(string(ns)); err != nil {
		return time.Time{}, fmt.Errorf("next slot: %w: %w", trigger.ErrInvalid, err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	k := key{ns: ns, id: id}
	if _, ok := m.triggers[k]; !ok {
		return time.Time{}, trigger.ErrNotFound
	}

	return m.next[k], nil
}

// ClaimDue implements trigger.Store.
func (m *mem) ClaimDue(_ context.Context, c trigger.Claim, fence namespace.Fence, e audit.Entry) error {
	if err := c.Validate(); err != nil {
		return fmt.Errorf("claim: %w", err)
	}

	if err := checkEntry(e, c.Namespace); err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.checkFence(fence, c.Namespace); err != nil {
		return err
	}

	k := key{ns: c.Namespace, id: c.Trigger}

	t, ok := m.triggers[k]
	if !ok {
		return trigger.ErrNotFound
	}

	now, err := m.nowTime()
	if err != nil {
		return fmt.Errorf("claim: %w", err)
	}

	next, err := trigger.CheckClaim(c, t, m.next[k], now)
	if err != nil {
		return fmt.Errorf("claim: %w", err)
	}

	m.next[k] = next
	m.audited[c.Namespace]++

	e.ObjectID = t.Unit.ID
	m.last[c.Namespace] = e

	return nil
}

// LimitUsage implements trigger.LimitReader.
func (m *mem) LimitUsage(_ context.Context, u, source graph.Unit) (trigger.LimitUsage, error) {
	if err := u.Validate(); err != nil {
		return trigger.LimitUsage{}, fmt.Errorf("%w: unit: %w", trigger.ErrInvalid, err)
	}

	zero := graph.Unit{Namespace: "", Tool: "", ID: ""}
	if source != zero {
		if err := source.Validate(); err != nil {
			return trigger.LimitUsage{}, fmt.Errorf("%w: source: %w", trigger.ErrInvalid, err)
		}

		if source.Namespace != u.Namespace {
			return trigger.LimitUsage{}, fmt.Errorf("%w: source of another namespace", trigger.ErrInvalid)
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	usage, err := m.limits()
	if err != nil {
		return trigger.LimitUsage{}, err
	}

	for k := range m.triggers {
		row := m.triggers[k]
		if row.Unit == u {
			usage.UnitCount++
		}

		if source != zero && row.Kind == trigger.KindFollows && row.Source == source {
			usage.SourceCount++
		}
	}

	return usage, nil
}

// nowTime returns the injected clock of the fake. A mem without a clock is a
// setup error: its writes fail instead of reading the clock of the process.
func (m *mem) nowTime() (time.Time, error) {
	if m.now == nil {
		return time.Time{}, errClockNotSet
	}

	return m.now().UTC(), nil
}

// checkEntry refuses an audit entry that is not valid or names another
// namespace than ns.
func checkEntry(e audit.Entry, ns namespace.Name) error {
	if err := e.Validate(); err != nil {
		return fmt.Errorf("audit entry: %w", err)
	}

	if e.Namespace != ns {
		return fmt.Errorf("%w: the entry names namespace %q, not %q", audit.ErrInvalidEntry, e.Namespace, ns)
	}

	return nil
}

func (m *mem) checkFence(f namespace.Fence, ns namespace.Name) error {
	if f.Namespace != ns || m.fences[ns] != f.FailoverVersion {
		return fmt.Errorf("fence of %q: %w", ns, namespace.ErrFenced)
	}

	return nil
}

// inNamespace returns the triggers of ns.
func (m *mem) inNamespace(ns namespace.Name) []trigger.Trigger {
	var out []trigger.Trigger

	for _, k := range slices.SortedFunc(maps.Keys(m.triggers), func(a, b key) int { return strings.Compare(string(a.id), string(b.id)) }) {
		if k.ns == ns {
			out = append(out, m.triggers[k])
		}
	}

	return out
}

// storeRaw writes t without Validate and without the cycle check.
func (m *mem) storeRaw(t trigger.Trigger) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.triggers[key{ns: t.Unit.Namespace, id: t.ID}] = t
}

func TestConformance(t *testing.T) {
	t.Parallel()

	triggertest.Run(t, func(_ *testing.T, starter trigger.Starter) triggertest.Harness {
		clock := time.UnixMilli(1_700_000_000_000).UTC()

		m := newMem()
		m.now = func() time.Time { return clock }

		doubles := triggertest.NewDoubles()

		dispatcher, err := doubles.Dispatcher(m, starter, m)
		if err != nil {
			t.Fatalf("dispatcher: %v", err)
		}

		return triggertest.Harness{
			Store:      m,
			Dispatcher: dispatcher,
			Doubles:    doubles,
			Now:        func(_ *testing.T) time.Time { return clock },
			Namespace: func(_ *testing.T, name string) namespace.Fence {
				m.mu.Lock()
				defer m.mu.Unlock()

				m.fences[namespace.Name(name)] = 1

				return namespace.Fence{Namespace: namespace.Name(name), FailoverVersion: 1}
			},
			StoreRaw: func(_ *testing.T, tr trigger.Trigger) { m.storeRaw(tr) },
			RemoveSource: func(_ *testing.T, u graph.Unit) {
				m.mu.Lock()
				defer m.mu.Unlock()

				m.removed[u] = true
			},
			Classify: func(_ *testing.T, principalID string) {
				m.mu.Lock()
				defer m.mu.Unlock()

				m.classified[principalID] = true
			},
			Limits: m,
			SetLimit: func(_ *testing.T, k, value string) {
				m.mu.Lock()
				defer m.mu.Unlock()

				m.settings[k] = value
			},
			SetNextSlot: func(t *testing.T, ns namespace.Name, id trigger.ID, slot time.Time) {
				t.Helper()

				m.mu.Lock()
				defer m.mu.Unlock()

				m.next[key{ns: ns, id: id}] = slot
			},
			Audited: func(_ *testing.T, ns string) int {
				m.mu.Lock()
				defer m.mu.Unlock()

				return m.audited[namespace.Name(ns)]
			},
			LastAudit: func(_ *testing.T, ns string) audit.Entry {
				m.mu.Lock()
				defer m.mu.Unlock()

				return m.last[namespace.Name(ns)]
			},
		}
	})
}

// checkCaps checks the author, the stored trigger and the limits.
func (m *mem) checkCaps(k key, tr trigger.Trigger) error {
	if m.classified[tr.LastSaverID] {
		return fmt.Errorf("put: %w", trigger.ErrSaverClassified)
	}

	old, found := m.triggers[k]
	if found && (old.Unit != tr.Unit || old.Kind != tr.Kind) {
		return fmt.Errorf("%w: a trigger keeps its unit and its kind", trigger.ErrInvalid)
	}

	limits, err := m.limits()
	if err != nil {
		return err
	}

	unitLimit, sourceLimit := limits.UnitLimit, limits.SourceLimit
	counts := m.countAssignments(tr)
	if !found && counts.units >= unitLimit {
		return &trigger.LimitError{Limit: unitLimit, Followers: false}
	}
	if tr.Kind == trigger.KindFollows && old.Source != tr.Source && counts.followers >= sourceLimit {
		return &trigger.LimitError{Limit: sourceLimit, Followers: true}
	}
	return nil
}

// limits returns both effective limits. A stored value that is not a
// positive whole number fails, as in a SQL adapter.
func (m *mem) limits() (trigger.LimitUsage, error) {
	read := func(k string, fallback int) (int, error) {
		raw, ok := m.settings[k]
		if !ok {
			return fallback, nil
		}

		n, parseErr := triggerlimit.Parse(raw)
		if parseErr != nil {
			return 0, fmt.Errorf("invalid stored %s: %w", k, parseErr)
		}

		return n, nil
	}

	unitLimit, err := read(triggerlimit.UnitKey, triggerlimit.UnitDefault)
	if err != nil {
		return trigger.LimitUsage{}, err
	}

	sourceLimit, err := read(triggerlimit.SourceKey, triggerlimit.SourceDefault)
	if err != nil {
		return trigger.LimitUsage{}, err
	}

	return trigger.LimitUsage{UnitLimit: unitLimit, UnitCount: 0, SourceLimit: sourceLimit, SourceCount: 0}, nil
}

type assignmentCounts struct {
	units, followers int
}

func (m *mem) countAssignments(tr trigger.Trigger) assignmentCounts {
	var counts assignmentCounts
	for id := range m.triggers {
		row := m.triggers[id]
		if row.Unit == tr.Unit {
			counts.units++
		}
		if row.Kind == trigger.KindFollows && row.Source == tr.Source {
			counts.followers++
		}
	}
	return counts
}
