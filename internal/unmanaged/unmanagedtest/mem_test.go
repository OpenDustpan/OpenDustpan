package unmanagedtest_test

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/unmanaged"
	"opendustpan.org/opendustpan/internal/unmanaged/unmanagedtest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/namespace"
)

type indexed struct {
	entries []unmanaged.IndexEntry
	seq     int64
	deleted bool
}

// mem is the reference adapter of the three ports. It runs the suite, so
// each case runs before any SQL adapter exists.
type mem struct {
	fences     map[namespace.Name]int64
	pools      map[namespace.Name]map[string]string
	ids        map[namespace.Name]int
	gone       map[int]bool
	links      map[int]map[int]bool
	index      map[graph.Unit]*indexed
	findings   map[namespace.Name]map[unmanaged.ResourceKey]*unmanaged.Finding
	seen       map[string]map[unmanaged.ResourceKey]bool
	rules      map[namespace.Name]map[string]unmanaged.IgnoreRule
	targets    map[namespace.Name]map[string]unmanaged.Target
	scans      map[namespace.Name][]*unmanaged.Scan
	reportKeys map[string]string
	scanClaims map[string]durable.Claim
	// opStates is the state of the durable operation of each claimed sweep:
	// running after the claim, succeeded after an upload, failed after a fail.
	opStates map[durable.ID]durable.State
	audited  []audit.Entry
	next     int
	mu       sync.Mutex
	// clock gives the time of a claim check. The suite sets the expiry of a
	// claim against the clock of the process, so the reference adapter reads
	// the same clock through this field.
	clock func() time.Time
}

func newMem() *mem {
	return &mem{
		fences:     map[namespace.Name]int64{},
		pools:      map[namespace.Name]map[string]string{},
		ids:        map[namespace.Name]int{},
		gone:       map[int]bool{},
		links:      map[int]map[int]bool{},
		index:      map[graph.Unit]*indexed{},
		findings:   map[namespace.Name]map[unmanaged.ResourceKey]*unmanaged.Finding{},
		seen:       map[string]map[unmanaged.ResourceKey]bool{},
		rules:      map[namespace.Name]map[string]unmanaged.IgnoreRule{},
		targets:    map[namespace.Name]map[string]unmanaged.Target{},
		scans:      map[namespace.Name][]*unmanaged.Scan{},
		reportKeys: map[string]string{},
		scanClaims: map[string]durable.Claim{},
		opStates:   map[durable.ID]durable.State{},
		audited:    nil,
		next:       0,
		mu:         sync.Mutex{},
		clock:      time.Now,
	}
}

func checkKey(k unmanaged.ResourceKey) error {
	n, err := unmanaged.NormalizeKey(k)
	if err != nil {
		return err
	}

	if n != k {
		return fmt.Errorf("%w: not in normal form", unmanaged.ErrInvalidKey)
	}

	return nil
}

// Index.

func (m *mem) ReplaceUnit(
	_ context.Context, unit graph.Unit, seq int64, entries []unmanaged.IndexEntry, fence namespace.Fence,
) error {
	if err := unit.Validate(); err != nil {
		return err
	}

	if len(entries) > unmanaged.MaxIndexEntries {
		return unmanaged.ErrLimit
	}

	for _, e := range entries {
		for _, k := range e.Keys {
			if err := checkKey(k); err != nil {
				return err
			}
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.fenced(fence); err != nil {
		return err
	}

	cur := m.index[unit]
	if cur != nil && cur.seq > seq {
		return nil
	}

	deleted := cur != nil && cur.deleted
	m.index[unit] = &indexed{entries: slices.Clone(entries), seq: seq, deleted: deleted}

	return nil
}

func (m *mem) SetDeleted(_ context.Context, unit graph.Unit, deleted bool, fence namespace.Fence) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.fenced(fence); err != nil {
		return err
	}

	if cur := m.index[unit]; cur != nil {
		cur.deleted = deleted
	}

	return nil
}

func (m *mem) DropUnit(_ context.Context, unit graph.Unit, fence namespace.Fence) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.fenced(fence); err != nil {
		return err
	}

	delete(m.index, unit)

	return nil
}

