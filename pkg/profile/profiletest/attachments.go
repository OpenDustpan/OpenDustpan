package profiletest

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// RunAttachments runs every case of the suite of profile.Attachments against
// the stores that newStore returns. Run calls it. A Store with no Attachments
// skips each case. The Store holds the fields Attachments, Profiles,
// Namespaces and Audit.
func RunAttachments(t *testing.T, newStore Factory) {
	t.Helper()

	withAttachments := func(t *testing.T) Store {
		t.Helper()

		s := newStore(t)
		if s.Attachments == nil {
			t.Skip("the store has no profile attachments")
		}

		return s
	}

	cases := []struct {
		name string
		test func(t *testing.T, s Store)
	}{
		{"an attachment is stored and read back whole", testAttachRoundTrip},
		{"a unit reads its attachments in merge order", testAttachMergeOrder},
		{"a unit that moves reads the attachments of its new collection", testAttachMove},
		{"a unit outside the objects reads no attachment of them", testAttachOtherUnit},
		{"the attachments of an unknown unit are an error", testAttachmentsForHostile},
		{"an object that is not live under its ID is refused", testAttachUnknownObject},
		{"a profile or a tag that does not exist is not found", testAttachUnknownProfile},
		{"a profile and a position are on an object once", testAttachConflicts},
		{"an object holds at most the limit of attachments", testAttachLimit},
		{"an attach that is not valid changes nothing", testAttachInvalid},
		{"a stale fence refuses every write", testAttachFenced},
		{"a failed audit write leaves no attachment", testAttachAuditRollsBack},
		{"each write appends its entries in order", testAttachAudit},
		{"list pages by ID and filters", testAttachList},
		{"a read of another namespace is not found", testAttachOtherNamespace},
		{"reauthorize sets the authority and the version", testReauthorize},
		{"detach removes the attachment of the version", testDetach},
		{"a profile with an attachment is in use", testAttachedProfileInUse},
		{"a deleted unit keeps its attachments until its purge", testAttachPurge},
		{"a collection made again does not get the attachments", testAttachRemadeCollection},
		{"the table refuses a hostile row", testAttachHostileRow},
		{"a stored row that fails the rules fails each read", testAttachBadRowFailsClosed},
		{"a damaged attachment can be detached", testDetachDamaged},
		{"a refused delete counts each attachment", testInUseCount},
		{"a write changes no row of another namespace", testAttachTenants},
		{"a profile ID of another namespace counts for nothing", testAttachSharedProfileID},
		{"an object of another namespace gives no name", testAttachForeignObject},
		{"a unit of another namespace with one ID gives no attachment", testAttachSharedUnitID},
		{"a collection of another namespace gives no attachment", testAttachForeignCollection},
		{"two units with one ID fail closed", testAttachRepeatedRow},
		{"a hostile stored ID stays out of the audit log", testAttachHostileID},
		{"the purge of a profile removes its attachments", testPurgeAttachedProfile},
		{"a collection with capital letters takes an attachment", testAttachMixedCase},
	}

	runCases(t, withAttachments, cases)
}

// authority is the stable ID of the principal of every attach of the suite.
const authority = "usr-alice"

// attachAction is the action of the entries of the attachment writes.
const attachAction = "profile:attach"

type attachSpec struct {
	object   identity.Object
	profile  profile.ID
	tag      profile.TagName
	position int
}

func newAttachment(t *testing.T, spec attachSpec) profile.Attachment {
	t.Helper()

	a, err := profile.NewAttachment(profile.AttachmentParams{
		ID: profile.NewAttachmentID(), Profile: spec.profile, Object: spec.object, Tag: spec.tag,
		Position: spec.position, Authority: authority, CreatedBy: subject, CreatedAt: epoch(), Version: 1,
	})
	if err != nil {
		t.Fatalf("NewAttachment: %v", err)
	}

	return a
}

// AttachNew makes the profile name in the namespace of fence, attaches it to obj
// and returns the ID of the attachment. The suites of other ports use it. It needs
// the profiles and the attachments of s.
func AttachNew(t *testing.T, s Store, fence namespace.Fence, obj identity.Object, name string) string {
	t.Helper()

	p, r := newProfile(fence.Namespace, name)
	if _, err := s.Profiles.Create(t.Context(), p, r, fence, entries(fence.Namespace, "profile:write")); err != nil {
		t.Fatalf("Create(%q): %v", name, err)
	}

	a := newAttachment(t, attachSpec{object: obj, profile: p.ID, tag: "", position: 1})
	if err := s.Attachments.Attach(t.Context(), a, fence, entries(fence.Namespace, attachAction)); err != nil {
		t.Fatalf("Attach(%q): %v", name, err)
	}

	return string(a.ID())
}

