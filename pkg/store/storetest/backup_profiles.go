package storetest

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// ProfileSeeder is an optional BackupStore capability: a store that keeps
// profiles gives its port, so the round trip fills and compares the
// profile tables. A store with no profile port skips them: the fake of this
// package's own tests is one.
type ProfileSeeder interface {
	ProfileStore() profile.Store
	// AttachProfile stores the attachment, as profile.Attachments.Attach does.
	AttachProfile(ctx context.Context, a profile.Attachment, fence namespace.Fence, e []audit.Entry) error
	// ProfileAttachment reads one attachment, as
	// profile.Attachments.Attachment does.
	ProfileAttachment(ctx context.Context, ns namespace.Name, id profile.AttachmentID) (profile.Attachment, error)
}

// profileTables returns the profile tables in backup.Tables.
func profileTables() []string {
	return []string{
		"profiles",
		"profile_revisions",
		"profile_revision_units",
		"profile_references",
		"profile_tags",
		"profile_labels",
		"profile_retractions",
		"profile_attachments",
	}
}

// seededProfiles names what seedBackupProfiles wrote.
type seededProfiles struct {
	kept string // A profile with two revisions.
	gone string // A deleted profile: its rows stay, with a delete time.
	id   map[string]profile.ID
	// attachment attaches the kept profile to the namespace.
	attachment profile.Attachment
}

// profileDocument is a small valid document with a sealed-looking value, so
// the round trip proves that the text travels byte for byte.
const profileDocument = "schemaVersion: 1\r\nvalues:\r\n  region: eu-west-1 # ünïcode ✓\r\n"

// seedBackupProfiles writes two profiles in acme, one with a second revision
// and one deleted. It returns nil for a store with no profile port.
func seedBackupProfiles(t *testing.T, s BackupStore, acme namespace.Namespace) *seededProfiles {
	t.Helper()

	seeder, ok := s.(ProfileSeeder)
	if !ok {
		return nil
	}

	store := seeder.ProfileStore()
	ctx := t.Context()
	seeded := &seededProfiles{
		kept:       "team/kept",
		gone:       "gone",
		id:         map[string]profile.ID{},
		attachment: profile.Attachment{},
	}

	for _, name := range []string{seeded.kept, seeded.gone} {
		id := profile.NewID()
		p := profile.Profile{
			ID: id, Namespace: acme.Name, Name: profile.Name(name), Latest: 1, CreatedAt: now(), CreatedBy: "alice",
			UpdatedAt: now(), DeletionProtection: false,
		}

		first := backupRevision(id, 1, name)

		_, err := store.Create(ctx, p, first, acme.Fence(), []audit.Entry{lifecycleEntry(acme.Name, "profile:write")})
		if err != nil {
			t.Fatalf("create profile %s: %v", name, err)
		}

		seeded.id[name] = id
	}

	keptID := seeded.id[seeded.kept]
	at := profile.Anchor{Namespace: acme.Name, ID: keptID, Latest: 1}

	// The second revision reads the profile that the seed deletes next, so
	// the round trip carries a read of a deleted profile.
	second := backupRevision(keptID, 2, "again")
	second.Reads = []profile.ID{seeded.id[seeded.gone]}
	second.Units = backupUnits(t, acme.Name)

	_, err := store.Save(ctx, at, second, acme.Fence(), []audit.Entry{lifecycleEntry(acme.Name, "profile:write")})
	if err != nil {
		t.Fatalf("save profile %s: %v", seeded.kept, err)
	}

	// A tag names the first revision, so the round trip carries a tag that
	// is not latest.
	stable := profile.TagMove{
		Namespace: acme.Name, Profile: keptID, Name: "stable", From: 0, To: 1, By: "alice", At: now(),
	}

	err = store.SetTag(ctx, stable, acme.Fence(), []audit.Entry{lifecycleEntry(acme.Name, "profile:write")})
	if err != nil {
		t.Fatalf("tag profile %s: %v", seeded.kept, err)
	}

	// Two labels, so the round trip carries the labels of a profile.
	labels := profile.LabelChange{
		Namespace: acme.Name, Profile: keptID, Before: nil,
		After: []profile.Label{{Key: "env", Value: "prod"}, {Key: "team", Value: ""}},
	}

	err = store.SetLabels(ctx, labels, acme.Fence(), []audit.Entry{lifecycleEntry(acme.Name, "profile:write")})
	if err != nil {
		t.Fatalf("label profile %s: %v", seeded.kept, err)
	}

	// Revision 1 is retracted, so its tag moves to revision 2 and the round
	// trip carries a retraction.
	retraction := profile.Retract{
		Namespace: acme.Name, Profile: keptID, Number: 1, Latest: 2, Tags: []profile.TagName{"stable"},
		Record: profile.Retraction{Replacement: 2, Reason: "retracted", By: "alice", At: now()},
	}

	err = store.Retract(ctx, retraction, acme.Fence(), []audit.Entry{lifecycleEntry(acme.Name, "profile:manage")})
	if err != nil {
		t.Fatalf("retract revision 1 of %s: %v", seeded.kept, err)
	}

	// The third revision reads nothing, so the delete of the read profile is
	// not in use.
	at.Latest = 2

	_, err = store.Save(ctx, at, backupRevision(keptID, 3, "drop the read"), acme.Fence(),
		[]audit.Entry{lifecycleEntry(acme.Name, "profile:write")})
	if err != nil {
		t.Fatalf("save profile %s: %v", seeded.kept, err)
	}

	gone := profile.Deletion{
		Namespace:  acme.Name,
		ID:         seeded.id[seeded.gone],
		Latest:     0,
		PurgeAfter: lifecycleEntry(acme.Name, "profile:manage").At.Add(profile.DeletedRetention),
	}
	err = store.Delete(ctx, gone, acme.Fence(), []audit.Entry{lifecycleEntry(acme.Name, "profile:manage")})
	if err != nil {
		t.Fatalf("delete profile %s: %v", seeded.gone, err)
	}

	seeded.attachment = seedBackupAttachment(t, seeder, acme, keptID)

	return seeded
}

