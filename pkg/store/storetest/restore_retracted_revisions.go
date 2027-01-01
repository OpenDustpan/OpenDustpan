package storetest

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/audit/audittest"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// retractionCase drives the profiles of one namespace of one store.
type retractionCase struct {
	store    RestoreStore
	profiles profile.Store
	ns       namespace.Name
	ids      map[string]profile.ID
}

func newRetractionCase(t *testing.T, s RestoreStore) retractionCase {
	t.Helper()

	seeder, ok := s.(ProfileSeeder)
	if !ok {
		skipPartialStore(t, s)
		t.Fatal("the store keeps no profiles")
	}

	return retractionCase{
		store: s, profiles: seeder.ProfileStore(), ns: newNamespace(t, s, "acme").Name, ids: map[string]profile.ID{},
	}
}

func (c retractionCase) fence(t *testing.T) namespace.Fence {
	t.Helper()

	ns, err := c.store.GetNamespace(t.Context(), c.ns)
	mustDo(t, "read the namespace", err)

	return ns.Fence()
}

func (c retractionCase) entries() []audit.Entry {
	return []audit.Entry{lifecycleEntry(c.ns, "profile:write")}
}

// create creates the profile name with revisions 1 to latest.
func (c retractionCase) create(t *testing.T, name string, latest int) {
	t.Helper()

	id := profile.NewID()
	c.ids[name] = id

	_, err := c.profiles.Create(t.Context(), profile.Profile{
		ID: id, Namespace: c.ns, Name: profile.Name(name), Latest: 1, CreatedAt: now(), CreatedBy: "alice",
		UpdatedAt: now(), DeletionProtection: false,
	}, backupRevision(id, 1, name), c.fence(t), c.entries())
	mustDo(t, "create profile "+name, err)

	for number := 2; number <= latest; number++ {
		c.save(t, name, backupRevision(id, number, name))
	}
}

func (c retractionCase) save(t *testing.T, name string, r profile.Revision) {
	t.Helper()

	at := profile.Anchor{Namespace: c.ns, ID: c.ids[name], Latest: r.Number - 1}
	_, err := c.profiles.Save(t.Context(), at, r, c.fence(t), c.entries())
	mustDo(t, fmt.Sprintf("save revision %d of %s", r.Number, name), err)
}

func (c retractionCase) moveTag(t *testing.T, name string, tag profile.TagName, from, to int) error {
	t.Helper()

	return c.profiles.SetTag(t.Context(), profile.TagMove{
		Namespace: c.ns, Profile: c.ids[name], Name: tag, From: from, To: to, By: "alice", At: now(),
	}, c.fence(t), c.entries())
}

func retractionRecord(replacement int) profile.Retraction {
	return profile.Retraction{Replacement: replacement, Reason: "a secret in a plain value", By: "carol", At: now()}
}

// retractCall is one retraction of a revision by a person.
type retractCall struct {
	tags                        []profile.TagName
	number, replacement, latest int
}

func (c retractionCase) retract(t *testing.T, name string, r retractCall) {
	t.Helper()

	mustDo(t, fmt.Sprintf("retract revision %d of %s", r.number, name), c.profiles.Retract(t.Context(), profile.Retract{
		Namespace: c.ns, Profile: c.ids[name], Number: r.number, Latest: r.latest, Tags: r.tags,
		Record: retractionRecord(r.replacement),
	}, c.fence(t), c.entries()))
}

// checkRetraction wants revision number of the profile name with the record
// want, or not retracted when want is nil.
func (c retractionCase) checkRetraction(t *testing.T, name string, number int, want *profile.Retraction) {
	t.Helper()

	at := profile.At{Number: number, Tag: ""}

	r, err := c.profiles.Revision(t.Context(), c.ns, c.ids[name], at)
	mustDo(t, fmt.Sprintf("read revision %d of %s", number, name), err)

	if !reflect.DeepEqual(r.Retracted, want) {
		t.Errorf("retraction of revision %d of %s = %+v, want %+v", number, name, r.Retracted, want)
	}
}

