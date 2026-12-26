package profiletest_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/profile"
)

// guardDoc has a secret of each access and a flag of each kind. No export and no
// block reads a secret of values.db.
const guardDoc = "schemaVersion: 1\nproviders:\n  flagged: { use: login/x, allowUntrustedPreviews: true, " +
	"with: { role: \"${ values.role }\" } }\n  plain: { use: login/y }\n  nested: { use: login/w, " +
	"allowUntrustedPreviews: true, with: { role: \"${ values.via }\" } }\nvalues:\n  role: one\n" +
	"  base: a\n  via: \"${ values.base }\"\n  db:\n" +
	"    read: { $secret: r1, $access: read }\n    write: { $secret: w1, $access: write }\n" +
	"    both: { $secret: b1 }\n    preview: { $secret: p1, $access: read, $allowUntrustedPreviews: true }\n" +
	"    apply: { $secret: a1, $access: write, $allowReviewUnitApplies: true }\n"

// newGuardFixture stores guardDoc as revision 1 of the profile root. The writer
// holds read and write, the opener open too, and the manager manage too.
func newGuardFixture(t *testing.T) openFixture {
	t.Helper()

	fx := newOpenFixture(t)
	fx.grants["writer"] = []identity.Action{read, write}
	fx.grants["opener"] = []identity.Action{read, write, open}
	fx.grants["manager"] = []identity.Action{read, write, manage}

	createOpenProfile(t, fx, "root", guardDoc)

	return fx
}

// lineOf returns the line of doc that holds the key.
func lineOf(t *testing.T, doc, key string) string {
	t.Helper()

	for line := range strings.Lines(doc) {
		if strings.HasPrefix(strings.TrimSpace(line), key+":") {
			return line
		}
	}

	t.Fatalf("no line %q in %s", key, doc)

	return ""
}

// partOf returns the text of a key of a flow map in line.
func partOf(t *testing.T, line, key string) string {
	t.Helper()

	_, rest, ok := strings.Cut(line, key+": ")
	if !ok {
		t.Fatalf("no %s in %q", key, line)
	}

	return strings.TrimRight(rest[:strings.IndexAny(rest, ",}")], " ")
}

// swapParts swaps the text of a key between two lines of doc.
func swapParts(t *testing.T, doc, one, two, key string) string {
	t.Helper()

	a, b := lineOf(t, doc, one), lineOf(t, doc, two)
	pa, pb := partOf(t, a, key), partOf(t, b, key)
	doc = strings.Replace(doc, a, strings.Replace(a, pa, pb, 1), 1)

	return strings.Replace(doc, b, strings.Replace(b, pb, pa, 1), 1)
}

// refusal is the parts of a refused change that a test checks. A flag refusal names
// its changes in the text only.
type refusal struct {
	flag    bool
	changes []string
	missing []string
}

func wantRefusal(t *testing.T, fx openFixture, err error, want refusal, denied int) {
	t.Helper()

	if !errors.Is(err, identity.ErrDenied) || errors.Is(err, profile.ErrFlagChange) != want.flag ||
		!strings.Contains(err.Error(), "("+strings.Join(want.changes, ", ")+")") {
		t.Fatalf("error = %v, want %+v", err, want)
	}

	if routing, ok := errors.AsType[*profile.RoutingError](err); ok == want.flag ||
		ok && !slices.Equal(routing.MissingIDs, want.missing) {
		t.Fatalf("error = %v (%+v), want %+v", err, routing, want)
	}

	if n := changesWithOutcome(fx, audit.OutcomeDenied); n != denied+1 {
		t.Errorf("denied audit entries = %d, want %d", n, denied+1)
	}
}