func at(ns namespace.Name, id profile.AttachmentID, version int) profile.AttachmentAnchor {
	return profile.AttachmentAnchor{Namespace: ns, ID: id, Version: version}
}

func tryAttach(t *testing.T, s Store, ns namespace.Namespace, a profile.Attachment) error {
	t.Helper()

	return s.Attachments.Attach(t.Context(), a, ns.Fence(), entries(ns.Name, attachAction))
}

func attach(t *testing.T, s Store, ns namespace.Namespace, spec attachSpec) profile.Attachment {
	t.Helper()

	a := newAttachment(t, spec)
	if err := tryAttach(t, s, ns, a); err != nil {
		t.Fatalf("Attach(%s, position %d): %v", spec.object, spec.position, err)
	}

	return a
}

func wantAttachmentsFor(t *testing.T, s Store, unit identity.Object, want ...profile.Attachment) {
	t.Helper()

	got, err := s.Attachments.AttachmentsFor(t.Context(), unit)
	if err != nil {
		t.Fatalf("AttachmentsFor(%s): %v", unit, err)
	}

	if !slices.Equal(got, want) {
		t.Errorf("AttachmentsFor(%s) = %+v, want %+v", unit, got, want)
	}
}

// wantNoAttachments checks that the namespace holds no attachment.
func wantNoAttachments(t *testing.T, s Store, ns namespace.Name) {
	t.Helper()

	if got := listAttachments(t, s, attachmentsOf(ns)); len(got) != 0 {
		t.Errorf("attachments of %s = %+v, want none", ns, got)
	}
}

func attachmentsOf(ns namespace.Name) profile.AttachmentFilter {
	return profile.AttachmentFilter{
		Namespace: ns, Profile: "", Object: identity.Object{}, After: "", Limit: profile.MaxAttachmentPage,
	}
}

func listAttachments(t *testing.T, s Store, f profile.AttachmentFilter) []profile.Attachment {
	t.Helper()

	got, err := s.Attachments.ListAttachments(t.Context(), f)
	if err != nil {
		t.Fatalf("ListAttachments: %v", err)
	}

	return got
}

func testAttachRoundTrip(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	p := create(t, s, ns, "aws")
	unit, coll := s.PlaceUnit(t, ns.Name, "network", "payments")

	objects := []identity.Object{identity.NamespaceObject(ns.Name), coll, unit}
	for i := range objects {
		o := objects[i]

		want := attach(t, s, ns, attachSpec{object: o, profile: p.ID, tag: "", position: 7})

		got, err := s.Attachments.Attachment(t.Context(), ns.Name, want.ID())
		if err != nil || got != want {
			t.Errorf("Attachment(%s) = %+v, %v, want %+v", o, got, err, want)
		}
	}
}

func testAttachMergeOrder(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	a, b := create(t, s, ns, "a"), create(t, s, ns, "b")
	unit, coll := s.PlaceUnit(t, ns.Name, "network", "payments")
	whole := identity.NamespaceObject(ns.Name)

	// The attach order is the reverse of the merge order.
	unitLast := attach(t, s, ns, attachSpec{object: unit, profile: a.ID, tag: "", position: 100})
	unitFirst := attach(t, s, ns, attachSpec{object: unit, profile: b.ID, tag: "", position: 9})
	collLast := attach(t, s, ns, attachSpec{object: coll, profile: a.ID, tag: "", position: 10})
	collFirst := attach(t, s, ns, attachSpec{object: coll, profile: b.ID, tag: "", position: 2})
	nsLast := attach(t, s, ns, attachSpec{object: whole, profile: a.ID, tag: "", position: 100})
	nsFirst := attach(t, s, ns, attachSpec{object: whole, profile: b.ID, tag: "", position: 99})

	wantAttachmentsFor(t, s, unit, nsFirst, nsLast, collFirst, collLast, unitFirst, unitLast)
}

func testAttachMove(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	p := create(t, s, ns, "aws")
	unit, from := s.PlaceUnit(t, ns.Name, "network", "payments")
	old := attach(t, s, ns, attachSpec{object: from, profile: p.ID, tag: "", position: 1})

	wantAttachmentsFor(t, s, unit, old)

	to := s.MoveUnit(t, unit, from, "billing")
	wantAttachmentsFor(t, s, unit)

	moved := attach(t, s, ns, attachSpec{object: to, profile: p.ID, tag: "", position: 1})
	wantAttachmentsFor(t, s, unit, moved)
}

