package source_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/source"
)

func TestFilterProtects(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		branches []string
		ref      string
		want     bool
	}{
		{"listed name matches exactly", []string{"main"}, "main", true},
		{"a prefix does not match", []string{"main"}, "main/extra", false},
		{"an empty ref is not protected", []string{"main"}, "", false},
		{"a ref with a newline is not protected", []string{"main"}, "main\nevil", false},
		{"a case change does not match", []string{"Main"}, "main", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := source.Filter{
				Submodules:        nil,
				LargeFiles:        nil,
				FailOnDenied:      false,
				ProtectedBranches: tc.branches,
			}
			if err := f.Validate(); err != nil {
				t.Fatalf("Validate: %v", err)
			}

			if got := f.Protects(tc.ref); got != tc.want {
				t.Errorf("Protects(%q) = %v, want %v", tc.ref, got, tc.want)
			}
		})
	}
}
