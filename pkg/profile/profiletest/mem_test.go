package profiletest_test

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

	"opendustpan.org/opendustpan/internal/expr"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/idempotency/idempotencytest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/profile/profiletest"
	"opendustpan.org/opendustpan/pkg/secret"
)

// TestMemoryStore runs the suite against the reference store in memory.
func TestMemoryStore(t *testing.T) {
	t.Parallel()

	profiletest.Run(t, func(t *testing.T) profiletest.Store {
		t.Helper()

		m := newMem()

		return profiletest.Store{
			Profiles:   m,
			Namespaces: memNamespaces{m: m},
			Audit:      memAudit{m: m},
			Records:    m.records,
			Sessions: memSessions{
				m: m,
			},
			Keys:           memKeys{m: m},
			Remnants:       m.remnants,
			RenameTag:      nil,
			SetStoredLabel: nil,
			NewUnit:        m.newUnit,
			DeleteUnit:     m.deleteUnit,
			PurgeUnit:      m.purgeUnit,
			Collation:      nil,
		}
	})
}

// memProfile is a profile with its revisions. A deleted profile keeps them.
type memProfile struct {
	profile.Profile

	revisions  []profile.Revision
	tags       map[profile.TagName]profile.Tag
	labels     []profile.Label
	deleted    bool
	deletedAt  time.Time
	purgeAfter time.Time
}

// mem is the reference store: a profile store, a namespace store and an audit
// store over maps.
type mem struct {
	mu         sync.Mutex
	namespaces map[namespace.Name]namespace.Namespace
	profiles   map[profile.ID]*memProfile
	entries    map[namespace.Name][]audit.Entry
	// failAppend makes the audit port refuse an Append, for a test.
	failAppend bool
	records    idempotency.Store
	sessions   map[namespace.Name]map[string]*profile.Session
	keys       map[secret.Scope]secret.WrappedKey
	// units holds each stack and workspace by its ID, the deleted ones too.
	units map[string]identity.Object
	// deletedUnits has the stable IDs of the units that a restore can bring back.
	deletedUnits map[string]bool
	// lastUnit is the number of the newest unit.
	lastUnit int
}

func newMem() *mem {
	return &mem{
		mu:           sync.Mutex{},
		namespaces:   map[namespace.Name]namespace.Namespace{},
		profiles:     map[profile.ID]*memProfile{},
		entries:      map[namespace.Name][]audit.Entry{},
		failAppend:   false,
		records:      idempotencytest.NewMemory(),
		sessions:     map[namespace.Name]map[string]*profile.Session{},
		keys:         map[secret.Scope]secret.WrappedKey{},
		units:        map[string]identity.Object{},
		deletedUnits: map[string]bool{},
		lastUnit:     0,
	}
}

type memNamespaces struct{ m *mem }

func (n memNamespaces) CreateNamespace(_ context.Context, ns namespace.Namespace) error {
	n.m.mu.Lock()
	defer n.m.mu.Unlock()

	n.m.namespaces[ns.Name] = ns

	return nil
}

func (n memNamespaces) GetNamespace(_ context.Context, name namespace.Name) (namespace.Namespace, error) {
	n.m.mu.Lock()
	defer n.m.mu.Unlock()

	ns, ok := n.m.namespaces[name]
	if !ok {
		return namespace.Namespace{}, namespace.ErrNotFound
	}

	return ns, nil
}

func (memNamespaces) ListNamespaces(context.Context) ([]namespace.Namespace, error) { return nil, nil }

func (memNamespaces) Ping(context.Context) error { return nil }

// errAppend is what the audit port answers when failAppend is set.
var errAppend = errors.New("audit store is down")

// stubEvaluator refuses every expression. Tests of Open use the real
// Evaluator of internal/expr instead.
type stubEvaluator struct{}

// Reads finds the reads as the server does, because a save uses it too.
func (stubEvaluator) Reads(source string) ([][]string, error) {
	return new(expr.Evaluator).Reads(source)
}

func (stubEvaluator) Eval(
	_ context.Context, _ string, _ map[string]any,
) (profile.Evaluation, error) {
	return profile.Evaluation{}, profile.ErrReference
}

