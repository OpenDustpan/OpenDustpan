package profiletest_test

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/profile/profiletest"
)

// memUnit is a unit of the memory store and the collection that holds it.
type memUnit struct {
	object     identity.Object
	collection string // The stable ID, or "".
	deleted    bool
}

// rank is the merge order of the object of a for the unit u: 1 for the
// namespace, 2 for the collection of u, 3 for u, and 0 for an object that does
// not cover u.
func (u *memUnit) rank(a profile.Attachment) int {
	o := a.Object()

	switch {
	case o == identity.NamespaceObject(u.object.Namespace()):
		return 1
	case o.IsCollection() && o.CollectionID() == u.collection:
		return 2
	case o == u.object:
		return 3
	default:
		return 0
	}
}

// memAttachments is the reference store of the profile attachments on the maps
// of mem.
type memAttachments struct{ m *mem }

var _ profile.Attachments = memAttachments{m: nil}

// addUnit stores a unit with no collection. The caller holds the lock.
func (m *mem) addUnit(t *testing.T, tool string, ns namespace.Name, name string) *memUnit {
	t.Helper()

	o, err := identity.UnitObject(tool, ns, name)
	if err != nil {
		t.Fatalf("unit reference: %v", err)
	}

	u := &memUnit{object: o.WithUnitID(m.nextID("unt-")), collection: "", deleted: false}
	m.units[u.object.UnitID()] = u

	return u
}

func (m *mem) newUnit(t *testing.T, ns, tool, name string) identity.Object {
	t.Helper()

	m.mu.Lock()
	defer m.mu.Unlock()

	return m.addUnit(t, tool, namespace.Name(ns), name).object
}

// deleteUnit keeps the unit in m.units, as a store keeps the row of a deleted
// unit for a restore.
func (m *mem) deleteUnit(t *testing.T, unit identity.Object) {
	t.Helper()

	m.mu.Lock()
	defer m.mu.Unlock()

	u, ok := m.units[unit.UnitID()]
	if !ok {
		t.Fatalf("delete of the unknown unit %s", unit)
	}

	u.deleted = true
}

// purgeUnit removes the unit and its attachments.
func (m *mem) purgeUnit(t *testing.T, unit identity.Object) {
	t.Helper()

	m.mu.Lock()
	defer m.mu.Unlock()

	delete(m.units, unit.UnitID())
	m.dropAttachments(unit)
}

// withMemUnits sets in s the hooks that make units and collections in m.
func withMemUnits(m *mem, s profiletest.Store) profiletest.Store {
	place := func(ns namespace.Name, name string) identity.Object {
		for id := range m.collections {
			if c := m.collections[id]; c.Namespace() == ns && c.CollectionName() == name {
				return c
			}
		}

		c := identity.CollectionObject(ns, name).WithCollectionID(m.nextID("col-"))
		m.collections[c.CollectionID()] = c

		return c
	}

	s.NewUnit = m.newUnit
	s.PlaceUnit = func(t *testing.T, ns namespace.Name, name, collection string) (identity.Object, identity.Object) {
		t.Helper()
		m.mu.Lock()
		defer m.mu.Unlock()

		u := m.addUnit(t, "opentofu", ns, name)

		var coll identity.Object
		if collection != "" {
			coll = place(ns, collection)
			u.collection = coll.CollectionID()
		}

		return u.object, coll
	}
	s.MoveUnit = func(t *testing.T, unit, _ identity.Object, to string) identity.Object {
		t.Helper()
		m.mu.Lock()
		defer m.mu.Unlock()

		coll := place(unit.Namespace(), to)
		m.units[unit.UnitID()].collection = coll.CollectionID()

		return coll
	}
	s.DeleteUnit = m.deleteUnit
	s.PurgeUnit = m.purgeUnit
	s.RemakeCollection = func(t *testing.T, ns namespace.Name, name string) identity.Object {
		t.Helper()
		m.mu.Lock()
		defer m.mu.Unlock()

		old := place(ns, name)
		delete(m.collections, old.CollectionID())
		m.dropAttachments(old)

		return place(ns, name)
	}

	return s
}

// nextID returns an ID that no unit and no collection of m has.
func (m *mem) nextID(prefix string) string {
	return prefix + strings.TrimPrefix(string(profile.NewAttachmentID()), profile.AttachmentIDPrefix)
}

// dropAttachments removes the attachments of a purged object and writes the
// entry that lists them.
func (m *mem) dropAttachments(o identity.Object) {
	var ids []string

	for id, a := range m.attachments {
		if a.Object() == o {
			ids = append(ids, string(id))
			delete(m.attachments, id)
		}
	}

	if len(ids) == 0 {
		return
	}

	slices.Sort(ids)
	removed := strings.Join(ids, "\n")

	e := auditTemplate()
	e.At, e.Namespace, e.Object = epochTime(), o.Namespace(), o.String()
	e.Changes = []audit.Change{{Key: "profile-attachments", Old: &removed, New: "", Layer: "", TakesEffect: ""}}
	m.entries[o.Namespace()] = append(m.entries[o.Namespace()], e)
}

// attachedTo returns the first objects that hold an attachment of the profile
// id, and the number of its attachments.
func (m *mem) attachedTo(id profile.ID) ([]identity.Object, int) {
	var out []identity.Object

	for _, a := range m.attachments {
		if a.Profile() == id {
			out = append(out, a.Object())
		}
	}

	slices.SortFunc(out, func(x, y identity.Object) int { return cmp.Compare(x.String(), y.String()) })

	return out[:min(len(out), profile.MaxNamedAttached)], len(out)
}