// TestSaveBindsSecretsAndFlags sends each change that moves a stored secret or a
// flag, as a caller that lacks one action.
func TestSaveBindsSecretsAndFlags(t *testing.T) {
	t.Parallel()

	replace := func(old, with string) func(*testing.T, string) string {
		return func(t *testing.T, doc string) string {
			t.Helper()

			if !strings.Contains(doc, old) {
				t.Fatalf("no %q in %s", old, doc)
			}

			return strings.Replace(doc, old, with, 1)
		}
	}
	swap := func(one, two, key string) func(*testing.T, string) string {
		return func(t *testing.T, doc string) string {
			t.Helper()

			return swapParts(t, doc, one, two, key)
		}
	}
	dropLine := func(key string) func(*testing.T, string) string {
		return func(t *testing.T, doc string) string {
			t.Helper()

			return strings.Replace(doc, lineOf(t, doc, key), "", 1)
		}
	}
	dropID := func(key string) func(*testing.T, string) string {
		return func(t *testing.T, doc string) string {
			t.Helper()

			line := lineOf(t, doc, key)

			return strings.Replace(doc, line, strings.Replace(line, ", $id: "+partOf(t, line, "$id"), "", 1), 1)
		}
	}

	for name, tc := range map[string]struct {
		subject string
		edit    func(*testing.T, string) string
		want    refusal
	}{
		"a write secret becomes a read secret": {
			"writer", replace("$access: write, $id", "$access: read, $id"), refusal{false, []string{"values.db.write"}, nil},
		},
		"a sealed text moves to another access": {
			"writer", swap("read", "write", "$sealed"),
			refusal{false, []string{"values.db.read", "values.db.write"}, nil},
		},
		"two entries swap their IDs": {
			"writer", swap("read", "write", "$id"),
			refusal{false, []string{"values.db.read", "values.db.write"}, nil},
		},
		"a sealed text has no ID": {
			"writer", dropID("both"), refusal{false, []string{"values.db.both"}, []string{"values.db.both"}},
		},
		"two blocks swap their IDs": {
			"opener", func(t *testing.T, doc string) string {
				t.Helper()

				return swapParts(t, doc, "flagged", "plain", " id")
			}, refusal{true, []string{"providers.flagged", "providers.plain"}, nil},
		},
		"a preview flag is cleared": {
			"opener", replace(", $allowUntrustedPreviews: true", ""),
			refusal{true, []string{"values.db.preview"}, nil},
		},
		"a preview flag is set": {
			"opener", replace("$access: read, $id", "$access: read, $allowUntrustedPreviews: true, $id"),
			refusal{true, []string{"values.db.read"}, nil},
		},
		"an apply flag is set": {
			"opener", replace("$access: write, $id", "$access: write, $allowReviewUnitApplies: true, $id"),
			refusal{true, []string{"values.db.write"}, nil},
		},
		"an entry with a flag is removed": {
			"opener", dropLine("apply"), refusal{true, []string{"values.db.apply"}, nil},
		},
		"a block with a flag is removed": {
			"opener", dropLine("flagged"), refusal{true, []string{"providers.flagged"}, nil},
		},
		"another secret gets into an entry with a flag": {
			"opener", swap("read", "preview", "$sealed"), refusal{true, []string{"values.db.preview"}, nil},
		},
		"a block with a flag changes": {
			"opener", replace("login/x", "login/z"), refusal{true, []string{"providers.flagged"}, nil},
		},
		"an input of a block with a flag changes": {
			"opener", replace("role: one", "role: two"), refusal{true, []string{"providers.flagged"}, nil},
		},
		"a value that the input of a block reads through an expression changes": {
			"opener", replace("  base: a", "  base: b"), refusal{true, []string{"providers.nested"}, nil},
		},
		"a change breaks both rules": {
			"writer", swap("read", "preview", "$sealed"), refusal{true, []string{"values.db.preview"}, nil},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fx := newGuardFixture(t)
			doc := tc.edit(t, documentOf(t, fx, "root", 1))

			_, err := saveAs(t, fx, tc.subject, "root", doc)
			wantRefusal(t, fx, err, tc.want, 0)

			if p, getErr := fx.m.Get(t.Context(), fx.ns, profile.RefByName("root")); getErr != nil || p.Latest != 1 {
				t.Errorf("the refused save made revision %d, %v", p.Latest, getErr)
			}

			if _, err = saveAs(t, fx, "admin", "root", doc); err != nil {
				t.Errorf("save as a caller with each action: %v", err)
			}
		})
	}
}

// TestSwappedPlainBlockIDs swaps the IDs of two login blocks with no flag.
func TestSwappedPlainBlockIDs(t *testing.T) {
	t.Parallel()

	fx := newGuardFixture(t)
	createOpenProfile(t, fx, "blocks", "schemaVersion: 1\nproviders:\n  a: { use: login/x }\n  b: { use: login/y }\n")

	_, err := saveAs(t, fx, "writer", "blocks", swapParts(t, documentOf(t, fx, "blocks", 1), "a", "b", " id"))
	wantRefusal(t, fx, err, refusal{false, []string{"providers.a", "providers.b"}, nil}, 0)
}