func (m *mem) Holders(
	_ context.Context,
	ns namespace.Name,
	keys []unmanaged.ResourceKey,
) (map[unmanaged.ResourceKey][]unmanaged.Holder, error) {
	if len(keys) == 0 || len(keys) > unmanaged.MaxLookup {
		return nil, fmt.Errorf("%w: batch of %d", unmanaged.ErrInvalidKey, len(keys))
	}

	for _, k := range keys {
		if err := checkKey(k); err != nil {
			return nil, err
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	all := m.allHolders(ns)
	out := map[unmanaged.ResourceKey][]unmanaged.Holder{}

	for _, k := range keys {
		if hs, ok := all[k]; ok {
			out[k] = hs
		}
	}

	return out, nil
}

// contested reports whether the key of holders hs is contested in ns: a
// unit of ns holds it, and two or more live units hold it, or only deleted
// units hold it.
func contested(ns namespace.Name, hs []unmanaged.Holder) bool {
	here, live, deleted := false, map[graph.Unit]bool{}, false

	for _, h := range hs {
		here = here || h.Unit.Namespace == ns
		if h.Deleted {
			deleted = true
		} else {
			live[h.Unit] = true
		}
	}

	return here && (len(live) >= 2 || (len(live) == 0 && deleted))
}

func (m *mem) Contested(
	_ context.Context, ns namespace.Name, after unmanaged.ResourceKey, limit int,
) ([]unmanaged.Contest, error) {
	if after != (unmanaged.ResourceKey{Provider: "", ID: ""}) {
		if err := checkKey(after); err != nil {
			return nil, err
		}
	}

	if limit < 1 || limit > unmanaged.MaxLookup {
		return nil, fmt.Errorf("%w: limit %d", unmanaged.ErrInvalidKey, limit)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	var out []unmanaged.Contest

	for k, hs := range m.allHolders(ns) {
		if after != (unmanaged.ResourceKey{Provider: "", ID: ""}) && k.String() <= after.String() {
			continue
		}

		if contested(ns, hs) {
			out = append(out, unmanaged.Contest{Key: k, Holders: hs})
		}
	}

	slices.SortFunc(out, func(a, b unmanaged.Contest) int { return cmp.Compare(a.Key.String(), b.Key.String()) })

	if len(out) > limit {
		out = out[:limit]
	}

	return out, nil
}

// FindingStore.

func (m *mem) Record(
	_ context.Context, scan unmanaged.Scan, obs []unmanaged.Observation, now time.Time, fence namespace.Fence,
) (unmanaged.ScanCounts, error) {
	var counts unmanaged.ScanCounts

	if len(obs) > unmanaged.MaxObservations {
		return counts, fmt.Errorf("%w: %d observations, at most %d",
			unmanaged.ErrLimit, len(obs), unmanaged.MaxObservations)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.fenced(fence); err != nil {
		return counts, err
	}

	s := m.scanOf(scan.Namespace, scan.ID)
	if s == nil {
		return counts, unmanaged.ErrNotFound
	}

	if s.Status != unmanaged.ScanMatching {
		return counts, unmanaged.ErrTransition
	}

	if m.seen[s.ID] == nil {
		m.seen[s.ID] = map[unmanaged.ResourceKey]bool{}
	}

	for _, o := range obs {
		if err := checkKey(o.Key); err != nil {
			return counts, err
		}

		if m.seen[s.ID][o.Key] {
			continue
		}

		m.seen[s.ID][o.Key] = true
		counts.Records++
		m.observe(*s, o, now, &counts)
	}

	return counts, nil
}

func (m *mem) ResolveUnseen(_ context.Context, scan unmanaged.Scan, _ time.Time, fence namespace.Fence) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.fenced(fence); err != nil {
		return 0, err
	}

	s := m.scanOf(scan.Namespace, scan.ID)
	if s == nil {
		return 0, unmanaged.ErrNotFound
	}

	var n int64

	for k, f := range m.findings[s.Namespace] {
		if m.seen[s.ID][k] || f.Status == unmanaged.StatusResolved {
			continue
		}

		if resolvesUnseen(*s, *f) {
			m.move(f, unmanaged.EventResolve)
			n++
		}
	}

	return n, nil
}

// resolvesUnseen reports whether finding f, which sweep s did not see,
// resolves.
func resolvesUnseen(s unmanaged.Scan, f unmanaged.Finding) bool {
	switch s.Kind {
	case unmanaged.ScanCloud:
		return f.Kind != unmanaged.KindManagedTwice &&
			slices.ContainsFunc(s.Scopes, func(sc unmanaged.ReportScope) bool {
				return unmanaged.Covers(sc, f)
			})
	case unmanaged.ScanState:
		return f.Kind == unmanaged.KindManagedTwice
	default:
		// No other kind of sweep exists.
		return false
	}
}

func (m *mem) Get(_ context.Context, ns namespace.Name, id string) (unmanaged.Finding, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, f := range m.findings[ns] {
		if f.ID == id {
			return *f, nil
		}
	}

	return unmanaged.Finding{}, unmanaged.ErrNotFound
}

func (m *mem) List(
	_ context.Context, ns namespace.Name, flt unmanaged.Filter, after string, limit int,
) ([]unmanaged.Finding, error) {
	if limit < 1 || limit > unmanaged.MaxPage {
		return nil, fmt.Errorf("%w: limit %d", unmanaged.ErrLimit, limit)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	all := make([]unmanaged.Finding, 0, len(m.findings[ns]))

	for _, f := range m.findings[ns] {
		if selects(flt, *f) {
			all = append(all, *f)
		}
	}

	slices.SortFunc(all, func(a, b unmanaged.Finding) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Key.String(), b.Key.String()))
	})

	if after != "" {
		i := slices.IndexFunc(all, func(f unmanaged.Finding) bool { return f.ID == after })
		if i < 0 {
			return nil, unmanaged.ErrNotFound
		}

		all = all[i+1:]
	}

	if len(all) > limit {
		all = all[:limit]
	}

	return all, nil
}

func selects(flt unmanaged.Filter, f unmanaged.Finding) bool {
	switch {
	case len(flt.Kinds) > 0 && !slices.Contains(flt.Kinds, f.Kind),
		len(flt.Statuses) > 0 && !slices.Contains(flt.Statuses, f.Status),
		flt.Unit != nil && !slices.Contains(f.Units, *flt.Unit),
		flt.Provider != "" && flt.Provider != f.Key.Provider,
		flt.Scope != "" && flt.Scope != f.Scope,
		flt.Type != "" && flt.Type != f.Type:
		return false
	}

	return true
}

// checkChange reports whether c is valid for ev at now: an ignore needs a
// valid ignore.
func checkChange(ev unmanaged.Event, c unmanaged.Change, now time.Time) error {
	if ev != unmanaged.EventIgnore {
		return nil
	}

	if c.Ignore == nil {
		return unmanaged.ErrInvalidReason
	}

	return unmanaged.CheckIgnore(*c.Ignore, now)
}

//nolint:revive // The signature of the unmanaged.FindingStore port.
func (m *mem) Act(
	_ context.Context, ns namespace.Name, id string, from unmanaged.Status, ev unmanaged.Event, c unmanaged.Change,
	fence namespace.Fence, e audit.Entry,
) (unmanaged.Finding, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.fenced(fence); err != nil {
		return unmanaged.Finding{}, err
	}

	var f *unmanaged.Finding

	for _, x := range m.findings[ns] {
		if x.ID == id {
			f = x
		}
	}

	if f == nil {
		return unmanaged.Finding{}, unmanaged.ErrNotFound
	}

	if f.Status != from {
		return unmanaged.Finding{}, unmanaged.ErrStatusChanged
	}

	if _, err := unmanaged.Next(f.Status, ev); err != nil {
		return unmanaged.Finding{}, err
	}

	if err := checkChange(ev, c, e.At); err != nil {
		return unmanaged.Finding{}, err
	}

	m.move(f, ev)

	if ev == unmanaged.EventIgnore {
		ig := *c.Ignore
		f.Ignore = &ig
	}

	if ev == unmanaged.EventAct && c.Pending != nil {
		p := *c.Pending
		f.Pending = &p
	}

	m.audited = append(m.audited, e)

	return *f, nil
}

func (m *mem) ExpireIgnores(_ context.Context, ns namespace.Name, now time.Time, fence namespace.Fence) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.fenced(fence); err != nil {
		return 0, err
	}

	var n int64

	for _, f := range m.findings[ns] {
		if f.Status == unmanaged.StatusIgnored && f.Ignore != nil && !f.Ignore.Until.IsZero() &&
			!now.Before(f.Ignore.Until) {
			m.move(f, unmanaged.EventIgnoreExpired)
			n++
		}
	}

	return n, nil
}