// liveObject reports whether o is live under its name and its stable ID.
func (m *mem) liveObject(o identity.Object) bool {
	switch {
	case o.IsUnit():
		u := m.units[o.UnitID()]

		return u != nil && !u.deleted && u.object == o
	case o.IsCollection():
		return m.collections[o.CollectionID()] == o
	default:
		return true
	}
}

// checkSlot checks that the object of a is live and has room for a.
func (m *mem) checkSlot(a profile.Attachment) error {
	if !m.liveObject(a.Object()) {
		return profile.ErrUnknownObject
	}

	count := 0

	for id, b := range m.attachments {
		if id == a.ID() {
			return profile.ErrConflict
		}

		if b.Object() != a.Object() {
			continue
		}

		if b.Profile() == a.Profile() || b.Position() == a.Position() {
			return profile.ErrConflict
		}

		count++
	}

	if count >= profile.MaxAttachmentsPerObject {
		return profile.ErrLimit
	}

	return nil
}

func (s memAttachments) Attach(
	ctx context.Context, a profile.Attachment, f namespace.Fence, es []audit.Entry,
) error {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()

	if a.Version() != 1 || a.Namespace() != f.Namespace {
		return profile.ErrInvalid
	}

	if err := s.m.begin(f, es); err != nil {
		return err
	}

	p, err := s.m.live(a.Namespace(), a.Profile())
	if err != nil {
		return err
	}

	if _, ok := p.tags[a.Tag()]; !ok && a.Tag() != profile.TagLatest {
		return profile.ErrNotFound
	}

	if err := s.m.checkSlot(a); err != nil {
		return err
	}

	return s.write(ctx, a, f, es)
}

func (s memAttachments) Attachment(
	_ context.Context, ns namespace.Name, id profile.AttachmentID,
) (profile.Attachment, error) {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()

	return s.get(ns, id)
}

func (s memAttachments) ListAttachments(
	_ context.Context, f profile.AttachmentFilter,
) ([]profile.Attachment, error) {
	if err := f.Check(); err != nil {
		return nil, err
	}

	s.m.mu.Lock()
	defer s.m.mu.Unlock()

	var out []profile.Attachment

	for _, a := range s.m.attachments {
		if a.Namespace() == f.Namespace && a.ID() > f.After && (f.Profile == "" || a.Profile() == f.Profile) &&
			(f.Object == identity.Object{} || a.Object() == f.Object) {
			out = append(out, *a)
		}
	}

	slices.SortFunc(out, func(x, y profile.Attachment) int { return cmp.Compare(x.ID(), y.ID()) })

	return out[:min(len(out), f.Limit)], nil
}

func (s memAttachments) AttachmentsFor(_ context.Context, unit identity.Object) ([]profile.Attachment, error) {
	if kind, _, err := profile.AttachmentObjectKey(unit); err != nil || kind != profile.AttachmentUnit {
		return nil, profile.ErrInvalid
	}

	s.m.mu.Lock()
	defer s.m.mu.Unlock()

	u := s.m.units[unit.UnitID()]
	if u == nil || u.deleted || u.object.Namespace() != unit.Namespace() {
		return nil, profile.ErrUnknownObject
	}

	rank := u.rank

	var out []profile.Attachment

	for _, a := range s.m.attachments {
		if rank(*a) > 0 {
			out = append(out, *a)
		}
	}

	slices.SortFunc(out, func(x, y profile.Attachment) int {
		return cmp.Or(cmp.Compare(rank(x), rank(y)), cmp.Compare(x.Position(), y.Position()))
	})

	return out, nil
}

func (s memAttachments) Reauthorize(
	ctx context.Context, at profile.AttachmentAnchor, authority string, f namespace.Fence, es []audit.Entry,
) (profile.Attachment, error) {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()

	a, err := s.current(at, f, es)
	if err != nil {
		return profile.Attachment{}, err
	}

	next, err := a.Reauthorized(authority)
	if err != nil {
		return profile.Attachment{}, err
	}

	if err := s.write(ctx, next, f, es); err != nil {
		return profile.Attachment{}, err
	}

	return next, nil
}

func (s memAttachments) Detach(
	ctx context.Context, at profile.AttachmentAnchor, f namespace.Fence, es []audit.Entry,
) error {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()

	if _, err := s.current(at, f, es); err != nil {
		return err
	}

	if err := s.m.finish(ctx, nil); err != nil {
		return err
	}

	delete(s.m.attachments, at.ID)
	s.m.entries[f.Namespace] = append(s.m.entries[f.Namespace], es...)

	return nil
}

// write stores a, the answer of the request and the entries.
func (s memAttachments) write(
	ctx context.Context, a profile.Attachment, f namespace.Fence, es []audit.Entry,
) error {
	if err := s.m.finish(ctx, a); err != nil {
		return err
	}

	s.m.attachments[a.ID()] = &a
	s.m.entries[f.Namespace] = append(s.m.entries[f.Namespace], es...)

	return nil
}

func (s memAttachments) get(ns namespace.Name, id profile.AttachmentID) (profile.Attachment, error) {
	a, ok := s.m.attachments[id]
	if !ok || a.Namespace() != ns {
		return profile.Attachment{}, profile.ErrNotFound
	}

	return *a, nil
}

// current reads the attachment of a write at its version.
func (s memAttachments) current(
	at profile.AttachmentAnchor, f namespace.Fence, es []audit.Entry,
) (profile.Attachment, error) {
	if at.Namespace != f.Namespace {
		return profile.Attachment{}, profile.ErrInvalid
	}

	if err := s.m.begin(f, es); err != nil {
		return profile.Attachment{}, err
	}

	a, err := s.get(at.Namespace, at.ID)
	if err != nil {
		return profile.Attachment{}, err
	}

	if a.Version() != at.Version {
		return profile.Attachment{}, profile.ErrConflict
	}

	return a, nil
}