// checkEntries wants one audit entry of the restore for each of want, which
// holds an action, the profile and a part of the object text.
func (c retractionCase) checkEntries(t *testing.T, want ...[3]string) {
	t.Helper()

	store, ok := c.store.(audit.Store)
	if !ok {
		t.Fatal("the store keeps no audit log")
	}

	entries := slices.DeleteFunc(audittest.All(t, store, audit.ServerScope), func(e audit.Entry) bool {
		return e.Action != backup.ActionKeptRevisionRetracted && e.Action != backup.ActionLeftRevisionOpen
	})

	if len(entries) != len(want) {
		t.Errorf("the restore wrote %d entries of profile revisions, want %d", len(entries), len(want))
	}

	for _, w := range want {
		if !slices.ContainsFunc(entries, func(e audit.Entry) bool {
			return e.Action == w[0] && e.ObjectID == string(c.ids[w[1]]) && strings.HasSuffix(e.Object, w[2]) &&
				e.Reason != ""
		}) {
			t.Errorf("no audit entry %s of profile %s ends with %q: %+v", w[0], w[1], w[2], entries)
		}
	}
}

// fill makes the profiles of the backup.
func (c retractionCase) fill(t *testing.T) {
	t.Helper()

	c.create(t, "app", 2)
	c.create(t, "only", 1)
	c.create(t, "same", 3)
	c.create(t, "before", 2)
	c.create(t, "free", 2)

	mustDo(t, "tag app", errors.Join(c.moveTag(t, "app", "stable", 0, 2), c.moveTag(t, "app", "canary", 0, 2),
		c.moveTag(t, "app", "old", 0, 1)))
	mustDo(t, "tag only", c.moveTag(t, "only", "first", 0, 1))
	c.retract(t, "before", retractCall{number: 1, replacement: 2, latest: 2, tags: nil})
}

// retractAfter retracts revisions after the backup.
func (c retractionCase) retractAfter(t *testing.T) {
	t.Helper()

	c.save(t, "app", backupRevision(c.ids["app"], 3, "app"))
	c.retract(t, "app", retractCall{number: 2, replacement: 3, latest: 3, tags: []profile.TagName{"canary", "stable"}})
	c.save(t, "only", backupRevision(c.ids["only"], 2, "only"))
	c.retract(t, "only", retractCall{number: 1, replacement: 2, latest: 2, tags: []profile.TagName{"first"}})
	c.retract(t, "same", retractCall{number: 2, replacement: 3, latest: 3, tags: nil})
}

// testRestoreKeepsRevisionsRetracted proves that a restore opens no profile
// revision that somebody retracted after the backup, that it copies the whole
// record, that it moves no tag, and that a person can use the profile again.
func testRestoreKeepsRevisionsRetracted(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	forEachRestoreKind(t, func(t *testing.T, kind RestoreKind) {
		t.Helper()

		s := newStore(t)
		c := newRetractionCase(t, s)
		c.fill(t)
		restoreKind(t, swapStores{src: s, dst: s}, kind, func() { c.retractAfter(t) })

		c.checkKept(t)
		c.checkEntries(
			t,
			[3]string{
				backup.ActionKeptRevisionRetracted,
				"app",
				"replacement 1 in place of 3, refused tags canary, stable",
			},
			[3]string{backup.ActionKeptRevisionRetracted, "only", "replacement none in place of 2, refused tags first"},
			[3]string{backup.ActionKeptRevisionRetracted, "same", "retracted, replacement 3"},
		)

		// A backup can hold a record with no replacement.
		restoreKind(t, swapStores{src: s, dst: s}, kind, func() {})
		c.checkKept(t)

		c.save(t, "only", backupRevision(c.ids["only"], 2, "new"))
		mustDo(t, "move the refused tag", c.moveTag(t, "only", "first", 1, 2))
	})
}