type memAudit struct{ m *mem }

func (a memAudit) Append(_ context.Context, _ namespace.Fence, e audit.Entry) (audit.Entry, error) {
	a.m.mu.Lock()
	defer a.m.mu.Unlock()

	if a.m.failAppend {
		return audit.Entry{}, errAppend
	}

	a.m.entries[e.Namespace] = append(a.m.entries[e.Namespace], e)

	return e, nil
}

func (a memAudit) List(_ context.Context, ns namespace.Name, _ audit.Page) (audit.Listing, error) {
	a.m.mu.Lock()
	defer a.m.mu.Unlock()

	es := slices.Clone(a.m.entries[ns])
	slices.Reverse(es)

	return audit.Listing{Entries: es, More: false}, nil
}

func (memAudit) Check(context.Context, namespace.Name) (audit.CheckResult, error) {
	return audit.CheckResult{Checked: 0, BadSequence: 0, Unchained: 0, Valid: true}, nil
}

func (m *mem) Create(
	ctx context.Context, p profile.Profile, r profile.Revision, f namespace.Fence, es []audit.Entry,
) (profile.Profile, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.begin(f, es); err != nil {
		return profile.Profile{}, err
	}

	if r.Number != 1 || r.Profile != p.ID || p.Latest != 1 {
		return profile.Profile{}, profile.ErrInvalid
	}

	if err := m.checkSources(p.Namespace, &r); err != nil {
		return profile.Profile{}, err
	}

	r.Reads, r.Units = slices.Clone(r.Reads), slices.Clone(r.Units)

	count := 0

	for _, q := range m.profiles {
		if q.Namespace != p.Namespace || q.deleted {
			continue
		}

		count++

		if q.Name == p.Name {
			return profile.Profile{}, profile.ErrConflict
		}
	}

	if count >= profile.MaxProfiles {
		return profile.Profile{}, profile.ErrLimit
	}

	if err := m.finish(ctx, profile.Written{Profile: p, Revision: &r, Tag: nil, Labels: nil}); err != nil {
		return profile.Profile{}, err
	}

	m.profiles[p.ID] = &memProfile{
		Profile: p, revisions: []profile.Revision{r}, tags: map[profile.TagName]profile.Tag{}, labels: nil,
		deleted:   false,
		deletedAt: time.Time{}, purgeAfter: time.Time{},
	}
	m.entries[f.Namespace] = append(m.entries[f.Namespace], es...)

	return p, nil
}

func (m *mem) Get(_ context.Context, ns namespace.Name, ref profile.Ref) (profile.Profile, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, p := range m.profiles {
		byID := ref.ID != "" && p.ID == ref.ID
		byName := ref.Name != "" && p.Name == ref.Name

		if p.Namespace == ns && !p.deleted && (byID || byName) {
			return p.Profile, nil
		}
	}

	return profile.Profile{}, profile.ErrNotFound
}

func (m *mem) List(_ context.Context, q profile.Filter) (profile.Page, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if q.Limit < 1 {
		return profile.Page{}, profile.ErrInvalid
	}

	var all []profile.Profile

	for _, p := range m.profiles {
		inFolder := q.Folder == "" || p.Name.Folder() == q.Folder

		if p.Namespace == q.Namespace && !p.deleted && p.Name > q.After && inFolder {
			all = append(all, p.Profile)
		}
	}

	slices.SortFunc(all, func(a, b profile.Profile) int { return strings.Compare(string(a.Name), string(b.Name)) })

	if len(all) <= q.Limit {
		return profile.Page{Profiles: all, Next: ""}, nil
	}

	return profile.Page{Profiles: all[:q.Limit], Next: all[q.Limit-1].Name}, nil
}

