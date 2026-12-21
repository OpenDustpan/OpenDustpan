package gate

import (
	"errors"
	"testing"
)

// The store refuses the second path set of this test. The evaluation must
// refuse it too, for example in a restored row.
func TestPathSetsOfRefusesTwoSetsWithOneID(t *testing.T) {
	t.Parallel()

	scopes := []Scope{InstallationScope(), NamespaceScope("acme")}
	sets := []PathSet{
		{Scope: scopes[0], ID: "network", Version: 1, Globs: []string{"a/**"}},
		{Scope: scopes[1], ID: "network", Version: 1, Globs: []string{"b/**"}},
	}

	if _, err := pathSetsOf(sets, scopes); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("pathSetsOf() = %v, want ErrUnavailable", err)
	}

	got, err := pathSetsOf(sets, scopes[:1])
	if err != nil || len(got) != 1 || got[0].Scope != scopes[0] {
		t.Fatalf("pathSetsOf() = %+v, %v, want the set of the installation only", got, err)
	}
}
