package profiletest_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// countingStore counts the profiles and the revisions that a save reads.
type countingStore struct {
	profile.Store

	reads *atomic.Int64
}

// Get implements profile.Store.
func (s countingStore) Get(ctx context.Context, ns namespace.Name, ref profile.Ref) (profile.Profile, error) {
	s.reads.Add(1)

	p, err := s.Store.Get(ctx, ns, ref)
	if err != nil {
		return profile.Profile{}, fmt.Errorf("counting store: %w", err)
	}

	return p, nil
}

// Revision implements profile.Store.
func (s countingStore) Revision(
	ctx context.Context, ns namespace.Name, id profile.ID, at profile.At,
) (profile.Revision, error) {
	s.reads.Add(1)

	r, err := s.Store.Revision(ctx, ns, id, at)
	if err != nil {
		return profile.Revision{}, fmt.Errorf("counting store: %w", err)
	}

	return r, nil
}

// numbered returns n names that start with prefix.
func numbered(prefix string, n int) []string {
	names := make([]string, 0, n)
	for i := range n {
		names = append(names, fmt.Sprintf("%s-%d", prefix, i))
	}

	return names
}

// readsDoc returns a document with an expression for each name of names that
// reads the profile with that name.
func readsDoc(names []string) string {
	var doc strings.Builder

	doc.WriteString("schemaVersion: 1\nvalues:\n  x: 1\n")

	for i, name := range names {
		fmt.Fprintf(&doc, "  r%d: '${ profiles[\"%s\"].values.x }'\n", i, name)
	}

	return doc.String()
}

// withSuffix returns each name of names, and each one again with suffix.
func withSuffix(names []string, suffix string) []string {
	out := slices.Clone(names)
	for _, name := range names {
		out = append(out, name+suffix)
	}

	return out
}

// saveLimitCase is one row of TestSaveLimitsTheRevisionsOfADocument.
type saveLimitCase struct {
	leaves int
	reads  []string
	// forms is the number of revision forms of each name that the save resolves.
	forms int
	want  error
}

// checkSaveLimit saves a document with the reads of tc over tc.leaves profiles.
func checkSaveLimit(t *testing.T, tc saveLimitCase) {
	t.Helper()

	fx := newOpenFixture(t)
	for _, leaf := range numbered("leaf", tc.leaves) {
		createOpenProfile(t, fx, leaf, importDoc())
	}

	createOpenProfile(t, fx, "root", importDoc())

	var reads atomic.Int64

	fx.svc = rebuildOpenService(t, fx, func(cfg *profile.Config) {
		cfg.Store = countingStore{Store: cfg.Store, reads: &reads}
	})

	_, err := saveAs(t, fx, "admin", "root", readsDoc(tc.reads))
	if !errors.Is(err, tc.want) {
		t.Fatalf("save error = %v, want %v", err, tc.want)
	}

	// Two reads for each form of a name, and the ones of the saved profile
	// itself.
	if got := reads.Load(); got > int64(2*tc.forms*profile.MaxOpenRevisions+8) {
		t.Errorf("the save read the store %d times, want at most two reads for each form of a name", got)
	}

	if tc.want == nil {
		return
	}

	if !strings.Contains(err.Error(), "at most 64 revisions") {
		t.Errorf("save error = %q, want it to name the limit", err)
	}

	if e := lastEntry(t, fx); e.Outcome != audit.OutcomeFailure {
		t.Errorf("audit entry with outcome %s, want failure", e.Outcome)
	}
}

