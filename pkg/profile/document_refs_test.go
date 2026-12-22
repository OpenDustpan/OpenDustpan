package profile_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/profile"
)

// TestReferencesRefused is the hostile table of the document layer: a read
// of another profile must name it with a literal, so the save can find each
// cycle from the text. Each case fails ParseDocument with ErrInvalid.
func TestReferencesRefused(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		doc  string
	}{
		{"a computed name", "values:\n  x: '${ profiles[values.name].values.x }'\n"},
		{"a dot read", "values:\n  x: '${ profiles.shared.values.x }'\n"},
		{"a name with no index", "values:\n  x: '${ profiles }'\n"},
		{"a joined name", "values:\n  x: '${ profiles[\"a\" + \"b\"].values.x }'\n"},
		{"an empty name", "values:\n  x: '${ profiles[\"\"].values.x }'\n"},
		{"an empty imports read", "values:\n  x: '${ imports[\"\"].values.x }'\n"},
		{"a computed imports read", "values:\n  x: '${ imports[values.n].values.x }'\n"},
		{"a name that is not a profile name", "values:\n  x: '${ profiles[\"Upper\"].values.x }'\n"},
		{"a tag with an upper case letter", "values:\n  x: '${ profiles[\"a@Stable\"].values.x }'\n"},
		{"revision 0", "imports: [a@0]\n"},
		{"a revision number with a zero first", "imports: [a@01]\n"},
		{"a tag that starts with a digit and holds a letter", "imports: [a@1x]\n"},
		{"a tag of 64 characters", "imports: [a@" + longTag(64) + "]\n"},
		{"an empty tag", "imports: [a@]\n"},
		{"a revision twice", "imports:\n  - profile: a@stable\n    at: stable\n"},
		{"a map at", "imports:\n  - profile: a\n    at: {x: 1}\n"},
		{"a computed name in a check", "checks:\n  - rule: profiles[values.n].values.x == 1\n"},
		{"a computed name in a provider block", "providers:\n  db:\n    use: x\n    with:\n" +
			"      url: '${ profiles[values.n].values.url }'\n"},
		{"a computed name in exports", "exports:\n  environmentVariables:\n" +
			"    X: '${ profiles[values.n].values.x }'\n"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := profile.ParseDocument([]byte("schemaVersion: 1\n" + tc.doc))
			if !errors.Is(err, profile.ErrInvalid) {
				t.Errorf("ParseDocument error = %v, want ErrInvalid", err)
			}
		})
	}
}

func longTag(n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = 'a'
	}

	return string(b)
}

// TestCheckReads is the hostile table of the check that a store runs on the
// reads of a revision, as a defense-in-depth layer under the service.
func TestCheckReads(t *testing.T) {
	t.Parallel()

	self, a, b := profile.ID("prf-self"), profile.ID("prf-aaa"), profile.ID("prf-bbb")

	tests := []struct {
		name  string
		reads []profile.ID
		ok    bool
	}{
		{"none", nil, true},
		{"two in order", []profile.ID{a, b}, true},
		{"out of order", []profile.ID{b, a}, false},
		{"twice", []profile.ID{a, a}, false},
		{"itself", []profile.ID{self}, false},
		{"not an ID", []profile.ID{"aws-prod"}, false},
		{"empty", []profile.ID{""}, false},
		{"an ID with an upper case letter", []profile.ID{"prf-ABC"}, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := profile.CheckReads(self, tc.reads)
			if tc.ok != (err == nil) || err != nil && !errors.Is(err, profile.ErrInvalid) {
				t.Errorf("CheckReads(%v) = %v, want ok %v", tc.reads, err, tc.ok)
			}
		})
	}
}
