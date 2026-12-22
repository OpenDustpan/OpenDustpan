package profile_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/profile"
)

// errLookup is the error of a lookup of a live profile that fails.
var errLookup = errors.New("lookup failed")

// TestCheckRestoreReads is the table of hostile cases of the check of the
// reads of a profile before a restore, on the domain layer alone.
func TestCheckRestoreReads(t *testing.T) {
	t.Parallel()

	const shared, net, other = profile.ID("prf-shared"), profile.ID("prf-net"), profile.ID("prf-other")

	live := map[profile.Name]profile.ID{"shared": shared, "net": net}

	tests := []struct {
		name   string
		doc    string
		reads  []profile.ID
		lookup error
		want   error
	}{
		{name: "no read", doc: "schemaVersion: 1\nvalues:\n  x: 1\n", reads: nil, lookup: nil, want: nil},
		{
			name: "imports with a revision and a tag", doc: "schemaVersion: 1\nimports: [shared@stable, net@2]\n",
			reads: []profile.ID{net, shared}, lookup: nil, want: nil,
		},
		{
			name: "the same profile read twice", reads: []profile.ID{shared}, lookup: nil, want: nil,
			doc: "schemaVersion: 1\nimports: [shared]\nvalues:\n  x: '${ profiles[\"shared\"].values.x }'\n",
		},
		{
			name: "an import of a purged profile", doc: "schemaVersion: 1\nimports: [gone]\n",
			reads: nil, lookup: nil, want: profile.ErrConflict,
		},
		{
			name: "a value read of a purged profile", reads: nil, lookup: nil, want: profile.ErrConflict,
			doc: "schemaVersion: 1\nvalues:\n  x: '${ profiles[\"gone\"].values.x }'\n",
		},
		{
			name: "a name that another profile took", doc: "schemaVersion: 1\nimports: [shared]\n",
			reads: []profile.ID{other}, lookup: nil, want: profile.ErrConflict,
		},
		{
			name: "a stored read is missing", doc: "schemaVersion: 1\nimports: [shared, net]\n",
			reads: []profile.ID{shared}, lookup: nil, want: profile.ErrConflict,
		},
		{
			name:   "a document that does not parse",
			doc:    "schemaVersion: [\n",
			reads:  nil,
			lookup: nil,
			want:   profile.ErrInvalid,
		},
		{
			name: "the lookup fails", doc: "schemaVersion: 1\nimports: [shared]\n",
			reads: []profile.ID{shared}, lookup: errLookup, want: errLookup,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := profile.CheckRestoreReads([]byte(tc.doc), tc.reads, func(name profile.Name) (profile.ID, error) {
				if tc.lookup != nil {
					return "", tc.lookup
				}

				id, ok := live[name]
				if !ok {
					return "", profile.ErrNotFound
				}

				return id, nil
			})

			if tc.want == nil && err != nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Errorf("CheckRestoreReads = %v, want %v", err, tc.want)
			}
		})
	}
}