func testAttachOtherUnit(t *testing.T, s Store) {
	t.Helper()

	acme, globex := newNamespace(t, s, "acme"), newNamespace(t, s, "globex")
	p := create(t, s, acme, "aws")
	unit, coll := s.PlaceUnit(t, acme.Name, "network", "payments")
	plain, _ := s.PlaceUnit(t, acme.Name, "dns", "")
	foreign, _ := s.PlaceUnit(t, globex.Name, "network", "payments")

	attach(t, s, acme, attachSpec{object: unit, profile: p.ID, tag: "", position: 1})
	attach(t, s, acme, attachSpec{object: coll, profile: p.ID, tag: "", position: 1})
	wantAttachmentsFor(t, s, plain)

	attach(t, s, acme, attachSpec{
		object: identity.NamespaceObject(acme.Name), profile: p.ID, tag: "", position: 1,
	})
	wantAttachmentsFor(t, s, foreign)
}

func testAttachmentsForHostile(t *testing.T, s Store) {
	t.Helper()

	acme, globex := newNamespace(t, s, "acme"), newNamespace(t, s, "globex")
	p := create(t, s, acme, "aws")
	unit, coll := s.PlaceUnit(t, acme.Name, "network", "payments")
	foreign, _ := s.PlaceUnit(t, globex.Name, "network", "")

	attach(t, s, acme, attachSpec{
		object: identity.NamespaceObject(acme.Name), profile: p.ID, tag: "", position: 1,
	})

	tests := []struct {
		name string
		unit identity.Object
		want error
	}{
		{"a unit with no stable ID", unit.WithUnitID(""), profile.ErrInvalid},
		{"a collection", coll, profile.ErrInvalid},
		{"a namespace", identity.NamespaceObject(acme.Name), profile.ErrInvalid},
		{"an unknown unit ID", unit.WithUnitID("ws-ghost"), profile.ErrUnknownObject},
		{"the ID of a unit of another namespace", unit.WithUnitID(foreign.UnitID()), profile.ErrUnknownObject},
	}
	for i := range tests {
		tc := &tests[i]

		got, err := s.Attachments.AttachmentsFor(t.Context(), tc.unit)
		wantErr(t, tc.name, err, tc.want)

		if len(got) != 0 {
			t.Errorf("%s: attachments = %+v, want none", tc.name, got)
		}
	}
}

func testAttachUnknownObject(t *testing.T, s Store) {
	t.Helper()

	acme, globex := newNamespace(t, s, "acme"), newNamespace(t, s, "globex")
	p := create(t, s, acme, "aws")
	unit, coll := s.PlaceUnit(t, acme.Name, "network", "payments")
	other, _ := s.PlaceUnit(t, acme.Name, "dns", "")
	foreign, foreignColl := s.PlaceUnit(t, globex.Name, "network", "payments")
	gone, _ := s.PlaceUnit(t, acme.Name, "gone", "")
	s.DeleteUnit(t, gone)

	tests := []struct {
		name   string
		object identity.Object
	}{
		{"an unknown unit ID", unit.WithUnitID("ws-ghost")},
		{"the ID of a unit of another namespace", unit.WithUnitID(foreign.UnitID())},
		{"the ID of another unit", unit.WithUnitID(other.UnitID())},
		{"a deleted unit", gone},
		{"an unknown collection ID", coll.WithCollectionID("col-ghost")},
		{"the ID of a collection of another namespace", coll.WithCollectionID(foreignColl.CollectionID())},
	}
	for i := range tests {
		tc := &tests[i]

		a := newAttachment(t, attachSpec{object: tc.object, profile: p.ID, tag: "", position: 1})
		wantErr(t, tc.name, tryAttach(t, s, acme, a), profile.ErrUnknownObject)
	}

	wantNoAttachments(t, s, acme.Name)
}

func testAttachUnknownProfile(t *testing.T, s Store) {
	t.Helper()

	acme, globex := newNamespace(t, s, "acme"), newNamespace(t, s, "globex")
	p, foreign := create(t, s, acme, "aws"), create(t, s, globex, "aws")
	whole := identity.NamespaceObject(acme.Name)

	tests := []struct {
		name string
		spec attachSpec
	}{
		{"an unknown profile", attachSpec{object: whole, profile: profile.NewID(), tag: "", position: 1}},
		{"a profile of another namespace", attachSpec{object: whole, profile: foreign.ID, tag: "", position: 1}},
		{"an unknown tag", attachSpec{object: whole, profile: p.ID, tag: "stable", position: 1}},
	}
	for i := range tests {
		tc := &tests[i]

		wantErr(t, tc.name, tryAttach(t, s, acme, newAttachment(t, tc.spec)), profile.ErrNotFound)
	}

	wantNoAttachments(t, s, acme.Name)

	move := profile.TagMove{
		Namespace: acme.Name, Profile: p.ID, Name: "stable", From: 0, To: 1, By: subject, At: epoch(),
	}
	if err := s.Profiles.SetTag(t.Context(), move, acme.Fence(), entries(acme.Name, "profile:write")); err != nil {
		t.Fatalf("SetTag: %v", err)
	}

	attach(t, s, acme, attachSpec{object: whole, profile: p.ID, tag: "stable", position: 1})
}