func (c retractionCase) checkKept(t *testing.T) {
	t.Helper()

	first, second, third := retractionRecord(1), retractionRecord(2), retractionRecord(3)
	none := retractionRecord(0)

	c.checkRetraction(t, "app", 1, nil)
	c.checkRetraction(t, "app", 2, &first)
	c.checkRetraction(t, "only", 1, &none)
	c.checkRetraction(t, "same", 1, nil)
	c.checkRetraction(t, "same", 2, &third)
	c.checkRetraction(t, "same", 3, nil)
	c.checkRetraction(t, "before", 1, &second)
	c.checkRetraction(t, "free", 1, nil)
	c.checkRetraction(t, "free", 2, nil)

	tags, err := c.profiles.Tags(t.Context(), c.ns, c.ids["app"])
	mustDo(t, "read the tags of app", err)

	got := map[profile.TagName]int{}
	for _, tag := range tags {
		got[tag.Name] = tag.Revision
	}

	delete(got, profile.TagLatest)

	want := map[profile.TagName]int{"canary": 2, "old": 1, "stable": 2}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("tags of app = %v, want %v: a restore moves no tag", got, want)
	}

	if err := c.moveTag(t, "app", "old", 1, 2); !errors.Is(err, profile.ErrInvalid) {
		t.Errorf("a tag to the retracted revision = %v, want ErrInvalid", err)
	}
}

// testRestoreReportsRetractions proves the result of a swap for the retracted
// profile revisions.
func testRestoreReportsRetractions(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	s := newStore(t)
	c := newRetractionCase(t, s)

	keeper, ok := s.(backup.AccessKeepingApplier)
	if !ok {
		skipPartialStore(t, s)
		t.Fatal("the store cannot keep the access tables in a restore")
	}

	c.fill(t)

	ps := portableRestoreStores(t, s, s)
	sink, sum, files := exportPortable(t, ps.src)

	c.retractAfter(t)

	_, err := ps.dst.StagePortable(t.Context(), sink.read, backup.WantOf(sum), files, StageAs(t, ps.dst))
	mustDo(t, "stage the backup", err)

	got, err := keeper.ApplyStagingKeepingAccess(t.Context())
	mustDo(t, "apply the backup", err)

	slices.SortFunc(got.Retractions.Revisions, func(a, b backup.RetractionChange) int {
		return strings.Compare(a.Profile, b.Profile)
	})

	want := backup.RetractionChanges{
		Kept: 3, ChangedReplacements: 2, RefusedTags: 3, OtherDocuments: 0,
		Revisions: []backup.RetractionChange{
			{
				Namespace: "acme", ProfileID: string(c.ids["app"]), Profile: "app", Revision: 2, RevisionBefore: 0,
				Retracted: true,
				Newest:    true, Replacement: 1, ReplacementChanged: true, ReplacementBefore: 3,
				Tags: []string{"canary", "stable"},
			},
			{
				Namespace:          "acme",
				ProfileID:          string(c.ids["only"]),
				Profile:            "only",
				Revision:           1,
				RevisionBefore:     0,
				Retracted:          true,
				Newest:             true,
				Replacement:        0,
				ReplacementChanged: true,
				ReplacementBefore:  2,
				Tags:               []string{"first"},
			},
			{
				Namespace: "acme", ProfileID: string(c.ids["same"]), Profile: "same", Revision: 2, RevisionBefore: 0,
				Retracted: true,
				Newest:    false, Replacement: 3, ReplacementChanged: false, ReplacementBefore: 3, Tags: nil,
			},
		},
	}

	if !reflect.DeepEqual(got.Retractions, want) {
		t.Errorf("result of the retractions = %+v, want %+v", got.Retractions, want)
	}
}

// testRestoreLeavesOtherRevisionsOpen proves that a restore brings no
// retraction over when the backup holds another document with the number, and
// that it names the revision.
func testRestoreLeavesOtherRevisionsOpen(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	forEachRestoreKind(t, func(t *testing.T, kind RestoreKind) {
		t.Helper()

		s := newStore(t)
		c := newRetractionCase(t, s)
		c.create(t, "app", 1)

		toFirst := backupOf(t, s)

		c.save(t, "app", documentRevision(c.ids["app"], 2, "other"))

		toOther := backupOf(t, s)

		// The restore takes revision 2 away, so its number names another
		// document after the next save.
		toFirst(t, kind)
		c.save(t, "app", backupRevision(c.ids["app"], 2, "app"))
		c.save(t, "app", backupRevision(c.ids["app"], 3, "app"))
		c.retract(t, "app", retractCall{number: 2, replacement: 1, latest: 3, tags: nil})
		toOther(t, kind)

		c.checkRetraction(t, "app", 2, nil)
		c.checkEntries(t, [3]string{
			backup.ActionLeftRevisionOpen, "app",
			"did not retract revision 2 of profile app (" + string(c.ids["app"]) + ") of namespace acme",
		})
	})
}

