package profile

import (
	"slices"
	"testing"
)

// TestReferences lists the reads that a document holds.
func TestReferences(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		doc  string
		want []reference
	}{
		{"none", "values:\n  x: 1\n", nil},
		{"imports", "imports: [shared/tags, aws/prod@stable, net@12]\n", []reference{
			{Name: "shared/tags", At: "", Kind: readImport},
			{Name: "aws/prod", At: "stable", Kind: readImport},
			{Name: "net", At: "12", Kind: readImport},
		}},
		{"an import map", "imports:\n  - profile: network/prod\n    at: stable\n    merge: false\n", []reference{
			{Name: "network/prod", At: "stable", Kind: readImport},
		}},
		{
			"profiles reads",
			"values:\n  a: '${ profiles[\"x/y@2\"].values.k }'\n  b: \"${ profiles['z'].values.k }\"\n",
			[]reference{
				{Name: "x/y", At: "2", Kind: readProfiles},
				{Name: "z", At: "", Kind: readProfiles},
			},
		},
		{
			"the same read twice",
			"values:\n  a: '${ profiles[\"z\"].values.k }'\n  b: '${ profiles[\"z\"].values.j }'\n",
			[]reference{{Name: "z", At: "", Kind: readProfiles}},
		},
		{
			"a check rule", "checks:\n  - rule: profiles[\"z\"].values.k == 1\n",
			[]reference{{Name: "z", At: "", Kind: readProfiles}},
		},
		{
			"an imports read adds no read", "imports: [z]\nvalues:\n  a: '${ imports[\"z\"].values.k }'\n",
			[]reference{{Name: "z", At: "", Kind: readImport}},
		},
		{"words that are not reads", "description: profiles and imports\nvalues:\n" +
			"  profiles: '${ values.profiles }'\n  b: '${ values[\"profiles\"] }'\n  c: plain profiles text\n" +
			"  d: '${ values.imports.x }'\n", nil},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			d, err := ParseDocument([]byte("schemaVersion: 1\n" + tc.doc))
			if err != nil {
				t.Fatalf("ParseDocument: %v", err)
			}

			got, err := d.references()
			if err != nil || !slices.Equal(got, tc.want) {
				t.Errorf("references = %+v, %v, want %+v", got, err, tc.want)
			}
		})
	}
}