func (m *mem) ExpirePending(_ context.Context, ns namespace.Name, now time.Time, fence namespace.Fence) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.fenced(fence); err != nil {
		return 0, err
	}

	var n int64

	for _, f := range m.findings[ns] {
		if f.Status == unmanaged.StatusPending && f.Pending != nil &&
			!f.Pending.Until.After(now) {
			m.move(f, unmanaged.EventPendingExpired)
			n++
		}
	}

	return n, nil
}

func (m *mem) PutRule(
	_ context.Context,
	r unmanaged.IgnoreRule,
	now time.Time,
	fence namespace.Fence,
	e audit.Entry,
) error {
	if err := r.Validate(now); err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.fenced(fence); err != nil {
		return err
	}

	if m.rules[r.Namespace] == nil {
		m.rules[r.Namespace] = map[string]unmanaged.IgnoreRule{}
	}

	switch {
	case m.rules[r.Namespace][r.ID].ID != "":
		return unmanaged.ErrAlreadyExists
	case len(m.rules[r.Namespace]) >= unmanaged.MaxRules:
		return unmanaged.ErrLimit
	}

	m.rules[r.Namespace][r.ID] = r
	m.audited = append(m.audited, e)

	return nil
}

func (m *mem) DeleteRule(_ context.Context, ns namespace.Name, id string, fence namespace.Fence, e audit.Entry) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.fenced(fence); err != nil {
		return err
	}

	if _, ok := m.rules[ns][id]; !ok {
		return unmanaged.ErrNotFound
	}

	delete(m.rules[ns], id)
	m.audited = append(m.audited, e)

	return nil
}

func (m *mem) Rules(_ context.Context, ns namespace.Name) ([]unmanaged.IgnoreRule, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	out := make([]unmanaged.IgnoreRule, 0, len(m.rules[ns]))
	for _, id := range slices.Sorted(maps.Keys(m.rules[ns])) {
		out = append(out, m.rules[ns][id])
	}

	return out, nil
}

// ScanStore.

