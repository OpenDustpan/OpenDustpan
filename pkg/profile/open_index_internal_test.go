package profile

import (
	"errors"
	"testing"
)

// sequence is a generator of numbers that is the same in each run.
type sequence uint64

// next returns a number from 0 to n-1.
func (s *sequence) next(n uint64) uint64 {
	*s += 0x9e3779b97f4a7c15
	x := uint64(*s)
	x = (x ^ x>>30) * 0xbf58476d1ce4e5b9
	x = (x ^ x>>27) * 0x94d049bb133111eb

	return (x ^ x>>31) % n
}

// randomTree returns a tree with random leaves, of which none is under another one.
// Some are nulls, some are secret, some are final and some have a record.
func randomTree(t *testing.T, seq *sequence, p Profile, paths *pathBudget) *profileTree {
	t.Helper()

	tree := newProfileTree(paths)

	for range 24 {
		segments := seq.randomSegments()
		at, above := tree.find(segments)
		if len(above) > 0 || (at != nil && len(at.appendLeaves(nil)) > 0) {
			continue
		}

		leaf := mergeLeaf{
			key: joinPaths(segments), segments: segments, value: seq.next(9), secret: seq.next(3) == 0,
			never: false, computed: false, optional: false, fromRev: 0,
			reach: everyJob(), final: seq.next(60) == 0, from: p.ID, fromName: p.Name,
		}
		if seq.next(5) == 0 {
			leaf.value = nil
		}

		if _, err := tree.set(&leaf); err != nil {
			t.Fatalf("set %q: %v", leaf.key, err)
		}

		if seq.next(4) == 0 {
			if err := tree.record(segments, leaf.marks()); err != nil {
				t.Fatalf("record %q: %v", leaf.key, err)
			}
		}
	}

	return tree
}

func TestAMergeKeepsNoRemovedLeaf(t *testing.T) {
	t.Parallel()

	for seed := range uint64(300) {
		seq := sequence(seed)
		paths := &pathBudget{left: MaxOpenPaths, text: MaxOpenPathBytes}
		merged := newProfileTree(paths)

		for _, name := range []Name{"one", "two", "three", "four"} {
			var p Profile
			p.ID, p.Name = ID(name), name
			src := randomTree(t, &seq, p, paths)
			err := merged.merge(t.Context(), src, p)
			if err != nil && !errors.Is(err, ErrFinal) {
				t.Fatalf("seed %d, profile %q: merge: %v", seed, name, err)
			}

			checkMergedPaths(t, merged, seed, name)

			if err != nil {
				break
			}
		}
	}
}

func checkMergedPaths(t *testing.T, merged *profileTree, seed uint64, name Name) {
	t.Helper()
	for _, node := range merged.root.appendLeaves(nil) {
		leaf := node.leaf
		at, above := merged.find(leaf.segments)
		if at != node {
			t.Fatalf("seed %d, profile %q: leaf %q is stored at the wrong path", seed, name, leaf.key)
		}

		// A null under a leaf may remain to remove a value when
		// another profile imports this tree.
		if leaf.value != nil && len(above) > 0 {
			t.Fatalf("seed %d, profile %q: leaf %q survives under %q", seed, name, leaf.key, above[0].key)
		}
	}

}

func (seq *sequence) randomSegments() []string {
	// Characters before and after the dot, and a literal dot inside one segment.
	names := []string{"a", "a!", "a/", "ab", "a.b", "b"}
	segments := make([]string, 0, 4)
	for range 1 + seq.next(4) {
		segments = append(segments, names[seq.next(uint64(len(names)))])
	}

	return segments
}