func testAttachConflicts(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	a, b := create(t, s, ns, "a"), create(t, s, ns, "b")
	whole := identity.NamespaceObject(ns.Name)
	unit, _ := s.PlaceUnit(t, ns.Name, "network", "")
	first := attach(t, s, ns, attachSpec{object: whole, profile: a.ID, tag: "", position: 1})

	wantErr(t, "the same profile", tryAttach(t, s, ns,
		newAttachment(t, attachSpec{object: whole, profile: a.ID, tag: "", position: 2})), profile.ErrConflict)
	wantErr(t, "the same position", tryAttach(t, s, ns,
		newAttachment(t, attachSpec{object: whole, profile: b.ID, tag: "", position: 1})), profile.ErrConflict)

	sameID, err := profile.NewAttachment(profile.AttachmentParams{
		ID: first.ID(), Profile: b.ID, Object: unit, Tag: "", Position: 1, Authority: authority,
		CreatedBy: subject, CreatedAt: epoch(), Version: 1,
	})
	if err != nil {
		t.Fatal(err)
	}

	wantErr(t, "the same ID", tryAttach(t, s, ns, sameID), profile.ErrConflict)

	if got := listAttachments(t, s, attachmentsOf(ns.Name)); !slices.Equal(got, []profile.Attachment{first}) {
		t.Errorf("attachments = %+v, want the first only", got)
	}

	// The same profile and position on another object is no conflict.
	attach(t, s, ns, attachSpec{object: unit, profile: a.ID, tag: "", position: 1})

	// The namespace object has no ID, so only the namespace tells two of them
	// apart. One tenant never uses the positions of another.
	other := newNamespace(t, s, "globex")
	c := create(t, s, other, "c")
	attach(t, s, other, attachSpec{
		object: identity.NamespaceObject(other.Name), profile: c.ID, tag: "", position: 1,
	})
}

func testAttachLimit(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	whole := identity.NamespaceObject(ns.Name)

	for n := range profile.MaxAttachmentsPerObject {
		p := create(t, s, ns, fmt.Sprintf("p%d", n))
		attach(t, s, ns, attachSpec{object: whole, profile: p.ID, tag: "", position: n + 1})
	}

	last := create(t, s, ns, "last")
	over := newAttachment(t, attachSpec{
		object: whole, profile: last.ID, tag: "", position: profile.MaxAttachmentPosition,
	})
	wantErr(t, "above the limit", tryAttach(t, s, ns, over), profile.ErrLimit)

	unit, _ := s.PlaceUnit(t, ns.Name, "network", "")
	attach(t, s, ns, attachSpec{object: unit, profile: last.ID, tag: "", position: 1})
}

func testAttachInvalid(t *testing.T, s Store) {
	t.Helper()

	acme, globex := newNamespace(t, s, "acme"), newNamespace(t, s, "globex")
	p := create(t, s, acme, "aws")
	a := newAttachment(t, attachSpec{
		object: identity.NamespaceObject(acme.Name), profile: p.ID, tag: "", position: 1,
	})
	ctx := t.Context()

	second, err := a.Reauthorized(authority)
	if err != nil {
		t.Fatal(err)
	}

	wantErr(t, "the zero attachment", tryAttach(t, s, acme, profile.Attachment{}), profile.ErrInvalid)
	wantErr(t, "a new attachment of version 2", tryAttach(t, s, acme, second), profile.ErrInvalid)
	wantErr(t, "the fence of another namespace", tryAttach(t, s, globex, a), profile.ErrInvalid)
	wantErr(t, "no entry", s.Attachments.Attach(ctx, a, acme.Fence(), nil), profile.ErrInvalid)
	wantErr(t, "an entry of another namespace",
		s.Attachments.Attach(ctx, a, acme.Fence(), entries(globex.Name, attachAction)), audit.ErrInvalidEntry)
	wantNoAttachments(t, s, acme.Name)

	if err = tryAttach(t, s, acme, a); err != nil {
		t.Fatalf("Attach: %v", err)
	}

	_, err = s.Attachments.Reauthorize(
		ctx,
		at(acme.Name, a.ID(), 1),
		"a/b",
		acme.Fence(),
		entries(acme.Name, attachAction),
	)
	wantErr(t, "an authority that is not an ID", err, profile.ErrInvalid)

	_, err = s.Attachments.Reauthorize(ctx, at(acme.Name, a.ID(), 1), authority, globex.Fence(),
		entries(globex.Name, attachAction))
	wantErr(t, "reauthorize with the fence of another namespace", err, profile.ErrInvalid)

	err = s.Attachments.Detach(ctx, at(acme.Name, a.ID(), 1), globex.Fence(), entries(globex.Name, attachAction))
	wantErr(t, "detach with the fence of another namespace", err, profile.ErrInvalid)
	wantStoredAttachment(t, s, a)
}