func (m *mem) CreateTarget(_ context.Context, t unmanaged.Target, fence namespace.Fence, e audit.Entry) error {
	if err := t.Validate(); err != nil {
		return err
	}

	if t.Namespace != fence.Namespace {
		return fmt.Errorf("%w: target names %q, fence names %q", namespace.ErrFenced, t.Namespace, fence.Namespace)
	}

	if e.Namespace != fence.Namespace {
		return fmt.Errorf("%w: entry names %q, fence names %q", audit.ErrInvalidEntry, e.Namespace, fence.Namespace)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.fenced(fence); err != nil {
		return err
	}

	switch {
	case m.pools[t.Namespace][t.Pool] != unmanagedtest.PurposeSweeps:
		return fmt.Errorf("%w: the pool is not a sweep pool of the namespace", unmanaged.ErrInvalidTarget)
	case m.targets[t.Namespace][t.Name].Name != "":
		return unmanaged.ErrAlreadyExists
	case len(m.targets[t.Namespace]) >= unmanaged.MaxTargets:
		return unmanaged.ErrLimit
	}

	if m.targets[t.Namespace] == nil {
		m.targets[t.Namespace] = map[string]unmanaged.Target{}
	}

	t.ID = m.id("utg")
	m.targets[t.Namespace][t.Name] = t
	m.audited = append(m.audited, e)

	return nil
}

func (m *mem) UpdateTarget(_ context.Context, t unmanaged.Target, fence namespace.Fence, e audit.Entry) error {
	if err := t.Validate(); err != nil {
		return err
	}

	if t.Namespace != fence.Namespace {
		return fmt.Errorf("%w: target names %q, fence names %q", namespace.ErrFenced, t.Namespace, fence.Namespace)
	}

	if e.Namespace != fence.Namespace {
		return fmt.Errorf("%w: entry names %q, fence names %q", audit.ErrInvalidEntry, e.Namespace, fence.Namespace)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.fenced(fence); err != nil {
		return err
	}

	old, ok := m.targets[t.Namespace][t.Name]
	if !ok {
		return unmanaged.ErrNotFound
	}

	if m.pools[t.Namespace][t.Pool] != unmanagedtest.PurposeSweeps {
		return fmt.Errorf("%w: the pool is not a sweep pool of the namespace", unmanaged.ErrInvalidTarget)
	}

	t.ID = old.ID
	m.targets[t.Namespace][t.Name] = t
	m.audited = append(m.audited, e)

	return nil
}

func (m *mem) DeleteTarget(
	_ context.Context,
	ns namespace.Name,
	name string,
	fence namespace.Fence,
	e audit.Entry,
) error {
	// Defense in depth: the service checks the names of a request too. This
	// check stays so that the reference adapter refuses what the SQL adapters
	// refuse. It does not rely on the service.
	if err := unmanaged.CheckTargetName(ns, name); err != nil {
		return err
	}

	if ns != fence.Namespace {
		return fmt.Errorf("%w: target names %q, fence names %q", namespace.ErrFenced, ns, fence.Namespace)
	}

	if e.Namespace != fence.Namespace {
		return fmt.Errorf("%w: entry names %q, fence names %q", audit.ErrInvalidEntry, e.Namespace, fence.Namespace)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.fenced(fence); err != nil {
		return err
	}

	gone, ok := m.targets[ns][name]
	if !ok {
		return unmanaged.ErrNotFound
	}

	delete(m.targets[ns], name)

	for _, s := range m.scans[ns] {
		if s.TargetID == gone.ID && !s.Status.Terminal() {
			if to, err := unmanaged.NextScan(s.Kind, s.Status, unmanaged.ScanEventCancel); err == nil {
				s.Status = to
			}
		}
	}

	m.audited = append(m.audited, e)

	return nil
}

func (m *mem) Targets(_ context.Context, ns namespace.Name) ([]unmanaged.Target, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	out := make([]unmanaged.Target, 0, len(m.targets[ns]))
	for _, n := range slices.Sorted(maps.Keys(m.targets[ns])) {
		out = append(out, m.targets[ns][n])
	}

	return out, nil
}

func (m *mem) StartScan(
	_ context.Context,
	s unmanaged.Scan,
	fence namespace.Fence,
	e audit.Entry,
) (unmanaged.Scan, error) {
	// Defense in depth: the service builds the sweep from checked input. This
	// check stays so that the reference adapter refuses what the SQL adapters
	// refuse. It does not rely on the service.
	if err := s.CheckStart(); err != nil {
		return unmanaged.Scan{}, err
	}

	if s.Namespace != fence.Namespace {
		return unmanaged.Scan{}, fmt.Errorf("%w: sweep names %q, fence names %q",
			namespace.ErrFenced, s.Namespace, fence.Namespace)
	}

	if e.Namespace != fence.Namespace {
		return unmanaged.Scan{}, fmt.Errorf("%w: entry names %q, fence names %q",
			audit.ErrInvalidEntry, e.Namespace, fence.Namespace)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.fenced(fence); err != nil {
		return unmanaged.Scan{}, err
	}

	s.TargetID = ""

	if s.Kind == unmanaged.ScanCloud {
		t, ok := m.targets[s.Namespace][s.Target]
		if !ok {
			return unmanaged.Scan{}, unmanaged.ErrNotFound
		}

		// The pool may be gone or changed since the target was saved.
		if m.pools[s.Namespace][t.Pool] != unmanagedtest.PurposeSweeps {
			return unmanaged.Scan{}, fmt.Errorf("%w: the pool is not a sweep pool of the namespace",
				unmanaged.ErrInvalidTarget)
		}

		s.TargetID = t.ID
	}

	for _, x := range m.scans[s.Namespace] {
		if x.TargetID == s.TargetID && x.Kind == s.Kind && !x.Status.Terminal() {
			return unmanaged.Scan{}, unmanaged.ErrScanBusy
		}
	}

	s.ID, s.Status = m.id("scn"), unmanaged.ScanQueued
	stored := s
	m.scans[s.Namespace] = append(m.scans[s.Namespace], &stored)
	m.audited = append(m.audited, e)

	return s, nil
}

func (m *mem) AdvanceScan(
	_ context.Context, a unmanaged.ScanAdvance, fence namespace.Fence, e audit.Entry,
) (unmanaged.Scan, error) {
	// Defense in depth: the service and the runner protocol check the sweep ID
	// and the event too. This check stays so that the reference adapter
	// refuses what the SQL adapters refuse. It does not rely on them.
	if err := unmanaged.CheckAdvance(a); err != nil {
		return unmanaged.Scan{}, err
	}

	if a.Namespace != fence.Namespace {
		return unmanaged.Scan{}, fmt.Errorf("%w: sweep names %q, fence names %q",
			namespace.ErrFenced, a.Namespace, fence.Namespace)
	}

	if e.Namespace != fence.Namespace {
		return unmanaged.Scan{}, fmt.Errorf("%w: entry names %q, fence names %q",
			audit.ErrInvalidEntry, e.Namespace, fence.Namespace)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.fenced(fence); err != nil {
		return unmanaged.Scan{}, err
	}

	s := m.scanOf(a.Namespace, a.ID)
	if s == nil {
		return unmanaged.Scan{}, unmanaged.ErrNotFound
	}

	to, err := unmanaged.NextScan(s.Kind, s.Status, a.Event)
	if err != nil {
		return unmanaged.Scan{}, err
	}

	s.Status = to

	if applyAdvanceScanUpdate(s, a, e.At) {
		m.audited = append(m.audited, e)
	}

	return *s, nil
}

func applyAdvanceScanUpdate(s *unmanaged.Scan, a unmanaged.ScanAdvance, at time.Time) bool {
	if a.Update.Scopes != nil {
		s.Scopes = slices.Clone(a.Update.Scopes)
	}

	if a.Update.Counts != nil {
		s.Counts = *a.Update.Counts
	}

	if a.Update.Reason != "" {
		s.Reason = a.Update.Reason
	}

	if s.Status.Terminal() {
		s.EndedAt = at
	}

	return a.Event == unmanaged.ScanEventDispatch || a.Event == unmanaged.ScanEventClaim ||
		a.Event == unmanaged.ScanEventRelease || s.Status.Terminal()
}

func (m *mem) Scan(_ context.Context, ns namespace.Name, id string) (unmanaged.Scan, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if s := m.scanOf(ns, id); s != nil {
		return *s, nil
	}

	return unmanaged.Scan{}, unmanaged.ErrNotFound
}

func (m *mem) Scans(_ context.Context, ns namespace.Name, target, after string, limit int) ([]unmanaged.Scan, error) {
	if limit < 1 || limit > unmanaged.MaxPage {
		return nil, fmt.Errorf("%w: limit %d", unmanaged.ErrLimit, limit)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	var out []unmanaged.Scan

	started := after == ""

	for _, s := range slices.Backward(m.scans[ns]) {
		if !started {
			started = s.ID == after

			continue
		}

		if target == "" || m.matchesTarget(ns, s, target) {
			out = append(out, *s)
		}

		if len(out) == limit {
			break
		}
	}

	return out, nil
}

// Links. A link holds the IDs of the two namespaces, never their names.

func (m *mem) Link(_ context.Context, a, b namespace.Name, e audit.Entry) error {
	if a == b {
		return unmanaged.ErrInvalidLink
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	ia, oka := m.ids[a]
	ib, okb := m.ids[b]

	if !oka || !okb || m.gone[ia] || m.gone[ib] {
		return unmanaged.ErrNotFound
	}

	for _, p := range [][2]int{{ia, ib}, {ib, ia}} {
		peers := m.links[p[0]]
		if peers == nil {
			peers = map[int]bool{}
			m.links[p[0]] = peers
		}

		peers[p[1]] = true
	}

	m.audited = append(m.audited, e)

	return nil
}

func (m *mem) Unlink(_ context.Context, a, b namespace.Name, e audit.Entry) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	ia, oka := m.ids[a]
	ib, okb := m.ids[b]

	if !oka || !okb || !m.links[ia][ib] {
		return unmanaged.ErrNotFound
	}

	delete(m.links[ia], ib)
	delete(m.links[ib], ia)
	m.audited = append(m.audited, e)

	return nil
}

func (m *mem) Linked(_ context.Context, ns namespace.Name) ([]namespace.Name, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	return slices.Sorted(maps.Keys(m.liveLinks(ns))), nil
}

func (m *mem) SetNamespaceDeleted(_ context.Context, ns namespace.Name, deleted bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	id, ok := m.ids[ns]
	if !ok {
		return unmanaged.ErrNotFound
	}

	m.gone[id] = deleted

	return nil
}

func (m *mem) DropNamespace(_ context.Context, ns namespace.Name, e audit.Entry) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	id, ok := m.ids[ns]
	if !ok {
		return unmanaged.ErrNotFound
	}

	for peer := range m.links[id] {
		delete(m.links[peer], id)
	}

	delete(m.links, id)
	m.audited = append(m.audited, e)

	return nil
}

func (m *mem) CompleteScan(
	_ context.Context, c unmanaged.ScanCompletion, fence namespace.Fence, e audit.Entry,
) (unmanaged.Scan, error) {
	if err := unmanaged.CheckCompletion(c); err != nil {
		return unmanaged.Scan{}, err
	}

	// Defense in depth: the report store checks the completion too. This check
	// stays so that the reference adapter refuses what the SQL adapters refuse.
	// It does not rely on the report store.
	if c.Namespace != fence.Namespace {
		return unmanaged.Scan{}, fmt.Errorf("%w: sweep names %q, fence names %q",
			namespace.ErrFenced, c.Namespace, fence.Namespace)
	}

	// Defense in depth: the report store builds the entry with the namespace of
	// the fence, and the SQL adapters check the entry again in their own
	// transaction. This check stays so that the reference adapter refuses an
	// entry of another namespace as they do. It does not rely on the report
	// store, on the SQL adapters or on the check of the sweep namespace above.
	if e.Namespace != fence.Namespace {
		return unmanaged.Scan{}, fmt.Errorf("%w: entry names %q, fence names %q",
			audit.ErrInvalidEntry, e.Namespace, fence.Namespace)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.fenced(fence); err != nil {
		return unmanaged.Scan{}, err
	}

	s := m.scanOf(c.Namespace, c.ID)
	if s == nil {
		return unmanaged.Scan{}, unmanaged.ErrNotFound
	}

	ck := scanClaimKey(c.Namespace, c.ID)
	if !m.liveScanClaim(ck, c.Claim) {
		return unmanaged.Scan{}, durable.ErrClaimLost
	}

	// A claim that expired, or that has no expiry, is lost. The stored lease
	// holds the claim: a fresh copy of a lease that ended is lost too.
	if m.scanClaimExpired(ck, c.Claim) {
		return unmanaged.Scan{}, durable.ErrClaimLost
	}

	to, err := unmanaged.NextScan(s.Kind, s.Status, c.Event)
	if err != nil {
		return unmanaged.Scan{}, err
	}

	s.Status = to
	applyScanUpdate(s, c.Update)

	if c.Event == unmanaged.ScanEventUploaded {
		m.reportKeys[ck] = c.ReportKey
	}
	if to.Terminal() {
		s.EndedAt = e.At
	}

	m.audited = append(m.audited, e)
	delete(m.scanClaims, ck)

	m.opStates[c.Claim.Operation] = durable.StateSucceeded
	if c.Event == unmanaged.ScanEventFail {
		m.opStates[c.Claim.Operation] = durable.StateFailed
	}

	return *s, nil
}

func (m *mem) ScanReportKey(_ context.Context, ns namespace.Name, id string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.reportKeys[scanClaimKey(ns, id)], nil
}

// liveScanClaim reports whether got is the live claim of the sweep ck. The
// caller holds m.mu.
func (m *mem) liveScanClaim(ck string, got durable.Claim) bool {
	claim, ok := m.scanClaims[ck]
	if !ok || claim.Token != got.Token {
		return false
	}

	// Authorization at the point of use: the claim must name the operation of
	// this sweep, not another operation that happens to hold the same token.
	return got.Operation == claim.Operation
}

// scanClaimExpired reports whether the claim got, or the stored claim ck, has
// no expiry after the clock.
func (m *mem) scanClaimExpired(ck string, got durable.Claim) bool {
	return !got.ExpiresAt.After(m.clock()) || !m.scanClaims[ck].ExpiresAt.After(m.clock())
}

// applyScanUpdate writes the parts of u that are set to s.
func applyScanUpdate(s *unmanaged.Scan, u unmanaged.ScanUpdate) {
	if u.Scopes != nil {
		s.Scopes = slices.Clone(u.Scopes)
	}

	if u.Counts != nil {
		s.Counts = *u.Counts
	}

	if u.Reason != "" {
		s.Reason = u.Reason
	}
}

// liveLinks returns the names of the live namespaces linked with ns, or none
// when ns is deleted. The caller holds m.mu.
func (m *mem) liveLinks(ns namespace.Name) map[namespace.Name]bool {
	out := map[namespace.Name]bool{}

	id, ok := m.ids[ns]
	if !ok || m.gone[id] {
		return out
	}

	for name, peer := range m.ids {
		if m.links[id][peer] && !m.gone[peer] {
			out[name] = true
		}
	}

	return out
}

func (m *mem) fenced(f namespace.Fence) error {
	if v, ok := m.fences[f.Namespace]; !ok || v != f.FailoverVersion {
		return namespace.ErrFenced
	}

	return nil
}

func (m *mem) id(prefix string) string {
	m.next++

	return fmt.Sprintf("%s-%d", prefix, m.next)
}

// allHolders returns the holders of every key in ns and in the namespaces
// linked with ns.
func (m *mem) allHolders(ns namespace.Name) map[unmanaged.ResourceKey][]unmanaged.Holder {
	out := map[unmanaged.ResourceKey][]unmanaged.Holder{}
	linked := m.liveLinks(ns)

	for u, ix := range m.index {
		if u.Namespace != ns && !linked[u.Namespace] {
			continue
		}

		for _, e := range ix.entries {
			for _, k := range e.Keys {
				out[k] = append(
					out[k],
					unmanaged.Holder{Unit: u, Resource: e.Resource, Type: e.Type, Deleted: ix.deleted},
				)
			}
		}
	}

	for k := range out {
		slices.SortFunc(out[k], func(a, b unmanaged.Holder) int {
			return cmp.Or(cmp.Compare(a.Unit.String(), b.Unit.String()), cmp.Compare(a.Resource, b.Resource))
		})
	}

	return out
}

func scanClaimKey(ns namespace.Name, id string) string {
	return ns.String() + "\x00" + id
}

func (m *mem) scanOf(ns namespace.Name, id string) *unmanaged.Scan {
	for _, s := range m.scans[ns] {
		if s.ID == id {
			return s
		}
	}

	return nil
}

func (m *mem) observe(s unmanaged.Scan, o unmanaged.Observation, now time.Time, counts *unmanaged.ScanCounts) {
	byKey := m.findings[s.Namespace]
	if byKey == nil {
		byKey = map[unmanaged.ResourceKey]*unmanaged.Finding{}
		m.findings[s.Namespace] = byKey
	}

	f := byKey[o.Key]

	kind, isFinding := o.Class.Finding()
	if !isFinding {
		m.observeOther(f, o.Class, counts)

		return
	}

	countKind(counts, kind)

	if f == nil {
		byKey[o.Key] = m.newFinding(s, o, kind, now)

		return
	}

	ev := unmanaged.EventObserve
	if f.Kind != kind {
		ev = unmanaged.EventReclassify
	}

	m.move(f, ev)
	f.Kind = kind
	m.fill(f, s, o, now)
}

// observeOther counts an observation of class c that is not a finding, and
// resolves the finding f of its key, if any, unless c is ClassNone.
func (m *mem) observeOther(f *unmanaged.Finding, c unmanaged.Class, counts *unmanaged.ScanCounts) {
	if c == unmanaged.ClassManaged {
		counts.Managed++
	}

	if c == unmanaged.ClassElsewhere {
		counts.Elsewhere++
	}

	if f != nil && f.Status != unmanaged.StatusResolved && c != unmanaged.ClassNone {
		m.move(f, unmanaged.EventResolve)
		counts.Resolved++
	}
}

// newFinding returns a new open finding of kind for observation o, ignored
// by the first ignore rule of the namespace that matches it at now.
func (m *mem) newFinding(
	s unmanaged.Scan, o unmanaged.Observation, kind unmanaged.Kind, now time.Time,
) *unmanaged.Finding {
	f := &unmanaged.Finding{
		ID: m.id("fnd"), Namespace: s.Namespace, Key: o.Key, Kind: kind, Status: unmanaged.StatusOpen,
		FirstSeen: now, Evidence: unmanaged.EvidenceState,
		LastSeen:  time.Time{},
		Ignore:    nil,
		Pending:   nil,
		Tags:      nil,
		Type:      "",
		Scope:     unmanaged.Scope(o.Key),
		Region:    "",
		Name:      "",
		Scan:      "",
		Units:     nil,
		Elsewhere: false,
	}
	m.fill(f, s, o, now)

	for _, id := range slices.Sorted(maps.Keys(m.rules[s.Namespace])) {
		r := m.rules[s.Namespace][id]
		if r.Matches(*f, now) {
			f.Status = unmanaged.StatusIgnored
			f.Ignore = &unmanaged.Ignore{Reason: r.Reason, Until: r.Until, By: r.By, Rule: r.ID}

			break
		}
	}

	return f
}

func (m *mem) fill(f *unmanaged.Finding, s unmanaged.Scan, o unmanaged.Observation, now time.Time) {
	f.LastSeen, f.Scan, f.Units, f.Elsewhere = now, s.ID, nil, false

	for _, h := range o.Holders {
		if h.Unit.Namespace != s.Namespace {
			f.Elsewhere = true
		} else if !slices.Contains(f.Units, h.Unit) && len(f.Units) < unmanaged.MaxFindingUnits {
			f.Units = append(f.Units, h.Unit)
		}
	}

	if o.Record != nil {
		f.Evidence, f.Type, f.Region, f.Name, f.Tags = unmanaged.EvidenceScan, o.Record.Type, o.Record.Region,
			o.Record.Name, o.Record.Tags
		if o.Record.Scope != "" {
			f.Scope = o.Record.Scope
		}
	} else if len(o.Holders) > 0 && f.Type == "" {
		f.Type = o.Holders[0].Type
	}
}

// move applies ev, which the caller knows the table allows, and clears what
// the old status held.
func (m *mem) move(f *unmanaged.Finding, ev unmanaged.Event) {
	to, err := unmanaged.Next(f.Status, ev)
	if err != nil {
		return
	}

	if f.Status == unmanaged.StatusIgnored && to != unmanaged.StatusIgnored {
		f.Ignore = nil
	}

	if f.Status == unmanaged.StatusPending && to != unmanaged.StatusPending {
		f.Pending = nil
	}

	f.Status = to
}

// countKind counts an observation of a finding of kind k.
func countKind(counts *unmanaged.ScanCounts, k unmanaged.Kind) {
	switch k {
	case unmanaged.KindNotInAnyUnit:
		counts.NotInAnyUnit++
	case unmanaged.KindLeftBehind:
		counts.LeftBehind++
	case unmanaged.KindManagedTwice:
		counts.ManagedTwice++
	default:
		// Class.Finding returns only the kinds above.
	}
}

// operationState is the OperationState hook of the harness: the state of the
// durable operation of a claimed sweep.
func (m *mem) operationState(_ *testing.T, id durable.ID) durable.State {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.opStates[id]
}

// extendClaim is the ExtendClaim hook of the harness: it extends a live claim
// and returns durable.ErrClaimLost for a claim that ended.
func (m *mem) extendClaim(_ *testing.T, c durable.Claim) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, live := range m.scanClaims {
		if live.Operation == c.Operation && live.Token == c.Token {
			return nil
		}
	}

	return durable.ErrClaimLost
}

// claimScan claims the sweep id of ns with the lease.
func (m *mem) claimScan(ns namespace.Name, id string, lease time.Duration) durable.Claim {
	m.mu.Lock()
	defer m.mu.Unlock()

	c := durable.Claim{
		Operation: durable.ID(id), Owner: "runner-1", Token: int64(m.next + 1),
		ExpiresAt: m.clock().Add(lease),
	}
	m.next++
	m.scanClaims[scanClaimKey(ns, id)] = c
	m.opStates[c.Operation] = durable.StateRunning

	return c
}

func TestMem(t *testing.T) {
	t.Parallel()

	unmanagedtest.Run(t, func(_ *testing.T) unmanagedtest.Harness {
		m := newMem()

		return unmanagedtest.Harness{
			Index: m, Links: m, Findings: m, Scans: m,
			OperationState: m.operationState, ExtendClaim: m.extendClaim,
			Namespace: func(_ *testing.T, name string) namespace.Fence {
				m.mu.Lock()
				defer m.mu.Unlock()

				ns := namespace.Name(name)
				if _, ok := m.ids[ns]; !ok {
					m.next++
					m.ids[ns] = m.next
				}

				m.fences[ns] = 1
				m.pools[ns] = map[string]string{
					unmanagedtest.Pool:    unmanagedtest.PurposeSweeps,
					unmanagedtest.JobPool: unmanagedtest.PurposeJobs,
				}

				return namespace.Fence{Namespace: ns, FailoverVersion: 1}
			},
			ClaimScan: func(_ *testing.T, ns namespace.Name, id string) durable.Claim {
				return m.claimScan(ns, id, time.Hour)
			},
			ClaimScanFor: func(_ *testing.T, ns namespace.Name, id string, lease time.Duration) durable.Claim {
				return m.claimScan(ns, id, lease)
			},
			PurgeNamespace: func(_ *testing.T, name string) {
				m.mu.Lock()
				defer m.mu.Unlock()

				ns := namespace.Name(name)
				delete(m.ids, ns)
				delete(m.fences, ns)
				delete(m.pools, ns)
			},
			Pool: func(_ *testing.T, ns, name, purpose string) {
				m.mu.Lock()
				defer m.mu.Unlock()

				m.pools[namespace.Name(ns)][name] = purpose
			},
			Failover: func(_ context.Context, name string) (namespace.Fence, error) {
				m.mu.Lock()
				defer m.mu.Unlock()

				ns := namespace.Name(name)
				m.fences[ns]++

				return namespace.Fence{Namespace: ns, FailoverVersion: m.fences[ns]}, nil
			},
			SetPool: func(_ *testing.T, ns, name, purpose string) {
				m.mu.Lock()
				defer m.mu.Unlock()

				if purpose == "" {
					delete(m.pools[namespace.Name(ns)], name)

					return
				}

				m.pools[namespace.Name(ns)][name] = purpose
			},
			// The memory adapter keys its rows by namespace name and keeps its
			// audit entries in a list with no transaction, so it has no rename by
			// ID and no audit to fail. Audited reads that list.
			RenameNamespace: nil,
			FailAudit:       nil,
			Audited: func(_ *testing.T, ns namespace.Name) []audit.Entry {
				m.mu.Lock()
				defer m.mu.Unlock()

				var out []audit.Entry

				for _, e := range m.audited {
					if e.Namespace == ns {
						out = append(out, e)
					}
				}

				return out
			},
		}
	})
}

// matchesTarget reports whether the sweep s is a sweep of the target name: the
// sweeps of the live target of that name, or, when no live target has the name,
// the sweeps of the deleted targets that had it.
func (m *mem) matchesTarget(ns namespace.Name, s *unmanaged.Scan, name string) bool {
	if live, ok := m.targets[ns][name]; ok {
		return s.TargetID == live.ID
	}

	if s.Target != name {
		return false
	}

	for name := range m.targets[ns] {
		if m.targets[ns][name].ID == s.TargetID {
			return false
		}
	}

	return true
}