func (m *mem) Revision(_ context.Context, ns namespace.Name, id profile.ID, at profile.At) (profile.Revision, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := at.Check(); err != nil {
		return profile.Revision{}, err
	}

	number := at.Number

	p, err := m.live(ns, id)
	if err != nil {
		return profile.Revision{}, err
	}

	if len(p.revisions) == 0 {
		return profile.Revision{}, profile.ErrNotFound
	}

	if !at.Newest() && at.Tag != "" {
		tag, ok := p.tags[at.Tag]
		if !ok {
			return profile.Revision{}, profile.ErrNotFound
		}

		number = tag.Revision
	}

	if number == 0 {
		number = len(p.revisions)
	}

	if number > len(p.revisions) {
		return profile.Revision{}, profile.ErrNotFound
	}

	return p.revisions[number-1], nil
}

func (m *mem) Revisions(
	_ context.Context, ns namespace.Name, id profile.ID, before, limit int,
) ([]profile.Revision, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if limit < 1 {
		return nil, profile.ErrInvalid
	}

	p, err := m.live(ns, id)
	if err != nil {
		return nil, err
	}

	var out []profile.Revision

	for i := len(p.revisions) - 1; i >= 0 && len(out) < limit; i-- {
		if before == 0 || p.revisions[i].Number < before {
			out = append(out, p.revisions[i])
		}
	}

	return out, nil
}

func (m *mem) Save(
	ctx context.Context, at profile.Anchor, r profile.Revision, f namespace.Fence, es []audit.Entry,
) (profile.Profile, error) {
	ns, id, base := at.Namespace, at.ID, at.Latest

	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.begin(f, es); err != nil {
		return profile.Profile{}, err
	}

	p, err := m.live(ns, id)
	if err != nil {
		return profile.Profile{}, err
	}

	if p.Latest != base {
		return profile.Profile{}, profile.ErrConflict
	}

	if r.Number != base+1 || r.Profile != id {
		return profile.Profile{}, profile.ErrInvalid
	}

	if sourcesErr := m.checkSources(ns, &r); sourcesErr != nil {
		return profile.Profile{}, sourcesErr
	}

	r.Reads, r.Units = slices.Clone(r.Reads), slices.Clone(r.Units)

	updated := p.Profile
	updated.Latest, updated.UpdatedAt = r.Number, r.CreatedAt

	written := profile.Written{Profile: updated, Revision: &r, Tag: nil, Labels: nil}
	if finishErr := m.finish(ctx, written); finishErr != nil {
		return profile.Profile{}, finishErr
	}

	p.revisions = append(p.revisions, r)
	p.Latest = r.Number
	p.UpdatedAt = r.CreatedAt
	m.entries[f.Namespace] = append(m.entries[f.Namespace], es...)

	return p.Profile, nil
}

func (m *mem) Tags(_ context.Context, ns namespace.Name, id profile.ID) ([]profile.Tag, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	p, err := m.live(ns, id)
	if err != nil {
		return nil, err
	}

	out := make([]profile.Tag, 0, len(p.tags))
	for _, tag := range p.tags {
		out = append(out, tag)
	}

	slices.SortFunc(out, func(a, b profile.Tag) int { return strings.Compare(string(a.Name), string(b.Name)) })

	return out, nil
}

func (m *mem) SetTag(ctx context.Context, mv profile.TagMove, f namespace.Fence, es []audit.Entry) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := mv.Check(); err != nil {
		return err
	}

	if mv.Namespace != f.Namespace {
		return fmt.Errorf("%w: the move names another namespace than the fence", profile.ErrInvalid)
	}

	if err := m.begin(f, es); err != nil {
		return err
	}

	p, err := m.live(mv.Namespace, mv.Profile)
	if err != nil {
		return err
	}

	if moveErr := checkMemTagMove(p, mv); moveErr != nil {
		return moveErr
	}

	written := profile.Written{Profile: p.Profile, Revision: nil, Tag: nil, Labels: nil}
	if mv.To > 0 {
		written.Tag = &profile.Tag{Name: mv.Name, Revision: mv.To, UpdatedBy: mv.By, UpdatedAt: mv.At}
	}

	if finishErr := m.finish(ctx, written); finishErr != nil {
		return finishErr
	}

	if mv.To == 0 {
		delete(p.tags, mv.Name)
	} else {
		p.tags[mv.Name] = profile.Tag{Name: mv.Name, Revision: mv.To, UpdatedBy: mv.By, UpdatedAt: mv.At}
	}

	m.entries[f.Namespace] = append(m.entries[f.Namespace], es...)

	return nil
}