func wantStoredAttachment(t *testing.T, s Store, want profile.Attachment) {
	t.Helper()

	got, err := s.Attachments.Attachment(t.Context(), want.Namespace(), want.ID())
	if err != nil || got != want {
		t.Errorf("Attachment = %+v, %v, want %+v", got, err, want)
	}
}

func testAttachFenced(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	p, other := create(t, s, ns, "aws"), create(t, s, ns, "gcp")
	whole := identity.NamespaceObject(ns.Name)
	a := attach(t, s, ns, attachSpec{object: whole, profile: p.ID, tag: "", position: 1})
	before := auditCount(t, s, ns.Name)

	stale := ns.Fence()
	stale.FailoverVersion++

	es, ctx := entries(ns.Name, attachAction), t.Context()
	b := newAttachment(t, attachSpec{object: whole, profile: other.ID, tag: "", position: 2})
	wantErr(t, "attach", s.Attachments.Attach(ctx, b, stale, es), namespace.ErrFenced)

	_, err := s.Attachments.Reauthorize(ctx, at(ns.Name, a.ID(), 1), "usr-bob", stale, es)
	wantErr(t, "reauthorize", err, namespace.ErrFenced)
	wantErr(t, "detach", s.Attachments.Detach(ctx, at(ns.Name, a.ID(), 1), stale, es), namespace.ErrFenced)

	if got := listAttachments(t, s, attachmentsOf(ns.Name)); !slices.Equal(got, []profile.Attachment{a}) {
		t.Errorf("attachments = %+v, want no change", got)
	}

	if after := auditCount(t, s, ns.Name); after != before {
		t.Errorf("audit entries = %d, want %d", after, before)
	}
}

func auditEntriesOf(t *testing.T, s Store, ns namespace.Name) []audit.Entry {
	t.Helper()

	list, err := s.Audit.List(t.Context(), ns, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list audit entries: %v", err)
	}

	return list.Entries
}

func testAttachAuditRollsBack(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	p := create(t, s, ns, "aws")
	a := newAttachment(t, attachSpec{
		object: identity.NamespaceObject(ns.Name), profile: p.ID, tag: "", position: 1,
	})

	bad := entries(ns.Name, attachAction)
	bad[0].Subject = ""

	if err := s.Attachments.Attach(t.Context(), a, ns.Fence(), bad); !errors.Is(err, audit.ErrInvalidEntry) {
		t.Errorf("attach with an entry that is not valid = %v, want ErrInvalidEntry", err)
	}

	wantNoAttachments(t, s, ns.Name)
}

func testAttachAudit(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	p := create(t, s, ns, "aws")
	a := newAttachment(t, attachSpec{
		object: identity.NamespaceObject(ns.Name), profile: p.ID, tag: "", position: 1,
	})
	before := auditCount(t, s, ns.Name)
	two := []audit.Entry{entry(ns.Name, "test:first"), entry(ns.Name, "test:second")}
	ctx := t.Context()

	if err := s.Attachments.Attach(ctx, a, ns.Fence(), two); err != nil {
		t.Fatalf("Attach: %v", err)
	}

	if _, err := s.Attachments.Reauthorize(ctx, at(ns.Name, a.ID(), 1), "usr-bob", ns.Fence(), two); err != nil {
		t.Fatalf("Reauthorize: %v", err)
	}

	if err := s.Attachments.Detach(ctx, at(ns.Name, a.ID(), 2), ns.Fence(), two); err != nil {
		t.Fatalf("Detach: %v", err)
	}

	var got []string

	all := auditEntriesOf(t, s, ns.Name)
	for i := range all {
		if action := all[i].Action; strings.HasPrefix(action, "test:") {
			got = append(got, action)
		}
	}

	// The list is newest first.
	slices.Reverse(got)

	want := []string{"test:first", "test:second", "test:first", "test:second", "test:first", "test:second"}
	if !slices.Equal(got, want) || auditCount(t, s, ns.Name) != before+len(want) {
		t.Errorf("entries = %v, want %v", got, want)
	}
}

