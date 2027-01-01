package profile

import (
	"errors"
	"testing"
)

// TestTreeRefusesAMissingNode proves that a merge fails when a node is missing in the
// source or below the target. A skip could hide a final value.
func TestTreeRefusesAMissingNode(t *testing.T) {
	t.Parallel()

	damaged := func() *jobNode {
		n := newJobNode()
		n.kids["a"] = nil

		return n
	}

	if err := newJobNode().merge(nil, nil, "app"); !errors.Is(err, ErrInvalid) {
		t.Errorf("merge of no tree = %v, want ErrInvalid", err)
	}

	if err := newJobNode().merge(damaged(), nil, "app"); !errors.Is(err, ErrInvalid) {
		t.Errorf("merge of a tree with a missing node = %v, want ErrInvalid", err)
	}

	if err := damaged().put(nil, exportLeaf("x")); !errors.Is(err, ErrInvalid) {
		t.Errorf("replace of a tree with a missing node = %v, want ErrInvalid", err)
	}
}

// TestEmptyNode proves that a missing node and a node with no value are empty.
func TestEmptyNode(t *testing.T) {
	t.Parallel()

	var missing *jobNode

	full := newJobNode()
	full.leaf = exportLeaf("x")

	if !missing.empty() || !newJobNode().empty() || full.empty() {
		t.Errorf(
			"empty = %t, %t, %t, want only the last one to be false",
			missing.empty(),
			newJobNode().empty(),
			full.empty(),
		)
	}
}