// TestDeniedEntryNamesBothActions reads the audit entry of a change that lacks two
// actions.
func TestDeniedEntryNamesBothActions(t *testing.T) {
	t.Parallel()

	fx := newGuardFixture(t)

	doc := swapParts(t, documentOf(t, fx, "root", 1), "read", "preview", "$sealed")
	if _, err := saveAs(t, fx, "writer", "root", doc); err == nil {
		t.Fatal("the save succeeded")
	}

	e := lastEntry(t, fx)
	last := e.Changes[len(e.Changes)-1]

	if e.Action != string(manage) || last.Key != "also needs" || last.New != string(open) {
		t.Errorf("denied entry = %+v", e)
	}
}

// TestAllowedWithWriteOnly makes the changes that need no more than profile:write.
func TestAllowedWithWriteOnly(t *testing.T) {
	t.Parallel()

	fx := newGuardFixture(t)
	doc := documentOf(t, fx, "root", 1)

	line := lineOf(t, doc, "preview")
	fresh := strings.Replace(line, "$sealed: "+partOf(t, line, "$sealed"), "$secret: p2", 1)

	if _, err := saveAs(t, fx, "writer", "root", strings.Replace(doc, line, fresh, 1)); err != nil {
		t.Fatalf("a new plain secret in an entry with a flag: %v", err)
	}

	stored := documentOf(t, fx, "root", 2)
	if !strings.Contains(lineOf(t, stored, "preview"), "$allowUntrustedPreviews: true") {
		t.Error("the flag is gone")
	}

	renamed := strings.Replace(stored, "    both:", "    other:", 1) + "  new: { $secret: n1 }\n"
	renamed = strings.Replace(renamed, "    preview:", "    renamed:", 1)
	if _, err := saveAs(t, fx, "writer", "root", renamed); err != nil {
		t.Fatalf("a rename and a new secret: %v", err)
	}
}

// TestImportBringsNoFlag changes a profile that imports flags. The flags count only in
// the document that holds them.
func TestImportBringsNoFlag(t *testing.T) {
	t.Parallel()

	fx := newGuardFixture(t)
	createOpenProfile(t, fx, "child", "schemaVersion: 1\nimports: [root]\nvalues:\n  own: 1\n")

	doc := documentOf(t, fx, "child", 1)
	if _, err := saveAs(t, fx, "writer", "child", strings.Replace(doc, "own: 1", "db: { preview: 2 }", 1)); err != nil {
		t.Errorf("a value over an imported entry with a flag: %v", err)
	}
}

// TestSaveOverNoIDs saves a document over a revision from before the server made IDs.
func TestSaveOverNoIDs(t *testing.T) {
	t.Parallel()

	fx := newGuardFixture(t)
	createOpenProfile(t, fx, "old", "schemaVersion: 1\nvalues:\n  a: { $secret: x }\n")

	doc := documentOf(t, fx, "old", 1)
	doc = strings.Replace(doc, ", $id: "+partOf(t, lineOf(t, doc, "a"), "$id"), "", 1)
	storeOpenRevision(t, fx, "old", doc)

	_, err := saveAs(t, fx, "writer", "old", doc+"  b: 1\n")
	wantRefusal(t, fx, err, refusal{false, []string{"values.a"}, []string{"values.a"}}, 0)

	if _, err = saveAs(t, fx, "opener", "old", doc+"  b: 1\n"); err != nil {
		t.Errorf("save with profile:open: %v", err)
	}
}

// TestSealedTextComesBack removes a write secret in one save, and adds its text to
// a read entry in the next one.
func TestSealedTextComesBack(t *testing.T) {
	t.Parallel()

	fx := newGuardFixture(t)
	doc := documentOf(t, fx, "root", 1)
	sealed := partOf(t, lineOf(t, doc, "write"), "$sealed")

	if _, err := saveAs(t, fx, "writer", "root", strings.Replace(doc, lineOf(t, doc, "write"), "", 1)); err != nil {
		t.Fatalf("remove: %v", err)
	}

	_, err := saveAs(t, fx, "writer", "root",
		documentOf(t, fx, "root", 2)+"  back: { $sealed: "+sealed+", $access: read }\n")
	wantRefusal(t, fx, err, refusal{false, []string{"values.back"}, []string{"values.back"}}, 0)

	if !strings.Contains(err.Error(), "keep the $id line") {
		t.Errorf("error = %v, want what to do", err)
	}
}