// TestSaveLimitsTheRevisionsOfADocument saves documents that name many profiles.
// The save must stop at MaxOpenRevisions revisions, before it reads the next one,
// and must count each revision once.
func TestSaveLimitsTheRevisionsOfADocument(t *testing.T) {
	t.Parallel()

	const others = profile.MaxOpenRevisions - 1

	for name, tc := range map[string]saveLimitCase{
		"at the limit":            {others, numbered("leaf", others), 1, nil},
		"above the limit":         {others + 1, numbered("leaf", others+1), 1, profile.ErrLimit},
		"thousands of names":      {others, append(numbered("leaf", others), numbered("no", 4000)...), 1, profile.ErrLimit},
		"a tag and no tag":        {others, withSuffix(numbered("leaf", others), "@latest"), 1, nil},
		"a number and no number":  {others, withSuffix(numbered("leaf", others), "@1"), 2, nil},
		"a number and then a tag": {others, append(withSuffix(numbered("leaf", others), "@1"), "leaf-0@latest"), 2, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			checkSaveLimit(t, tc)
		})
	}
}

// TestSaveCountsTwoRevisionsOfOneProfile names two revisions of each profile. Each
// one is a revision of its own.
func TestSaveCountsTwoRevisionsOfOneProfile(t *testing.T) {
	t.Parallel()

	const leaves = profile.MaxOpenRevisions / 2

	fx := newOpenFixture(t)

	for _, leaf := range numbered("leaf", leaves) {
		createOpenProfile(t, fx, leaf, importDoc())

		if _, err := saveAs(t, fx, "admin", leaf, importDoc()+"  y: 1\n"); err != nil {
			t.Fatalf("save %q: %v", leaf, err)
		}
	}

	createOpenProfile(t, fx, "root", importDoc())

	reads := withSuffix(numbered("leaf", leaves), "@1")
	if _, err := saveAs(t, fx, "admin", "root", readsDoc(reads)); !errors.Is(err, profile.ErrLimit) {
		t.Errorf("save with %d revisions: %v, want ErrLimit", len(reads), err)
	}

	if _, err := saveAs(t, fx, "admin", "root", readsDoc(reads[1:])); err != nil {
		t.Errorf("save with %d revisions: %v, want success", len(reads)-1, err)
	}
}

// TestSaveDoesNotDependOnTheReadsOfOthers grows a profile that another one reads at
// an older revision. The owner of the grown profile must not block a save of the
// first one, and the save must read each profile once.
func TestSaveDoesNotDependOnTheReadsOfOthers(t *testing.T) {
	t.Parallel()

	const leaves = profile.MaxOpenRevisions - 1

	fx := newOpenFixture(t)

	for _, leaf := range numbered("leaf", leaves) {
		createOpenProfile(t, fx, leaf, importDoc())
	}

	createOpenProfile(t, fx, "grown", importDoc())
	createOpenProfile(t, fx, "middle", importDoc("grown@1"))
	createOpenProfile(t, fx, "other", readsDoc(append(numbered("leaf", leaves-1), "grown@1")))
	createOpenProfile(t, fx, "root", importDoc("middle"))

	if _, err := saveAs(t, fx, "admin", "grown", readsDoc(numbered("leaf", leaves))); err != nil {
		t.Fatalf("grow the profile: %v", err)
	}

	var reads atomic.Int64

	fx.svc = rebuildOpenService(t, fx, func(cfg *profile.Config) {
		cfg.Store = countingStore{Store: cfg.Store, reads: &reads}
	})

	if _, err := saveAs(t, fx, "admin", "root", importDoc("middle", "other")); err != nil {
		t.Errorf("save error = %v, want success", err)
	}

	if got := reads.Load(); got > 2*(leaves+4)+4 {
		t.Errorf("the save read the store %d times for %d profiles, want two reads for each", got, leaves+4)
	}
}