func testAttachList(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	a, b := create(t, s, ns, "a"), create(t, s, ns, "b")
	whole := identity.NamespaceObject(ns.Name)
	unit, _ := s.PlaceUnit(t, ns.Name, "network", "")

	onNamespace := attach(t, s, ns, attachSpec{object: whole, profile: a.ID, tag: "", position: 1})
	onUnitA := attach(t, s, ns, attachSpec{object: unit, profile: a.ID, tag: "", position: 1})
	onUnitB := attach(t, s, ns, attachSpec{object: unit, profile: b.ID, tag: "", position: 2})

	byID := func(as ...profile.Attachment) []profile.Attachment {
		slices.SortFunc(as, func(x, y profile.Attachment) int {
			return strings.Compare(string(x.ID()), string(y.ID()))
		})

		return as
	}
	all := byID(onNamespace, onUnitA, onUnitB)

	tests := []struct {
		name   string
		change func(f *profile.AttachmentFilter)
		want   []profile.Attachment
	}{
		{"all", func(*profile.AttachmentFilter) {}, all},
		{"the first page", func(f *profile.AttachmentFilter) { f.Limit = smallPage }, all[:smallPage]},
		{"the next page", func(f *profile.AttachmentFilter) { f.After = all[1].ID() }, all[2:]},
		{"one profile", func(f *profile.AttachmentFilter) { f.Profile = a.ID }, byID(onNamespace, onUnitA)},
		{"one unit", func(f *profile.AttachmentFilter) { f.Object = unit }, byID(onUnitA, onUnitB)},
		{"the namespace object", func(f *profile.AttachmentFilter) { f.Object = whole }, byID(onNamespace)},
		{"an unknown namespace", func(f *profile.AttachmentFilter) { f.Namespace = "ghost" }, nil},
	}
	for i := range tests {
		tc := &tests[i]

		f := attachmentsOf(ns.Name)
		tc.change(&f)

		if got := listAttachments(t, s, f); !slices.Equal(got, tc.want) {
			t.Errorf("%s = %+v, want %+v", tc.name, got, tc.want)
		}
	}

	f := attachmentsOf(ns.Name)
	f.Limit = 0
	_, err := s.Attachments.ListAttachments(t.Context(), f)
	wantErr(t, "limit 0", err, profile.ErrInvalid)
}

func testAttachOtherNamespace(t *testing.T, s Store) {
	t.Helper()

	acme, globex := newNamespace(t, s, "acme"), newNamespace(t, s, "globex")
	p := create(t, s, acme, "aws")
	a := attach(t, s, acme, attachSpec{
		object: identity.NamespaceObject(acme.Name), profile: p.ID, tag: "", position: 1,
	})
	ctx, es := t.Context(), entries(globex.Name, attachAction)

	_, err := s.Attachments.Attachment(ctx, globex.Name, a.ID())
	wantErr(t, "read", err, profile.ErrNotFound)

	_, err = s.Attachments.Attachment(ctx, acme.Name, "x' OR '1'='1")
	wantErr(t, "read of a hostile ID", err, profile.ErrNotFound)

	_, err = s.Attachments.Reauthorize(ctx, at(globex.Name, a.ID(), 1), "usr-bob", globex.Fence(), es)
	wantErr(t, "reauthorize", err, profile.ErrNotFound)

	err = s.Attachments.Detach(ctx, at(globex.Name, a.ID(), 1), globex.Fence(), es)
	wantErr(t, "detach", err, profile.ErrNotFound)
	wantStoredAttachment(t, s, a)
	wantNoAttachments(t, s, globex.Name)
}

func testReauthorize(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	p := create(t, s, ns, "aws")
	a := attach(t, s, ns, attachSpec{
		object: identity.NamespaceObject(ns.Name), profile: p.ID, tag: "", position: 1,
	})
	ctx, es := t.Context(), entries(ns.Name, attachAction)

	want, err := a.Reauthorized("usr-bob")
	if err != nil {
		t.Fatal(err)
	}

	got, err := s.Attachments.Reauthorize(ctx, at(ns.Name, a.ID(), 1), "usr-bob", ns.Fence(), es)
	if err != nil || got != want {
		t.Fatalf("Reauthorize = %+v, %v, want %+v", got, err, want)
	}

	_, err = s.Attachments.Reauthorize(ctx, at(ns.Name, a.ID(), 1), "usr-eve", ns.Fence(), es)
	wantErr(t, "a stale version", err, profile.ErrConflict)
	wantStoredAttachment(t, s, want)

	_, err = s.Attachments.Reauthorize(ctx, at(ns.Name, profile.NewAttachmentID(), 1), "usr-bob", ns.Fence(), es)
	wantErr(t, "an unknown attachment", err, profile.ErrNotFound)
}

