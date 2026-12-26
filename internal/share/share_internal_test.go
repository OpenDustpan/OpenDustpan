package share

import "testing"

// TestNoOwnerStays proves that an owner with no hold uses no memory.
func TestNoOwnerStays(t *testing.T) {
	t.Parallel()

	g := New(10, 5)

	h, err := g.Take(Person("a"), 1)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := g.Take(Person("b"), 11); err == nil {
		t.Fatal("Take above the total succeeds")
	}

	h.Release()

	if len(g.owners) != 0 {
		t.Errorf("the gate keeps %d owners with no hold", len(g.owners))
	}
}