// TestSaveChecksEachRevisionOfAProfile names two revisions of one profile, of which
// only the second one is refused. The order must not matter.
func TestSaveChecksEachRevisionOfAProfile(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		second string
		want   error
	}{
		"cycle": {importDoc("root"), profile.ErrImportCycle},
		"depth": {importDoc("deep-1"), profile.ErrLimit},
	} {
		for _, imports := range [][]string{{"leaf@1", "leaf"}, {"leaf", "leaf@1"}, {"leaf@1", "leaf@2"}} {
			t.Run(name+" "+strings.Join(imports, " "), func(t *testing.T) {
				t.Parallel()

				fx := newOpenFixture(t)
				createOpenProfile(t, fx, "root", importDoc())
				chain(t, fx, deepChain(profile.MaxOpenDepth)...)
				createOpenProfile(t, fx, "leaf", importDoc())

				if _, err := saveAs(t, fx, "admin", "leaf", tc.second); err != nil {
					t.Fatalf("save the second revision: %v", err)
				}

				if _, err := saveAs(t, fx, "admin", "root", importDoc(imports...)); !errors.Is(err, tc.want) {
					t.Errorf("save error = %v, want %v", err, tc.want)
				}
			})
		}
	}
}

// TestSaveFindsACycleBehindAnOlderRevision reads an older revision of leaf, whose
// reads lead to the newest one, and that one reads the saved profile. The path
// holds the same name twice, and the save must still follow it.
func TestSaveFindsACycleBehindAnOlderRevision(t *testing.T) {
	t.Parallel()

	for _, imports := range [][]string{{"leaf@1"}, {"leaf@1", "middle"}, {"middle", "leaf@1"}, {"middle"}} {
		t.Run(strings.Join(imports, " "), func(t *testing.T) {
			t.Parallel()

			fx := newOpenFixture(t)
			createOpenProfile(t, fx, "root", importDoc())
			createOpenProfile(t, fx, "middle", importDoc())
			createOpenProfile(t, fx, "leaf", importDoc("middle"))

			if _, err := saveAs(t, fx, "admin", "leaf", importDoc("root")); err != nil {
				t.Fatalf("save the second revision of leaf: %v", err)
			}

			if _, err := saveAs(t, fx, "admin", "middle", importDoc("leaf")); err != nil {
				t.Fatalf("save middle: %v", err)
			}

			_, err := saveAs(t, fx, "admin", "root", importDoc(imports...))
			if !errors.Is(err, profile.ErrImportCycle) {
				t.Errorf("save error = %v, want ErrImportCycle", err)
			}
		})
	}
}

// TestSaveStopsAtAStoredCycleOfOthers saves a profile that reads two profiles whose
// newest revisions read each other. Only a stored revision can hold such a cycle,
// and the saved profile is not on it, so the save must not follow it for ever, or
// answer with the limit of the depth.
func TestSaveStopsAtAStoredCycleOfOthers(t *testing.T) {
	t.Parallel()

	fx := newOpenFixture(t)
	createOpenProfile(t, fx, "one", importDoc())
	createOpenProfile(t, fx, "two", importDoc("one"))
	storeOpenRevision(t, fx, "one", importDoc("two"), "two")
	createOpenProfile(t, fx, "root", importDoc())

	if _, err := saveAs(t, fx, "admin", "root", importDoc("one")); err != nil {
		t.Errorf("save error = %v, want success: the open refuses the cycle", err)
	}
}

// TestSaveFollowsSharedImportsOnce saves a profile above layers of profiles, where
// each profile reads each one of the next layer. There are more than 4 to the
// power of 14 paths, so the test does not end when the save follows each path.
func TestSaveFollowsSharedImportsOnce(t *testing.T) {
	t.Parallel()

	const (
		layers = profile.MaxOpenDepth - 1
		width  = 4
	)

	fx := newOpenFixture(t)

	var below []string

	for layer := range layers {
		names := numbered(fmt.Sprintf("layer-%d", layer), width)
		for _, name := range names {
			createOpenProfile(t, fx, name, importDoc())
			storeOpenRevision(t, fx, name, importDoc(below...), below...)
		}

		below = names
	}

	createOpenProfile(t, fx, "root", importDoc())

	if _, err := saveAs(t, fx, "admin", "root", importDoc(below...)); err != nil {
		t.Errorf("save error = %v, want success", err)
	}
}
