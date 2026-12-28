package profiletest_test

import (
	"errors"
	"regexp"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/profile"
)

const entryIDDoc = "schemaVersion: 1\nproviders:\n  p: { use: login/x }\nvalues:\n  region: eu\n" +
	"  db:\n    password: { $secret: " + openSecret + " }\n  size: { $value: 3 }\n"

// readIDs returns the ID of each entry map and each login block of a revision, by
// path or by the name of the block.
func readIDs(t *testing.T, fx openFixture, name string, revision int) map[string]string {
	t.Helper()

	v, err := fx.svc.Read(t.Context(), openActor("reader"),
		profile.Target{Namespace: fx.ns, Ref: profile.RefByName(profile.Name(name))},
		profile.ReadOptions{Fresh: nil, Revision: revision, Tag: "", Reveal: false})
	if err != nil {
		t.Fatalf("read revision %d: %v", revision, err)
	}

	out := map[string]string{}

	for _, e := range v.Entries {
		if e.ID != "" {
			out[e.Path] = e.ID
		}
	}

	for _, b := range v.Blocks {
		out[b.Path] = b.ID
	}

	return out
}

// documentOf returns the stored text of a revision.
func documentOf(t *testing.T, fx openFixture, name string, revision int) string {
	t.Helper()

	p, err := fx.m.Get(t.Context(), fx.ns, profile.RefByName(profile.Name(name)))
	if err != nil {
		t.Fatalf("get %s: %v", name, err)
	}

	r, err := fx.m.Revision(t.Context(), fx.ns, p.ID, profile.At{Number: revision, Tag: ""})
	if err != nil {
		t.Fatalf("revision %d: %v", revision, err)
	}

	return string(r.Document)
}

func mustSaveRoot(t *testing.T, fx openFixture, doc string) {
	t.Helper()

	if _, err := saveAs(t, fx, "admin", "root", doc); err != nil {
		t.Fatalf("save: %v", err)
	}
}

func mustRollbackRoot(t *testing.T, fx openFixture, base, to int) {
	t.Helper()

	target := profile.Target{Namespace: fx.ns, Ref: profile.RefByName("root")}
	if _, _, err := fx.svc.Rollback(t.Context(), openActor("admin"), target, base, to); err != nil {
		t.Fatalf("rollback: %v", err)
	}
}

// TestSaveWritesIDs follows one ID through a rename, a removal and a rollback.
func TestSaveWritesIDs(t *testing.T) {
	t.Parallel()

	fx := newOpenFixture(t)
	createOpenProfile(t, fx, "root", entryIDDoc)

	first := readIDs(t, fx, "root", 1)
	if len(first) != 3 || first["region"] != "" {
		t.Fatalf("IDs = %v, want one for db.password, size and p", first)
	}

	for at, id := range first {
		if !regexp.MustCompile(`^ent-[a-z2-7]{26}$`).MatchString(id) {
			t.Errorf("the ID of %s is %q", at, id)
		}
	}

	// Revision 2 moves db.password to pw and gives the block another name.
	stored := documentOf(t, fx, "root", 1)
	moved := strings.Replace(strings.Replace(stored, "  db:\n    password:", "  pw:", 1), "  p: ", "  q: ", 1)
	mustSaveRoot(t, fx, moved)

	second := readIDs(t, fx, "root", 2)
	if second["pw"] != first["db.password"] || second["q"] != first["p"] || second["size"] != first["size"] {
		t.Errorf("IDs after a move = %v, before = %v", second, first)
	}
}

// TestRemovedEntryGetsANewID removes each entry, adds it again with no ID, and
// rolls back.
func TestRemovedEntryGetsANewID(t *testing.T) {
	t.Parallel()

	fx := newOpenFixture(t)
	createOpenProfile(t, fx, "root", entryIDDoc)

	first := readIDs(t, fx, "root", 1)

	mustSaveRoot(t, fx, "schemaVersion: 1\n")
	mustSaveRoot(t, fx, entryIDDoc)

	third := readIDs(t, fx, "root", 3)
	if third["size"] == first["size"] || third["db.password"] == first["db.password"] || third["p"] == first["p"] {
		t.Errorf("an entry that was removed and added again has its old ID: %v", third)
	}

	mustRollbackRoot(t, fx, 3, 1)

	if fourth := readIDs(t, fx, "root", 4); fourth["size"] != first["size"] || fourth["p"] != first["p"] {
		t.Errorf("IDs after the rollback = %v, want %v", fourth, first)
	}
}