// seedBackupAttachment attaches the profile id to the namespace acme, so the
// round trip carries an attachment.
func seedBackupAttachment(
	t *testing.T, seeder ProfileSeeder, acme namespace.Namespace, id profile.ID,
) profile.Attachment {
	t.Helper()

	a, err := profile.NewAttachment(profile.AttachmentParams{
		ID: profile.NewAttachmentID(), Profile: id, Object: identity.NamespaceObject(acme.Name), Tag: "stable",
		Position: 3, Authority: "usr-alice", CreatedBy: "alice", CreatedAt: now(), Version: 1,
	})
	if err != nil {
		t.Fatalf("new attachment: %v", err)
	}

	err = seeder.AttachProfile(t.Context(), a, acme.Fence(), []audit.Entry{lifecycleEntry(acme.Name, "profile:attach")})
	if err != nil {
		t.Fatalf("attach profile %s: %v", id, err)
	}

	return a
}

// backupUnits are the sources of revision 2 of the kept profile. No unit has
// their IDs, so the round trip carries sources that are gone.
func backupUnits(t *testing.T, ns namespace.Name) []profile.UnitRead {
	t.Helper()

	network, err := identity.UnitObject("opentofu", ns, "network")
	if err != nil {
		t.Fatalf("unit reference: %v", err)
	}

	app, err := identity.UnitObject("pulumi", ns, "app/dev")
	if err != nil {
		t.Fatalf("unit reference: %v", err)
	}

	return []profile.UnitRead{
		{Block: "net", Key: "App", Unit: app.WithUnitID("unt-gone-app")},
		{Block: "net", Key: "core", Unit: network.WithUnitID("unt-gone-network")},
	}
}

func backupRevision(id profile.ID, number int, reason string) profile.Revision {
	return profile.Revision{
		Profile: id, Number: number, Document: []byte(profileDocument), SHA256: fmt.Sprintf("%064x", number),
		Author: "alice", CreatedAt: now().Add(time.Duration(number) * time.Second), Reason: reason,
		Reads: nil, Units: nil, Retracted: nil,
	}
}

// checkProfileRowCounts checks that sum holds the rows of the profile tables,
// when the store keeps profiles: two profiles, one of them deleted, and four
// revisions.
func checkProfileRowCounts(t *testing.T, s BackupStore, sum backup.Summary) {
	t.Helper()

	if _, ok := s.(ProfileSeeder); !ok {
		return
	}

	want := map[string]int64{
		"profiles": 2, "profile_revisions": 4, "profile_revision_units": 2, "profile_references": 1, "profile_tags": 1,
		"profile_labels": 2, "profile_retractions": 1, "profile_attachments": 1,
	}
	for _, table := range profileTables() {
		if got := sum.RowCounts[table]; got != want[table] {
			t.Errorf("exported rows of %q = %d, want %d", table, got, want[table])
		}
	}
}