func (m *mem) Labels(_ context.Context, ns namespace.Name, id profile.ID) ([]profile.Label, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	p, err := m.live(ns, id)
	if err != nil {
		return nil, err
	}

	return slices.Clone(p.labels), nil
}

func (m *mem) SetLabels(ctx context.Context, c profile.LabelChange, f namespace.Fence, es []audit.Entry) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := c.Check(); err != nil {
		return err
	}

	if c.Namespace != f.Namespace {
		return fmt.Errorf("%w: the change names another namespace than the fence", profile.ErrInvalid)
	}

	if err := m.begin(f, es); err != nil {
		return err
	}

	p, err := m.live(c.Namespace, c.Profile)
	if err != nil {
		return err
	}

	if !slices.Equal(p.labels, c.Before) && (len(p.labels) > 0 || len(c.Before) > 0) {
		return profile.ErrConflict
	}

	written := profile.Written{Profile: p.Profile, Revision: nil, Tag: nil, Labels: slices.Clone(c.After)}

	if finishErr := m.finish(ctx, written); finishErr != nil {
		return finishErr
	}

	p.labels = slices.Clone(c.After)
	m.entries[f.Namespace] = append(m.entries[f.Namespace], es...)

	return nil
}

func (m *mem) LabelKeys(_ context.Context, ns namespace.Name) ([]profile.LabelKey, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	values := map[string][]string{}

	for _, p := range m.profiles {
		if p.Namespace != ns || p.deleted {
			continue
		}

		for _, l := range p.labels {
			if !slices.Contains(values[l.Key], l.Value) {
				values[l.Key] = append(values[l.Key], l.Value)
			}
		}
	}

	out := make([]profile.LabelKey, 0, len(values))
	for _, k := range slices.Sorted(maps.Keys(values)) {
		out = append(out, profile.LabelKey{Key: k, Values: slices.Sorted(slices.Values(values[k]))})
	}

	return out, nil
}

func (m *mem) Retract(ctx context.Context, r profile.Retract, f namespace.Fence, es []audit.Entry) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := r.Check(); err != nil {
		return err
	}

	if r.Namespace != f.Namespace {
		return fmt.Errorf("%w: the retract names another namespace than the fence", profile.ErrInvalid)
	}

	if err := m.begin(f, es); err != nil {
		return err
	}

	p, err := m.live(r.Namespace, r.Profile)
	if err != nil {
		return err
	}

	if checkErr := checkMemRetract(p, r); checkErr != nil {
		return checkErr
	}

	record := r.Record
	retracted := p.revisions[r.Number-1]
	retracted.Retracted = &record

	written := profile.Written{Profile: p.Profile, Revision: &retracted, Tag: nil, Labels: nil}
	if finishErr := m.finish(ctx, written); finishErr != nil {
		return finishErr
	}

	p.revisions[r.Number-1] = retracted

	for _, name := range r.Tags {
		p.tags[name] = profile.Tag{Name: name, Revision: record.Replacement, UpdatedBy: record.By, UpdatedAt: record.At}
	}

	m.entries[f.Namespace] = append(m.entries[f.Namespace], es...)

	return nil
}

// checkMemRetract checks the newest revision, the revision, the replacement
// and the tags of a retract of p.
func checkMemRetract(p *memProfile, r profile.Retract) error {
	if p.Latest != r.Latest {
		return profile.ErrConflict
	}

	if r.Number > len(p.revisions) || r.Record.Replacement > len(p.revisions) {
		return profile.ErrNotFound
	}

	if p.revisions[r.Number-1].Retracted != nil {
		return profile.ErrConflict
	}

	if p.revisions[r.Record.Replacement-1].Retracted != nil {
		return profile.ErrInvalid
	}

	var tags []profile.TagName

	for name, tag := range p.tags {
		if tag.Revision == r.Number {
			tags = append(tags, name)
		}
	}

	slices.Sort(tags)

	if !slices.Equal(tags, r.Tags) {
		return profile.ErrConflict
	}

	return nil
}

