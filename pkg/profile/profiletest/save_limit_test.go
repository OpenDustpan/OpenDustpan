package profiletest_test

import (
	"context"
	"errors"
	"fmt"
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

// TestSaveLimitsTheRevisionsThatItReads saves documents that name many
// profiles, directly and through other profiles. The save must stop at
// MaxOpenRevisions revisions, and must read each revision once.
func TestSaveLimitsTheRevisionsThatItReads(t *testing.T) {
	t.Parallel()

	const others = profile.MaxOpenRevisions - 1

	for name, tc := range map[string]struct {
		// leaves import nothing, and each of middle imports all of shared.
		leaves, middle, shared int
		doc                    string
		want                   error
	}{
		"reads at the limit": {others, 0, 0, readsDoc(numbered("leaf", others)), nil},
		"reads above the limit": {
			others + 1, 0, 0, readsDoc(numbered("leaf", others+1)), profile.ErrLimit,
		},
		"thousands of names": {
			others, 0, 0, readsDoc(append(numbered("leaf", others), numbered("no", 4000)...)), profile.ErrLimit,
		},
		"one profile in two forms": {
			others, 0, 0, readsDoc(append(numbered("leaf", others), "leaf-0@latest")), nil,
		},
		"shared imports at the limit": {0, 32, 31, importDoc(numbered("middle", 32)...), nil},
		"imports of imports above the limit": {
			0, 32, 32, importDoc(numbered("middle", 32)...), profile.ErrLimit,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fx := newOpenFixture(t)
			for _, leaf := range append(numbered("leaf", tc.leaves), numbered("shared", tc.shared)...) {
				createOpenProfile(t, fx, leaf, importDoc())
			}

			for _, middle := range numbered("middle", tc.middle) {
				createOpenProfile(t, fx, middle, importDoc(numbered("shared", tc.shared)...))
			}

			createOpenProfile(t, fx, "root", importDoc())

			var reads atomic.Int64

			fx.svc = rebuildOpenService(t, fx, func(cfg *profile.Config) {
				cfg.Store = countingStore{Store: cfg.Store, reads: &reads}
			})

			_, err := saveAs(t, fx, "admin", "root", tc.doc)
			if !errors.Is(err, tc.want) {
				t.Fatalf("save error = %v, want %v", err, tc.want)
			}

			// The save itself reads the profile, and its newest revision for the
			// comparison.
			if got := reads.Load(); got > 2*profile.MaxOpenRevisions+4 {
				t.Errorf("the save read the store %d times, want two reads for each revision", got)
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
		})
	}
}
