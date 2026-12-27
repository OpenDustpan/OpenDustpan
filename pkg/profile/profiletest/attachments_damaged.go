package profiletest

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// The cases of this file write rows that no caller of the port can write. The
// rows stand for a restored backup that is damaged or hostile.

// needRawWrites skips a case on a store with no raw write.
func needRawWrites(t *testing.T, s Store) {
	t.Helper()

	if s.InsertAttachmentRow == nil || s.RunStatement == nil || s.DropAttachmentChecks == nil {
		t.Skip("the store has no raw write")
	}
}

func insertRow(t *testing.T, s Store, ns namespace.Namespace, r attachmentRow) {
	t.Helper()

	if err := s.InsertAttachmentRow(t, ns.Name, r.columns()); err != nil {
		t.Fatalf("insert the row: %v", err)
	}
}

func runStatement(t *testing.T, s Store, statement string) {
	t.Helper()

	if err := s.RunStatement(t, statement); err != nil {
		t.Fatalf("run %q: %v", statement, err)
	}
}

// rowOn returns a valid row of the profile id on the object with objectID.
func rowOn(id profile.ID, kind profile.AttachmentKind, objectID string) attachmentRow {
	r := validAttachmentRow(id)
	r.ObjectKind, r.ObjectID = string(kind), objectID

	return r
}

func tryDelete(t *testing.T, s Store, ns namespace.Namespace, p profile.Profile) error {
	t.Helper()

	return s.Profiles.Delete(t.Context(), deletion(ns.Name, p.ID, 0), ns.Fence(), entries(ns.Name, "profile:manage"))
}

func testDetachDamaged(t *testing.T, s Store) {
	t.Helper()
	needRawWrites(t, s)

	ns := newNamespace(t, s, "acme")
	p := create(t, s, ns, "aws")
	r := rowOn(p.ID, profile.AttachmentUnit, "ws-ghost")
	insertRow(t, s, ns, r)

	id, ctx, es := profile.AttachmentID(r.ID), t.Context(), entries(ns.Name, attachAction)

	inUse, ok := errors.AsType[*profile.InUseError](tryDelete(t, s, ns, p))
	if !ok || inUse.AttachedCount != 1 || len(inUse.Attached) != 0 {
		t.Errorf("delete with a damaged attachment = %+v, want an InUseError that counts 1 and names none", inUse)
	}

	_, err := s.Attachments.Reauthorize(ctx, at(ns.Name, id, 1), authority, ns.Fence(), es)
	wantErr(t, "reauthorize", err, profile.ErrInvalid)
	wantErr(t, "detach of another version", s.Attachments.Detach(ctx, at(ns.Name, id, 2), ns.Fence(), es),
		profile.ErrConflict)

	if err = s.Attachments.Detach(ctx, at(ns.Name, id, 1), ns.Fence(), es); err != nil {
		t.Fatalf("Detach: %v", err)
	}

	wantNoAttachments(t, s, ns.Name)
}

func testInUseCount(t *testing.T, s Store) {
	t.Helper()

	const units = profile.MaxNamedAttached + 1

	ns := newNamespace(t, s, "acme")
	p := create(t, s, ns, "aws")

	for i := range units {
		unit, _ := s.PlaceUnit(t, ns.Name, fmt.Sprintf("unit-%d", i), "")
		attach(t, s, ns, attachSpec{object: unit, profile: p.ID, tag: "", position: 1})
	}

	inUse, ok := errors.AsType[*profile.InUseError](tryDelete(t, s, ns, p))
	if !ok || inUse.AttachedCount != units || len(inUse.Attached) != profile.MaxNamedAttached {
		t.Errorf("delete = %+v, want %d attachments and %d names", inUse, units, profile.MaxNamedAttached)
	}
}