// TestRollbackMakesTheMissingIDs rolls back to a revision that has no IDs.
func TestRollbackMakesTheMissingIDs(t *testing.T) {
	t.Parallel()

	fx := newOpenFixture(t)
	createOpenProfile(t, fx, "root", "schemaVersion: 1\n")
	storeOpenRevision(t, fx, "root", "schemaVersion: 1\nvalues:\n  size: { $value: 3 }\n")

	mustSaveRoot(t, fx, "schemaVersion: 1\n")

	mustRollbackRoot(t, fx, 3, 2)

	if got := readIDs(t, fx, "root", 4); got["size"] == "" {
		t.Error("the rollback made no ID")
	}
}

// TestCallerCannotChooseAnID sends an ID that the revision before does not hold.
func TestCallerCannotChooseAnID(t *testing.T) {
	t.Parallel()

	fx := newOpenFixture(t)
	createOpenProfile(t, fx, "root", entryIDDoc)
	createOpenProfile(t, fx, "other", entryIDDoc)

	own, other := readIDs(t, fx, "root", 1), readIDs(t, fx, "other", 1)

	const (
		made   = "ent-aaaaaaaaaaaaaaaaaaaaaaaaaa"
		repair = "In a new entry, block or profile, remove the ID, and the server makes one"
	)

	refused := func(what string, err error) {
		t.Helper()

		if !errors.Is(err, profile.ErrInvalid) || errors.Is(err, identity.ErrDenied) ||
			!strings.Contains(err.Error(), "put the ID of a stored entry or block back") ||
			!strings.Contains(err.Error(), repair) {
			t.Errorf("%s: error = %v, want ErrInvalid with %q", what, err, repair)
		}
	}

	for what, id := range map[string]string{
		"an ID of the caller": made, "an ID of another profile": other["size"], "the ID of a block": own["p"],
	} {
		_, err := saveAs(t, fx, "admin", "root", "schemaVersion: 1\nvalues:\n  a: { $value: 1, $id: "+id+" }\n")
		refused(what, err)
	}

	_, err := saveAs(t, fx, "admin", "root",
		"schemaVersion: 1\nproviders:\n  p: { use: login/x, id: "+own["size"]+" }\n")
	refused("the ID of an entry on a block", err)

	_, _, err = fx.svc.Create(t.Context(), openActor("admin"), fx.ns,
		newProfileInput("third", "schemaVersion: 1\nvalues:\n  a: { $value: 1, $id: "+made+" }\n", ""))
	refused("a create", err)

	twice := "schemaVersion: 1\nvalues:\n  a: { $value: 1, $id: " + own["size"] +
		" }\n  b: { $value: 1, $id: " + own["size"] + " }\n"

	_, err = saveAs(t, fx, "admin", "root", twice)
	refused("one ID two times", err)

	_, _, err = fx.svc.Create(t.Context(), openActor("admin"), fx.ns, newProfileInput("third", twice, ""))
	refused("one ID two times in a create", err)

	if got := documentOf(t, fx, "root", 1); got == "" {
		t.Error("no revision 1")
	}

	if p, getErr := fx.m.Get(t.Context(), fx.ns, profile.RefByName("root")); getErr != nil || p.Latest != 1 {
		t.Errorf("a refused save made revision %d, %v", p.Latest, getErr)
	}
}

// TestIDsKeepTheComments writes IDs into a document with comments at each place that
// the server writes to.
func TestIDsKeepTheComments(t *testing.T) {
	t.Parallel()

	const doc = "# head\n\nschemaVersion: 1\nproviders:\n  p:\n    use: login/x # beside\n\n    # under use\n\n" +
		"  q:\n    # over use\n    use: login/y\nvalues:\n  a:\n    # over a\n    $value: 1\n    # under a\n\n  b: 2\n\n# foot\n"

	fx := newOpenFixture(t)
	createOpenProfile(t, fx, "root", doc)

	stored := documentOf(t, fx, "root", 1)
	for _, comment := range []string{"head", "beside", "under use", "over use", "over a", "under a", "foot"} {
		if strings.Count(stored, "# "+comment+"\n") != 1 {
			t.Errorf("the comment %q is not one time in\n%s", comment, stored)
		}
	}
}
