package profiletest_test

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"testing"

	"opendustpan.org/opendustpan/pkg/profile"
)

func closureNames(t *testing.T, fx openFixture, root profile.Profile, at profile.At) ([]string, error) {
	t.Helper()

	got, err := fx.svc.ReadClosure(t.Context(), fx.ns, root.ID, at)

	names := make([]string, 0, len(got))
	for i := range got {
		names = append(names, string(got[i].Name))
	}

	slices.Sort(names)

	return names, err
}

func TestReadClosureFollowsEachRead(t *testing.T) {
	t.Parallel()

	fx := newOpenFixture(t)
	createOpenProfile(t, fx, "deep", "schemaVersion: 1\n")
	createOpenProfile(t, fx, "left", "schemaVersion: 1\nimports: [deep]\n")
	createOpenProfile(t, fx, "right", "schemaVersion: 1\nimports: [{ profile: deep, merge: false }]\n")
	createOpenProfile(t, fx, "read", "schemaVersion: 1\n")
	root := createOpenProfile(t, fx, "root",
		"schemaVersion: 1\nimports: [left, right]\nvalues:\n  v: ${profiles[\"read\"].x}\n")

	got, err := closureNames(t, fx, root, profile.At{Number: 0, Tag: ""})
	if want := []string{"deep", "left", "read", "right"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("closure = %v, %v, want %v", got, err, want)
	}
}

// TestReadClosureReadsTheNamedRevision proves that the walk reads the revision
// that the document names, and not the newest one.
func TestReadClosureReadsTheNamedRevision(t *testing.T) {
	t.Parallel()

	fx := newOpenFixture(t)
	createOpenProfile(t, fx, "old", "schemaVersion: 1\n")
	createOpenProfile(t, fx, "new", "schemaVersion: 1\n")
	mid := createOpenProfile(t, fx, "mid", "schemaVersion: 1\nimports: [old]\n")
	target := profile.Target{Namespace: fx.ns, Ref: profile.RefByID(mid.ID)}

	if _, _, err := fx.svc.SetTag(t.Context(), openActor("admin"), target, "stable", 1); err != nil {
		t.Fatal(err)
	}

	_, _, err := fx.svc.Save(t.Context(), openActor("admin"), target, profile.Change{
		Base: 1, Document: []byte("schemaVersion: 1\nimports: [new]\n"), Reason: "",
	})
	if err != nil {
		t.Fatal(err)
	}

	for ref, want := range map[string]string{"mid@stable": "old", "mid@1": "old", "mid": "new"} {
		name := "root-" + want + strconv.Itoa(len(ref))
		root := createOpenProfile(t, fx, name, "schemaVersion: 1\nimports: [\""+ref+"\"]\n")

		got, err := closureNames(t, fx, root, profile.At{Number: 0, Tag: ""})
		if err != nil || !slices.Equal(got, []string{"mid", want}) {
			t.Errorf("closure of %s = %v, %v, want mid and %s", ref, got, err, want)
		}
	}
}

func TestReadClosureRefuses(t *testing.T) {
	t.Parallel()

	fx := newOpenFixture(t)
	gone := createOpenProfile(t, fx, "gone", "schemaVersion: 1\n")
	root := createOpenProfile(t, fx, "root", "schemaVersion: 1\nimports: [gone]\n")
	latest := profile.At{Number: 0, Tag: ""}

	if _, err := closureNames(t, fx, root, profile.At{Number: 9, Tag: ""}); !errors.Is(err, profile.ErrNotFound) {
		t.Errorf("unknown revision = %v, want ErrNotFound", err)
	}

	if _, err := closureNames(t, fx, root, profile.At{Number: 0, Tag: "none"}); !errors.Is(err, profile.ErrNotFound) {
		t.Errorf("unknown tag = %v, want ErrNotFound", err)
	}

	// Someone removes the import and makes another profile with its name.
	fx.m.mu.Lock()
	delete(fx.m.profiles, gone.ID)
	fx.m.mu.Unlock()

	if _, err := closureNames(t, fx, root, latest); !errors.Is(err, profile.ErrReference) {
		t.Errorf("import that is gone = %v, want ErrReference", err)
	}

	createOpenProfile(t, fx, "gone", "schemaVersion: 1\n")

	if _, err := closureNames(t, fx, root, latest); !errors.Is(err, profile.ErrReference) {
		t.Errorf("import that was made again = %v, want ErrReference", err)
	}
}

// rewrite replaces the newest revision of the profile id in the store, with no
// check of a save.
func (fx openFixture) rewrite(t *testing.T, id profile.ID, doc string, reads ...profile.ID) {
	t.Helper()
	fx.m.mu.Lock()
	defer fx.m.mu.Unlock()

	p, ok := fx.m.profiles[id]
	if !ok || len(p.revisions) == 0 {
		t.Fatalf("no profile %s", id)
	}

	rev := &p.revisions[len(p.revisions)-1]
	rev.Document, rev.Reads = []byte(doc), reads
}

// TestReadClosureLimits makes a graph through the store that no save allows.
func TestReadClosureLimits(t *testing.T) {
	t.Parallel()

	fx := newOpenFixture(t)
	last := createOpenProfile(t, fx, "p-0", "schemaVersion: 1\n")

	var top profile.Profile

	for i := 1; i <= profile.MaxOpenDepth; i++ {
		top = createOpenProfile(t, fx, fmt.Sprintf("p-%d", i), fmt.Sprintf("schemaVersion: 1\nimports: [p-%d]\n", i-1))
	}

	latest := profile.At{Number: 0, Tag: ""}
	if got, err := closureNames(t, fx, top, latest); err != nil || len(got) != profile.MaxOpenDepth {
		t.Fatalf("closure at the depth limit = %d profiles, %v, want %d", len(got), err, profile.MaxOpenDepth)
	}

	extra := createOpenProfile(t, fx, "extra", "schemaVersion: 1\n")
	fx.rewrite(t, last.ID, "schemaVersion: 1\nimports: [extra]\n", extra.ID)

	if _, err := closureNames(t, fx, top, latest); !errors.Is(err, profile.ErrLimit) {
		t.Errorf("closure one level deeper = %v, want ErrLimit", err)
	}

	fx.rewrite(t, last.ID, fmt.Sprintf("schemaVersion: 1\nimports: [%s]\n", top.Name), top.ID)

	if _, err := closureNames(t, fx, last, latest); !errors.Is(err, profile.ErrImportCycle) {
		t.Errorf("closure of a cycle = %v, want ErrImportCycle", err)
	}
}