// testAttachTenants puts a row with the same attachment ID, and a row on the
// same object ID, in another namespace. Each write of acme leaves them alone.
func testAttachTenants(t *testing.T, s Store) {
	t.Helper()
	needRawWrites(t, s)

	acme, globex := newNamespace(t, s, "acme"), newNamespace(t, s, "globex")
	p, foreign := create(t, s, acme, "aws"), create(t, s, globex, "aws")
	unit, _ := s.PlaceUnit(t, acme.Name, "network", "")
	a := attach(t, s, acme, attachSpec{object: unit, profile: p.ID, tag: "", position: 1})
	ctx, es := t.Context(), entries(acme.Name, attachAction)

	same := validAttachmentRow(foreign.ID)
	same.ID = string(a.ID())
	insertRow(t, s, globex, same)

	before, err := s.Attachments.Attachment(ctx, globex.Name, a.ID())
	if err != nil {
		t.Fatal(err)
	}

	if _, err = s.Attachments.Reauthorize(ctx, at(acme.Name, a.ID(), 1), "usr-bob", acme.Fence(), es); err != nil {
		t.Fatalf("Reauthorize: %v", err)
	}

	wantStoredAttachment(t, s, before)

	// Both rows have one version now, so only the namespace keeps the row of
	// globex.
	runStatement(t, s, "UPDATE profile_attachments SET version = 2")

	if err = s.Attachments.Detach(ctx, at(acme.Name, a.ID(), 2), acme.Fence(), es); err != nil {
		t.Fatalf("Detach: %v", err)
	}

	if _, err = s.Attachments.Attachment(ctx, globex.Name, a.ID()); err != nil {
		t.Errorf("the row of globex after a detach in acme: %v", err)
	}

	onUnit := rowOn(foreign.ID, profile.AttachmentUnit, unit.UnitID())
	insertRow(t, s, globex, onUnit)
	s.PurgeUnit(t, unit)

	// The unit is not in globex, so the row is damaged. A read still finds it.
	_, err = s.Attachments.Attachment(ctx, globex.Name, profile.AttachmentID(onUnit.ID))
	wantErr(t, "the row of globex after a purge in acme", err, profile.ErrInvalid)
}