// documentRevision returns revision number of the profile id with a document of
// its own, which text names.
func documentRevision(id profile.ID, number int, text string) profile.Revision {
	r := backupRevision(id, number, text)
	r.Document = []byte(profileDocument + "# " + text + "\n")
	r.SHA256 = fmt.Sprintf("%x", sha256.Sum256(r.Document))

	return r
}

// testRestoreComparesTheDocument proves that a wrong digest in the backup does
// not open a retracted revision: nothing compares the digest with the document.
func testRestoreComparesTheDocument(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	forEachRestoreKind(t, func(t *testing.T, kind RestoreKind) {
		t.Helper()

		s := newStore(t)
		c := newRetractionCase(t, s)
		c.create(t, "app", 1)

		toFirst := backupOf(t, s)

		wrong := documentRevision(c.ids["app"], 2, "leak")
		wrong.SHA256 = strings.Repeat("ab", 32)
		c.save(t, "app", wrong)

		toWrong := backupOf(t, s)

		toFirst(t, kind)
		c.save(t, "app", documentRevision(c.ids["app"], 2, "leak"))
		c.save(t, "app", documentRevision(c.ids["app"], 3, "clean"))
		c.retract(t, "app", retractCall{number: 2, replacement: 1, latest: 3, tags: nil})
		toWrong(t, kind)

		first := retractionRecord(1)
		c.checkRetraction(t, "app", 2, &first)
	})
}

// testRestoreRetractsARenumberedDocument proves that a restore retracts a
// document that the backup holds under another number, and that a revision with
// the same document stays open when it was open before the restore too.
func testRestoreRetractsARenumberedDocument(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	forEachRestoreKind(t, func(t *testing.T, kind RestoreKind) {
		t.Helper()

		s := newStore(t)
		c := newRetractionCase(t, s)
		c.create(t, "app", 1)
		c.create(t, "twice", 3)

		toFirst := backupOf(t, s)

		c.save(t, "app", documentRevision(c.ids["app"], 2, "leak"))

		toLeak := backupOf(t, s)

		// The restore takes revision 2 away. The same document comes back as
		// revision 3.
		toFirst(t, kind)
		c.save(t, "app", documentRevision(c.ids["app"], 2, "clean"))
		c.save(t, "app", documentRevision(c.ids["app"], 3, "leak"))
		c.save(t, "app", documentRevision(c.ids["app"], 4, "cleaner"))
		c.retract(t, "app", retractCall{number: 3, replacement: 2, latest: 4, tags: nil})
		c.retract(t, "twice", retractCall{number: 1, replacement: 2, latest: 3, tags: nil})
		toLeak(t, kind)

		first, second := retractionRecord(1), retractionRecord(2)
		c.checkRetraction(t, "app", 1, nil)
		c.checkRetraction(t, "app", 2, &first)
		c.checkRetraction(t, "twice", 1, &second)
		c.checkRetraction(t, "twice", 2, nil)
		c.checkRetraction(t, "twice", 3, nil)
		c.checkEntries(t,
			[3]string{backup.ActionKeptRevisionRetracted, "app", "which had the number 3, replacement 1 in place of 2"},
			[3]string{backup.ActionKeptRevisionRetracted, "twice", "retracted, replacement 2"})
	})
}

// backupOf exports s and returns the restore of this export into s.
func backupOf(t *testing.T, s RestoreStore) func(t *testing.T, kind RestoreKind) {
	t.Helper()

	ps := portableRestoreStores(t, s, s)
	sink, sum, files := exportPortable(t, ps.src)

	return func(t *testing.T, kind RestoreKind) {
		t.Helper()

		_, err := ps.dst.StagePortable(t.Context(), sink.read, backup.WantOf(sum), files, StageAs(t, ps.dst))
		mustDo(t, "stage the backup", err)
		ApplyStagedAs(t, ps.dst, kind)
	}
}