func rollbackTo(t *testing.T, fx openFixture, subject, name string, to int) error {
	t.Helper()

	p, err := fx.m.Get(t.Context(), fx.ns, profile.RefByName(profile.Name(name)))
	if err != nil {
		t.Fatalf("get %s: %v", name, err)
	}

	target := profile.Target{Namespace: fx.ns, Ref: profile.RefByName(profile.Name(name))}
	_, _, err = fx.svc.Rollback(t.Context(), openActor(subject), target, p.Latest, to)

	return err
}

func moveProd(t *testing.T, fx openFixture, subject, name string, revision int) error {
	t.Helper()

	target := profile.Target{Namespace: fx.ns, Ref: profile.RefByName(profile.Name(name))}
	_, _, err := fx.svc.SetTag(t.Context(), openActor(subject), target, "prod", revision)

	return err
}

func mustMoveProd(t *testing.T, fx openFixture, name string, revision int) {
	t.Helper()

	if err := moveProd(t, fx, "admin", name, revision); err != nil {
		t.Fatalf("tag: %v", err)
	}
}

// TestMovesCheckFlags rolls back and moves a tag to a revision with a flag.
func TestMovesCheckFlags(t *testing.T) {
	t.Parallel()

	fx := newGuardFixture(t)
	mustSaveRoot(t, fx, strings.Replace(documentOf(t, fx, "root", 1), ", $allowUntrustedPreviews: true", "", 1))

	want := refusal{true, []string{"values.db.preview"}, nil}
	wantRefusal(t, fx, rollbackTo(t, fx, "opener", "root", 1), want, 0)

	mustMoveProd(t, fx, "root", 2)
	wantRefusal(t, fx, moveProd(t, fx, "opener", "root", 1), want, 1)
	mustMoveProd(t, fx, "root", 1)

	if e := lastEntry(t, fx); e.Action != string(manage) || e.Changes[2].Key != "allowUntrustedPreviews" ||
		*e.Changes[2].Old != "false" || e.Changes[2].New != "true" {
		t.Errorf("entry of the flag = %+v", e)
	}

	if err := rollbackTo(t, fx, "admin", "root", 1); err != nil {
		t.Errorf("rollback as a caller with each action: %v", err)
	}
}

// TestMovesCheckAccess rolls back, moves a tag and retracts to a revision where a
// secret has another access.
func TestMovesCheckAccess(t *testing.T) {
	t.Parallel()

	fx := newGuardFixture(t)
	mustSaveRoot(t, fx, strings.Replace(documentOf(t, fx, "root", 1), "$access: write, $id", "$access: read, $id", 1))
	mustSaveRoot(t, fx, documentOf(t, fx, "root", 2))
	mustMoveProd(t, fx, "root", 2)

	want := refusal{false, []string{"values.db.write"}, nil}
	wantRefusal(t, fx, moveProd(t, fx, "writer", "root", 1), want, 0)

	fx.grants["manager"] = []identity.Action{read, manage}
	by := openActor("manager")
	by.By.Reason = "a test"

	_, _, err := fx.svc.Retract(t.Context(), by,
		profile.Target{Namespace: fx.ns, Ref: profile.RefByName("root")}, 2, 1)
	wantRefusal(t, fx, err, want, 1)
	wantRefusal(t, fx, rollbackTo(t, fx, "writer", "root", 1), want, 2)
}

// TestMovesOfTheSameSecrets need no more than profile:write.
func TestMovesOfTheSameSecrets(t *testing.T) {
	t.Parallel()

	fx := newGuardFixture(t)
	mustSaveRoot(t, fx, documentOf(t, fx, "root", 1)+"  note: x\n")
	mustMoveProd(t, fx, "root", 2)

	if err := moveProd(t, fx, "writer", "root", 1); err != nil {
		t.Errorf("move of the tag: %v", err)
	}

	if err := rollbackTo(t, fx, "writer", "root", 1); err != nil {
		t.Errorf("rollback: %v", err)
	}
}