// checkRestoredProfiles checks that dst holds the kept profile with each
// revision, byte for byte, and the deleted profile in its recovery window,
// after a restore.
func checkRestoredProfiles(t *testing.T, dst RestoreStore, acme namespace.Namespace, seeded *seededProfiles) {
	t.Helper()

	seeder, ok := dst.(ProfileSeeder)
	if !ok || seeded == nil {
		return
	}

	store := seeder.ProfileStore()
	ctx := t.Context()

	kept, err := store.Get(ctx, acme.Name, profile.RefByName(profile.Name(seeded.kept)))
	if err != nil || kept.ID != seeded.id[seeded.kept] || kept.Latest != 3 {
		t.Fatalf("restored profile %s = %+v, %v, want its ID and revision 3", seeded.kept, kept, err)
	}

	for number := 1; number <= 3; number++ {
		r, revErr := store.Revision(ctx, acme.Name, kept.ID, profile.At{Number: number, Tag: ""})
		if revErr != nil || string(r.Document) != profileDocument || r.Number != number {
			t.Fatalf("restored revision %d = %+v, %v, want the document as written", number, r, revErr)
		}
	}

	if _, err = store.Get(ctx, acme.Name, profile.RefByName(profile.Name(seeded.gone))); err == nil {
		t.Errorf("restored deleted profile %s is live", seeded.gone)
	}

	checkRestoredReads(t, store, acme, kept.ID, seeded)
	checkRestoredUnits(t, store, acme, kept.ID)
	checkRestoredDeleted(t, store, acme, seeded)
	checkRestoredTag(t, store, acme, kept.ID)
	checkRestoredLabels(t, store, acme, kept.ID)

	checkRestoredAttachment(t, seeder, acme, seeded.attachment)
}

// checkRestoredAttachment checks that the store holds the attachment want after
// a restore.
func checkRestoredAttachment(
	t *testing.T, seeder ProfileSeeder, acme namespace.Namespace, want profile.Attachment,
) {
	t.Helper()

	got, err := seeder.ProfileAttachment(t.Context(), acme.Name, want.ID())
	if err != nil || got != want {
		t.Errorf("restored attachment = %+v, %v, want %+v", got, err, want)
	}
}

// checkRestoredUnits checks that revision 2 of the kept profile still has its
// sources after a restore.
func checkRestoredUnits(t *testing.T, store profile.Store, acme namespace.Namespace, kept profile.ID) {
	t.Helper()

	r, err := store.Revision(t.Context(), acme.Name, kept, profile.At{Number: 2, Tag: ""})
	if want := backupUnits(t, acme.Name); err != nil || !slices.Equal(r.Units, want) {
		t.Errorf("restored sources = %+v, %v, want %+v", r.Units, err, want)
	}
}

// checkRestoredDeleted checks that the deleted profile is in the list of
// deleted profiles after a restore of the backup, with its delete time and
// the end of its retention period, so a restore of the profile can still
// bring it back.
func checkRestoredDeleted(t *testing.T, store profile.Store, acme namespace.Namespace, seeded *seededProfiles) {
	t.Helper()

	page, err := store.ListDeleted(t.Context(), profile.DeletedFilter{
		Namespace: acme.Name, After: profile.DeletedCursor{Name: "", ID: ""}, Limit: 10,
	})

	deletedAt := lifecycleEntry(acme.Name, "profile:manage").At
	if err != nil || len(page.Profiles) != 1 || page.Profiles[0].ID != seeded.id[seeded.gone] ||
		!page.Profiles[0].DeletedAt.Equal(deletedAt) ||
		!page.Profiles[0].PurgeAfter.Equal(deletedAt.Add(profile.DeletedRetention)) {
		t.Fatalf("restored deleted profiles = %+v, %v, want %s with its delete time", page.Profiles, err, seeded.gone)
	}
}

// checkRestoredLabels checks that the kept profile still holds its two
// labels after a restore.
func checkRestoredLabels(t *testing.T, store profile.Store, acme namespace.Namespace, kept profile.ID) {
	t.Helper()

	got, err := store.Labels(t.Context(), acme.Name, kept)
	if err != nil || fmt.Sprint(got) != "[{env prod} {team }]" {
		t.Errorf("restored labels = %v, %v, want env=prod and team with no value", got, err)
	}
}

// checkRestoredTag checks that the tag stable of the kept profile still names
// revision 2, and that revision 1 is still retracted, after a restore.
func checkRestoredTag(t *testing.T, store profile.Store, acme namespace.Namespace, kept profile.ID) {
	t.Helper()

	tagged, err := store.Revision(t.Context(), acme.Name, kept, profile.At{Number: 0, Tag: "stable"})
	if err != nil || tagged.Number != 2 {
		t.Errorf("restored tag stable = revision %d, %v, want 2", tagged.Number, err)
	}

	first, err := store.Revision(t.Context(), acme.Name, kept, profile.At{Number: 1, Tag: ""})
	if err != nil || first.Retracted == nil || first.Retracted.Replacement != 2 {
		t.Errorf("restored revision 1 = %+v, %v, want it retracted for revision 2", first.Retracted, err)
	}
}

// checkRestoredReads checks that revision 2 of the kept profile still reads
// the deleted profile after a restore.
func checkRestoredReads(
	t *testing.T, store profile.Store, acme namespace.Namespace, kept profile.ID, seeded *seededProfiles,
) {
	t.Helper()

	newest, err := store.Revision(t.Context(), acme.Name, kept, profile.At{Number: 2, Tag: ""})
	if err != nil || !slices.Equal(newest.Reads, []profile.ID{seeded.id[seeded.gone]}) {
		t.Errorf("restored reads of revision 2 = %v, %v, want the deleted profile", newest.Reads, err)
	}
}