// checkMemTagMove checks the revision, the current tag and the limit of a tag
// move of p.
func checkMemTagMove(p *memProfile, mv profile.TagMove) error {
	if mv.To > len(p.revisions) {
		return profile.ErrNotFound
	}

	if mv.To > 0 && p.revisions[mv.To-1].Retracted != nil {
		return profile.ErrInvalid
	}

	if cur, ok := p.tags[mv.Name]; (ok && cur.Revision != mv.From) || (!ok && mv.From != 0) {
		return profile.ErrConflict
	}

	if mv.From == 0 && len(p.tags) >= profile.MaxTags {
		return profile.ErrLimit
	}

	return nil
}

func (m *mem) Referrers(_ context.Context, ns namespace.Name, id profile.ID) ([]profile.Referrer, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	var out []profile.Referrer

	for _, p := range m.profiles {
		if p.Namespace != ns || p.deleted || p.ID == id {
			continue
		}

		if newest := p.revisions[len(p.revisions)-1]; slices.Contains(newest.Reads, id) {
			out = append(out, profile.Referrer{ID: p.ID, Name: p.Name, Revision: newest.Number})
		}
	}

	slices.SortFunc(out, func(a, b profile.Referrer) int { return strings.Compare(string(a.Name), string(b.Name)) })

	return out, nil
}

// checkSources refuses a revision whose reads or sources are not valid.
func (m *mem) checkSources(ns namespace.Name, r *profile.Revision) error {
	if err := m.checkReads(ns, r.Profile, r.Reads); err != nil {
		return err
	}

	return m.checkUnits(ns, r.Units)
}

// checkUnits refuses sources that are not valid, or that have the ID of a
// unit of another namespace or tool.
func (m *mem) checkUnits(ns namespace.Name, units []profile.UnitRead) error {
	if err := profile.CheckUnits(ns, units); err != nil {
		return err
	}

	for i := range units {
		unit, ok := m.units[units[i].Unit.UnitID()]
		if ok && (unit.Namespace() != ns || unit.Tool() != units[i].Unit.Tool()) {
			return profile.ErrInvalid
		}
	}

	return nil
}