// TestTagMadeAgain deletes a tag and makes it again on the same revision.
func TestTagMadeAgain(t *testing.T) {
	t.Parallel()

	fx := newGuardFixture(t)
	createOpenProfile(t, fx, "one", "schemaVersion: 1\nvalues:\n  a: { $secret: x }\n")
	mustMoveProd(t, fx, "one", 1)

	if err := moveProd(t, fx, "writer", "one", 0); err != nil {
		t.Fatalf("delete the tag: %v", err)
	}

	wantRefusal(t, fx, moveProd(t, fx, "writer", "one", 1), refusal{false, []string{"values.a"}, nil}, 0)

	if err := moveProd(t, fx, "opener", "one", 1); err != nil {
		t.Errorf("make the tag again with profile:open: %v", err)
	}
}

// TestMovesWithNoIDs moves between revisions from before the server made IDs.
func TestMovesWithNoIDs(t *testing.T) {
	t.Parallel()

	fx := newGuardFixture(t)
	createOpenProfile(t, fx, "old", "schemaVersion: 1\nvalues:\n  a: { $secret: x }\n")

	doc := documentOf(t, fx, "old", 1)
	line := lineOf(t, doc, "a")
	doc = strings.Replace(doc, ", $id: "+partOf(t, line, "$id"), "", 1)

	storeOpenRevision(t, fx, "old", doc)
	storeOpenRevision(t, fx, "old", doc+"  b: 1\n")
	mustMoveProd(t, fx, "old", 2)

	// The caller sent no text, so no answer names an $id line.
	want := refusal{false, []string{"values.a"}, nil}
	wantRefusal(t, fx, moveProd(t, fx, "writer", "old", 3), want, 0)
	wantRefusal(t, fx, rollbackTo(t, fx, "writer", "old", 2), want, 1)

	if err := rollbackTo(t, fx, "opener", "old", 2); err != nil {
		t.Errorf("rollback with profile:open: %v", err)
	}
}

// TestCreateWithAFlag creates a profile with a flag.
func TestCreateWithAFlag(t *testing.T) {
	t.Parallel()

	fx := newGuardFixture(t)
	doc := "schemaVersion: 1\nvalues:\n  a: { $secret: x, $access: read, $allowUntrustedPreviews: true }\n"

	_, _, err := fx.svc.Create(t.Context(), openActor("opener"), fx.ns, newProfileInput("two", doc, ""))
	wantRefusal(t, fx, err, refusal{true, []string{"values.a"}, nil}, 0)

	if _, err = fx.m.Get(t.Context(), fx.ns, profile.RefByName("two")); !errors.Is(err, profile.ErrNotFound) {
		t.Errorf("the refused create made a profile: %v", err)
	}

	_, _, err = fx.svc.Create(t.Context(), openActor("manager"), fx.ns, newProfileInput("two", doc, ""))
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	e := lastEntry(t, fx)
	if id := readIDs(t, fx, "two", 1)["a"]; e.Changes[1].New != id || id == "" || e.Changes[2].New != "true" {
		t.Errorf("entry of the flag = %+v, want the ID %s", e, id)
	}
}

// TestSaveWritesOneEntryForEachFlag clears one flag and sets another.
func TestSaveWritesOneEntryForEachFlag(t *testing.T) {
	t.Parallel()

	fx := newGuardFixture(t)
	doc := strings.Replace(documentOf(t, fx, "root", 1), ", $allowUntrustedPreviews: true", "", 1)
	doc = strings.Replace(doc, "$access: write, $id", "$access: write, $allowReviewUnitApplies: true, $id", 1)
	before := changesWithOutcome(fx, audit.OutcomeSuccess)

	if _, err := saveAs(t, fx, "manager", "root", doc); err != nil {
		t.Fatalf("save: %v", err)
	}

	if n := changesWithOutcome(fx, audit.OutcomeSuccess) - before; n != 3 {
		t.Errorf("the save wrote %d audit entries, want the save and two flags", n)
	}
}

// changesWithOutcome counts the audit entries of changes with outcome.
func changesWithOutcome(fx openFixture, outcome audit.Outcome) int {
	fx.m.mu.Lock()
	defer fx.m.mu.Unlock()

	n := 0

	for i := range fx.m.entries[fx.ns] {
		if e := &fx.m.entries[fx.ns][i]; e.Kind == audit.KindChange && e.Outcome == outcome {
			n++
		}
	}

	return n
}