func testDetach(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	p := create(t, s, ns, "aws")
	a := attach(t, s, ns, attachSpec{
		object: identity.NamespaceObject(ns.Name), profile: p.ID, tag: "", position: 1,
	})
	ctx, es := t.Context(), entries(ns.Name, attachAction)

	wantErr(
		t,
		"another version",
		s.Attachments.Detach(ctx, at(ns.Name, a.ID(), 2), ns.Fence(), es),
		profile.ErrConflict,
	)
	wantStoredAttachment(t, s, a)

	if err := s.Attachments.Detach(ctx, at(ns.Name, a.ID(), 1), ns.Fence(), es); err != nil {
		t.Fatalf("Detach: %v", err)
	}

	wantNoAttachments(t, s, ns.Name)
	wantErr(
		t,
		"a second detach",
		s.Attachments.Detach(ctx, at(ns.Name, a.ID(), 1), ns.Fence(), es),
		profile.ErrNotFound,
	)
}

func testAttachedProfileInUse(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	p := create(t, s, ns, "aws")
	unit, _ := s.PlaceUnit(t, ns.Name, "network", "")
	a := attach(t, s, ns, attachSpec{object: unit, profile: p.ID, tag: "", position: 1})
	ctx := t.Context()

	del := func() error {
		return s.Profiles.Delete(ctx, profile.Deletion{
			Namespace: ns.Name, ID: p.ID, Latest: 0,
			PurgeAfter: epoch().Add(profile.DeletedRetention),
		}, ns.Fence(), entries(ns.Name, "profile:manage"))
	}

	var inUse *profile.InUseError

	err := del()
	if !errors.As(err, &inUse) || inUse.AttachedCount != 1 ||
		!slices.Equal(inUse.Attached, []identity.Object{unit}) {
		t.Fatalf("delete of an attached profile = %v, want an InUseError that names %s", err, unit)
	}

	// A deleted unit still blocks the delete: a restore of the unit brings
	// its attachment back.
	s.DeleteUnit(t, unit)
	wantErr(t, "delete while a deleted unit holds the profile", del(), profile.ErrInUse)

	err = s.Attachments.Detach(ctx, at(ns.Name, a.ID(), 1), ns.Fence(), entries(ns.Name, attachAction))
	if err != nil {
		t.Fatalf("Detach: %v", err)
	}

	if err := del(); err != nil {
		t.Fatalf("delete after the detach: %v", err)
	}

	again := newAttachment(t, attachSpec{
		object: identity.NamespaceObject(ns.Name), profile: p.ID, tag: "", position: 1,
	})
	wantErr(t, "attach of a deleted profile", tryAttach(t, s, ns, again), profile.ErrNotFound)
}

// wantRemovedChange checks that the newest entry of the namespace that lists
// removed attachments names the ID.
func wantRemovedChange(t *testing.T, s Store, ns namespace.Name, id profile.AttachmentID) {
	t.Helper()

	all := auditEntriesOf(t, s, ns)
	for i := range all {
		for _, c := range all[i].Changes {
			if c.Key == "profile-attachments" && c.Old != nil && *c.Old == string(id) {
				return
			}
		}
	}

	t.Errorf("no audit entry of %s names the removed attachment %s", ns, id)
}

func testAttachPurge(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	p := create(t, s, ns, "aws")
	kept, _ := s.PlaceUnit(t, ns.Name, "kept", "")
	gone, _ := s.PlaceUnit(t, ns.Name, "gone", "")
	onKept := attach(t, s, ns, attachSpec{object: kept, profile: p.ID, tag: "", position: 1})
	onGone := attach(t, s, ns, attachSpec{object: gone, profile: p.ID, tag: "", position: 1})

	s.DeleteUnit(t, kept)
	wantStoredAttachment(t, s, onKept)

	_, err := s.Attachments.AttachmentsFor(t.Context(), kept)
	wantErr(t, "the attachments of a deleted unit", err, profile.ErrUnknownObject)

	s.PurgeUnit(t, gone)

	if got := listAttachments(t, s, attachmentsOf(ns.Name)); !slices.Equal(got, []profile.Attachment{onKept}) {
		t.Errorf("attachments after the purge = %+v, want the one of the deleted unit", got)
	}

	wantRemovedChange(t, s, ns.Name, onGone.ID())
}

func testAttachRemadeCollection(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	p := create(t, s, ns, "aws")
	unit, coll := s.PlaceUnit(t, ns.Name, "network", "payments")
	a := attach(t, s, ns, attachSpec{object: coll, profile: p.ID, tag: "", position: 1})

	billing := s.MoveUnit(t, unit, coll, "billing")
	s.RemakeCollection(t, ns.Name, "payments")
	wantNoAttachments(t, s, ns.Name)
	wantRemovedChange(t, s, ns.Name, a.ID())

	s.MoveUnit(t, unit, billing, "payments")
	wantAttachmentsFor(t, s, unit)
}

// attachmentRow is a raw row of the attachment table, for the hook
// Store.InsertAttachmentRow.
type attachmentRow struct {
	ID          string
	ProfileID   string
	ObjectKind  string
	ObjectID    string
	Tag         string
	Position    int64
	Authority   string
	CreatedBy   string
	CreatedAtMs int64
	Version     int64
}