func (m *mem) newUnit(t *testing.T, ns, tool, name string) identity.Object {
	t.Helper()

	obj, err := identity.UnitObject(tool, namespace.Name(ns), name)
	if err != nil {
		t.Fatalf("unit reference: %v", err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	m.lastUnit++
	obj = obj.WithUnitID(fmt.Sprintf("unt-%d", m.lastUnit))
	m.units[obj.UnitID()] = obj

	return obj
}

// deleteUnit keeps the unit in m.units, as a store keeps the row of a deleted
// stack for a restore, and marks it in m.deletedUnits.
func (m *mem) deleteUnit(t *testing.T, unit identity.Object) {
	t.Helper()

	m.mu.Lock()
	defer m.mu.Unlock()

	if _, ok := m.units[unit.UnitID()]; !ok {
		t.Fatalf("delete of the unknown unit %s", unit)
	}

	m.deletedUnits[unit.UnitID()] = true
}

func (m *mem) purgeUnit(t *testing.T, unit identity.Object) {
	t.Helper()

	m.mu.Lock()
	defer m.mu.Unlock()

	delete(m.units, unit.UnitID())
}

// checkReads refuses reads that are not valid, or that name no live profile
// of ns.
func (m *mem) checkReads(ns namespace.Name, self profile.ID, reads []profile.ID) error {
	if err := profile.CheckReads(self, reads); err != nil {
		return err
	}

	for _, id := range reads {
		if _, err := m.live(ns, id); err != nil {
			return fmt.Errorf("%w: read %s names no profile of the namespace", profile.ErrInvalid, id)
		}
	}

	return nil
}

// epochTime is a fixed time for the fields that a case does not read.
func epochTime() time.Time { return time.UnixMilli(1_700_000_000_000).UTC() }

// begin checks the fence and the entry, as the SQL stores do in a transaction.
func (m *mem) begin(f namespace.Fence, es []audit.Entry) error {
	if len(es) == 0 {
		return fmt.Errorf("%w: a write needs an audit entry", profile.ErrInvalid)
	}

	for n := range es {
		if err := es[n].Validate(); err != nil {
			return fmt.Errorf("audit entry: %w", err)
		}

		if es[n].Namespace != f.Namespace {
			return fmt.Errorf("%w: entry names %q", audit.ErrInvalidEntry, es[n].Namespace)
		}
	}

	ns, ok := m.namespaces[f.Namespace]
	if !ok {
		return namespace.ErrNotFound
	}

	if ns.FailoverVersion != f.FailoverVersion {
		return namespace.ErrFenced
	}

	return nil
}

func (m *mem) live(ns namespace.Name, id profile.ID) (*memProfile, error) {
	p, ok := m.profiles[id]
	if !ok || p.deleted || p.Namespace != ns {
		return nil, profile.ErrNotFound
	}

	return p, nil
}

// finish stores the answer of the Completion that ctx carries, as the SQL
// stores do in their transaction. It runs after every check of the write.
func (m *mem) finish(ctx context.Context, w any) error {
	c, ok := idempotency.CompletionFrom(ctx)
	if !ok {
		return nil
	}

	return c.Finish(w, func(token string, a idempotency.Answer) error {
		return m.records.Complete(ctx, c.Ref, token, a)
	})
}

// memSessions is the reference store of open sessions on the maps of mem.
type memSessions struct{ m *mem }

func (s memSessions) Put(ctx context.Context, sess profile.Session, f namespace.Fence, es []audit.Entry) error {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()

	if sess.ID() == "" || sess.Namespace() != f.Namespace {
		return fmt.Errorf("%w: a session belongs to the namespace of the fence", profile.ErrInvalid)
	}

	if err := s.m.begin(f, es); err != nil {
		return err
	}

	if _, err := s.m.live(sess.Namespace(), sess.Root()); err != nil {
		return err
	}

	if _, used := s.m.sessions[sess.Namespace()][sess.ID()]; used {
		return profile.ErrConflict
	}

	if err := s.m.finish(ctx, profile.SessionWritten{Session: sess}); err != nil {
		return err
	}

	byID, ok := s.m.sessions[sess.Namespace()]
	if !ok {
		byID = map[string]*profile.Session{}
		s.m.sessions[sess.Namespace()] = byID
	}

	byID[sess.ID()] = &sess
	s.m.entries[f.Namespace] = append(s.m.entries[f.Namespace], es...)

	return nil
}

func (s memSessions) Get(
	_ context.Context, ns namespace.Name, id string, owner profile.SessionOwner, now time.Time,
) (profile.Session, error) {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()

	sess, ok := s.m.sessions[ns][id]
	if !ok || sess.Owner() != owner || !sess.Live(now) {
		return profile.Session{}, profile.ErrNotFound
	}

	return *sess, nil
}

func (s memSessions) Delete(
	_ context.Context, id string, owner profile.SessionOwner, f namespace.Fence, es []audit.Entry,
) error {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()

	if err := s.m.begin(f, es); err != nil {
		return err
	}

	sess, ok := s.m.sessions[f.Namespace][id]
	if !ok || sess.Owner() != owner {
		return profile.ErrNotFound
	}

	delete(s.m.sessions[f.Namespace], id)
	s.m.entries[f.Namespace] = append(s.m.entries[f.Namespace], es...)

	return nil
}

func (s memSessions) Sweep(_ context.Context, now time.Time, limit int) (int, error) {
	if limit < 1 {
		return 0, profile.ErrInvalid
	}

	s.m.mu.Lock()
	defer s.m.mu.Unlock()

	n := 0

	for ns, byID := range s.m.sessions {
		for id, sess := range byID {
			if n < limit && !sess.Live(now) {
				delete(s.m.sessions[ns], id)

				n++
			}
		}
	}

	return n, nil
}