// testAttachSharedProfileID makes one profile ID in two namespaces, as a restored
// backup can. A delete and a purge in acme count and remove only the
// attachments of acme. A store in memory can keep one profile for an ID, so the
// case runs on a database only.
func testAttachSharedProfileID(t *testing.T, s Store) {
	t.Helper()
	needRawWrites(t, s)

	acme, globex := newNamespace(t, s, "acme"), newNamespace(t, s, "globex")
	p := create(t, s, acme, "aws")

	q, r := newProfile(globex.Name, "aws")
	q.ID, r.Profile = p.ID, p.ID

	_, err := s.Profiles.Create(t.Context(), q, r, globex.Fence(), entries(globex.Name, "profile:write"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	unit, _ := s.PlaceUnit(t, globex.Name, "network", "")
	foreign := attach(t, s, globex, attachSpec{object: unit, profile: p.ID, tag: "", position: 1})
	a := attach(t, s, acme, attachSpec{
		object: identity.NamespaceObject(acme.Name), profile: p.ID, tag: "", position: 1,
	})

	inUse, ok := errors.AsType[*profile.InUseError](tryDelete(t, s, acme, p))
	if !ok || inUse.AttachedCount != 1 || !slices.Equal(inUse.Attached, []identity.Object{a.Object()}) {
		t.Errorf("delete = %+v, want 1 attachment, on %s", inUse, a.Object())
	}

	err = s.Attachments.Detach(t.Context(), at(acme.Name, a.ID(), 1), acme.Fence(), entries(acme.Name, attachAction))
	if err != nil {
		t.Fatalf("Detach: %v", err)
	}

	remove(t, s, acme, p)

	err = s.Profiles.Purge(t.Context(), anchor(acme.Name, p.ID, 0), purgeAfter(), acme.Fence(),
		entries(acme.Name, "profile:purge"))
	if err != nil {
		t.Fatalf("Purge: %v", err)
	}

	wantStoredAttachment(t, s, foreign)
}

// testAttachForeignObject proves that a row on an object of another namespace
// gives an error, and never the name of the object.
func testAttachForeignObject(t *testing.T, s Store) {
	t.Helper()
	needRawWrites(t, s)

	acme, globex := newNamespace(t, s, "acme"), newNamespace(t, s, "globex")
	p := create(t, s, acme, "aws")
	unit, coll := s.PlaceUnit(t, globex.Name, "network", "payments")
	gone, _ := s.PlaceUnit(t, globex.Name, "gone", "")
	s.DeleteUnit(t, gone)

	rows := []attachmentRow{
		rowOn(p.ID, profile.AttachmentUnit, unit.UnitID()),
		rowOn(p.ID, profile.AttachmentUnit, gone.UnitID()),
		rowOn(p.ID, profile.AttachmentCollection, coll.CollectionID()),
	}
	for i := range rows {
		r := &rows[i]
		insertRow(t, s, acme, *r)

		_, err := s.Attachments.Attachment(t.Context(), acme.Name, profile.AttachmentID(r.ID))
		wantErr(t, "read of a row on "+r.ObjectID, err, profile.ErrInvalid)

		_, err = s.Attachments.ListAttachments(t.Context(), attachmentsOf(acme.Name))
		wantErr(t, "list of a row on "+r.ObjectID, err, profile.ErrInvalid)
		runStatement(t, s, "DELETE FROM profile_attachments")
	}
}

// testAttachSharedUnitID gives a unit of globex the ID of a unit of acme, live
// and then deleted.
func testAttachSharedUnitID(t *testing.T, s Store) {
	t.Helper()
	needRawWrites(t, s)

	acme, globex := newNamespace(t, s, "acme"), newNamespace(t, s, "globex")
	p := create(t, s, acme, "aws")
	unit, _ := s.PlaceUnit(t, acme.Name, "network", "")
	live, _ := s.PlaceUnit(t, globex.Name, "live", "")
	gone, _ := s.PlaceUnit(t, globex.Name, "gone", "")
	a := attach(t, s, acme, attachSpec{object: unit, profile: p.ID, tag: "", position: 1})

	s.DeleteUnit(t, gone)

	runStatement(t, s, "UPDATE inventory SET unit_id = '"+unit.UnitID()+"' WHERE unit_id = '"+live.UnitID()+"'")
	wantAttachmentsFor(t, s, unit, a)
	runStatement(t, s, "UPDATE inventory_deleted SET unit_id = '"+unit.UnitID()+"' WHERE unit_id = '"+gone.UnitID()+"'")
	runStatement(t, s, "INSERT INTO inventory_deleted (namespace, tool, unit_id, name, deleted_at_ms, purge_after_ms) "+
		"VALUES ('globex', 'pulumi', '"+unit.UnitID()+"', 'web/prod', 0, 1)")
	wantAttachmentsFor(t, s, unit, a)
}

// testAttachForeignCollection makes the same collection name in namespaces on
// both sides of mid in the name order, and then a membership of a unit of mid
// in a collection of another namespace.
func testAttachForeignCollection(t *testing.T, s Store) {
	t.Helper()
	needRawWrites(t, s)

	first, mid, last := newNamespace(t, s, "aaa"), newNamespace(t, s, "mmm"), newNamespace(t, s, "zzz")
	s.PlaceUnit(t, first.Name, "one", "payments")

	p := create(t, s, mid, "aws")
	unit, coll := s.PlaceUnit(t, mid.Name, "network", "payments")
	loose, _ := s.PlaceUnit(t, mid.Name, "loose", "")
	_, foreign := s.PlaceUnit(t, last.Name, "one", "payments")
	a := attach(t, s, mid, attachSpec{object: coll, profile: p.ID, tag: "", position: 1})

	wantAttachmentsFor(t, s, unit, a)

	insertRow(t, s, mid, rowOn(p.ID, profile.AttachmentCollection, foreign.CollectionID()))
	runStatement(t, s, "INSERT INTO collection_members (unit_id, namespace, collection_key, assigned_at_ms) VALUES ('"+
		loose.UnitID()+"', 'zzz', 'payments', 0)")
	wantAttachmentsFor(t, s, loose)
}

func testAttachRepeatedRow(t *testing.T, s Store) {
	t.Helper()
	needRawWrites(t, s)

	ns := newNamespace(t, s, "acme")
	p := create(t, s, ns, "aws")
	unit, _ := s.PlaceUnit(t, ns.Name, "network", "")
	other, _ := s.PlaceUnit(t, ns.Name, "other", "")
	a := attach(t, s, ns, attachSpec{object: unit, profile: p.ID, tag: "", position: 1})
	runStatement(t, s, "UPDATE inventory SET unit_id = '"+unit.UnitID()+"' WHERE unit_id = '"+other.UnitID()+"'")

	_, err := s.Attachments.AttachmentsFor(t.Context(), unit)
	wantErr(t, "the attachments of two units with one ID", err, profile.ErrInvalid)

	_, err = s.Attachments.Attachment(t.Context(), ns.Name, a.ID())
	wantErr(t, "the attachment of two units with one ID", err, profile.ErrInvalid)

	page := attachmentsOf(ns.Name)
	page.Limit = 1

	_, err = s.Attachments.ListAttachments(t.Context(), page)
	wantErr(t, "a page that ends between the two rows", err, profile.ErrInvalid)
}

func testAttachHostileID(t *testing.T, s Store) {
	t.Helper()
	needRawWrites(t, s)
	s.DropAttachmentChecks(t)

	const hostile = "pat-x\npat-forged\x1b[31m"

	ns := newNamespace(t, s, "acme")
	p := create(t, s, ns, "aws")
	unit, _ := s.PlaceUnit(t, ns.Name, "network", "")

	r := rowOn(p.ID, profile.AttachmentUnit, unit.UnitID())
	r.ID = hostile
	insertRow(t, s, ns, r)

	_, err := s.Attachments.Attachment(t.Context(), ns.Name, hostile)
	wantErr(t, "read by a hostile ID", err, profile.ErrNotFound)

	s.PurgeUnit(t, unit)
	wantRemovedChange(t, s, ns.Name, "(an ID that is not valid)")

	all := auditEntriesOf(t, s, ns.Name)
	for i := range all {
		if validErr := all[i].Validate(); validErr != nil {
			t.Errorf("stored entry %+v: %v", all[i], validErr)
		}

		for _, c := range all[i].Changes {
			if c.Old != nil && strings.Contains(*c.Old, "forged") {
				t.Errorf("the change %q holds the hostile ID: %q", c.Key, *c.Old)
			}
		}
	}
}

func testPurgeAttachedProfile(t *testing.T, s Store) {
	t.Helper()
	needRawWrites(t, s)

	ns := newNamespace(t, s, "acme")
	p, kept := create(t, s, ns, "aws"), create(t, s, ns, "kept")
	b := attach(t, s, ns, attachSpec{
		object: identity.NamespaceObject(ns.Name), profile: kept.ID, tag: "", position: 2,
	})
	remove(t, s, ns, p)

	r := validAttachmentRow(p.ID)
	insertRow(t, s, ns, r)

	err := s.Profiles.Purge(t.Context(), anchor(ns.Name, p.ID, 0), purgeAfter(), ns.Fence(),
		entries(ns.Name, "profile:purge"))
	if err != nil {
		t.Fatalf("Purge: %v", err)
	}

	if got := listAttachments(t, s, attachmentsOf(ns.Name)); !slices.Equal(got, []profile.Attachment{b}) {
		t.Errorf("attachments after the purge = %+v, want the one of the other profile", got)
	}

	wantRemovedChange(t, s, ns.Name, profile.AttachmentID(r.ID))
}

func testAttachMixedCase(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	p := create(t, s, ns, "aws")
	unit, coll := s.PlaceUnit(t, ns.Name, "network", "Payments")
	a := attach(t, s, ns, attachSpec{object: coll, profile: p.ID, tag: "", position: 1})

	wantAttachmentsFor(t, s, unit, a)
}