// columns returns the row under the names of its columns.
func (r attachmentRow) columns() map[string]any {
	return map[string]any{
		"id": r.ID, "profile_id": r.ProfileID, "object_kind": r.ObjectKind, "object_id": r.ObjectID, "tag": r.Tag,
		"position": r.Position, "authority_id": r.Authority, "created_by": r.CreatedBy,
		"created_at_ms": r.CreatedAtMs, "version": r.Version,
	}
}

func validAttachmentRow(id profile.ID) attachmentRow {
	return attachmentRow{
		ID: string(profile.NewAttachmentID()), ProfileID: string(id), ObjectKind: "namespace",
		ObjectID: "", Tag: "latest", Position: 1, Authority: authority, CreatedBy: subject, CreatedAtMs: epochMillis,
		Version: 1,
	}
}

func testAttachHostileRow(t *testing.T, s Store) {
	t.Helper()

	if s.InsertAttachmentRow == nil {
		t.Skip("the store has no raw write")
	}

	ns := newNamespace(t, s, "acme")
	p := create(t, s, ns, "aws")

	tests := []struct {
		name   string
		change func(r *attachmentRow)
	}{
		{"an ID with another prefix", func(r *attachmentRow) { r.ID = "xyz-1" }},
		{"an ID that is only the prefix", func(r *attachmentRow) { r.ID = "pat-" }},
		{"an ID with a line break", func(r *attachmentRow) { r.ID = "pat-a\npat-b" }},
		{"an ID with a NUL", func(r *attachmentRow) { r.ID = "pat-a\x00\nforged" }},
		{"an ID with a capital letter", func(r *attachmentRow) { r.ID = "pat-A" }},
		{"a long ID", func(r *attachmentRow) { r.ID = "pat-" + strings.Repeat("a", 64) }},
		{"an unknown profile", func(r *attachmentRow) { r.ProfileID = "prf-ghost" }},
		{"an unknown kind", func(r *attachmentRow) { r.ObjectKind, r.ObjectID = "principal", "usr-1" }},
		{"a namespace with an ID", func(r *attachmentRow) { r.ObjectID = "ws-1" }},
		{"a unit with no ID", func(r *attachmentRow) { r.ObjectKind = "unit" }},
		{"a collection with no ID", func(r *attachmentRow) { r.ObjectKind = "collection" }},
		{"an empty tag", func(r *attachmentRow) { r.Tag = "" }},
		{"a long tag", func(r *attachmentRow) { r.Tag = strings.Repeat("a", 64) }},
		{"position 0", func(r *attachmentRow) { r.Position = 0 }},
		{"a position above the last", func(r *attachmentRow) { r.Position = profile.MaxAttachmentPosition + 1 }},
		{"no authority", func(r *attachmentRow) { r.Authority = "" }},
		{"no creator", func(r *attachmentRow) { r.CreatedBy = "" }},
		{"version 0", func(r *attachmentRow) { r.Version = 0 }},
	}
	for i := range tests {
		tc := &tests[i]

		r := validAttachmentRow(p.ID)
		tc.change(&r)

		if err := s.InsertAttachmentRow(t, ns.Name, r.columns()); err == nil {
			t.Errorf("%s: the table took the row", tc.name)
		}
	}

	wantNoAttachments(t, s, ns.Name)

	// The control: a valid row goes in, so each refusal above is a check of
	// the table.
	if err := s.InsertAttachmentRow(t, ns.Name, validAttachmentRow(p.ID).columns()); err != nil {
		t.Fatalf("insert the valid row: %v", err)
	}
}

func testAttachBadRowFailsClosed(t *testing.T, s Store) {
	t.Helper()

	if s.InsertAttachmentRow == nil {
		t.Skip("the store has no raw write")
	}

	ns := newNamespace(t, s, "acme")
	p := create(t, s, ns, "aws")
	unit, _ := s.PlaceUnit(t, ns.Name, "network", "")

	r := validAttachmentRow(p.ID)
	r.Authority = "a/b\n"

	if err := s.InsertAttachmentRow(t, ns.Name, r.columns()); err != nil {
		t.Fatalf("insert the row: %v", err)
	}

	_, err := s.Attachments.AttachmentsFor(t.Context(), unit)
	wantErr(t, "the attachments of the unit", err, profile.ErrInvalid)

	_, err = s.Attachments.ListAttachments(t.Context(), attachmentsOf(ns.Name))
	wantErr(t, "list", err, profile.ErrInvalid)

	_, err = s.Attachments.Attachment(t.Context(), ns.Name, profile.AttachmentID(r.ID))
	wantErr(t, "read", err, profile.ErrInvalid)
}
