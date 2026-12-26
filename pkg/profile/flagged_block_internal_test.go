package profile

import (
	"errors"
	"strings"
	"testing"
)

// TestFlaggedMapWithAnImport reads a map in a login block with a flag, without the
// other checks of a save. An import that the open refuses counts as an import too.
func TestFlaggedMapWithAnImport(t *testing.T) {
	t.Parallel()

	for name, imports := range map[string]string{
		"an import":                 "[i]",
		"an import with no merge":   "[{ profile: i, merge: false }]",
		"an unread one with others": "[i, { profile: j, merge: false }]",
		"a merge that is no bool":   "[{ profile: i, merge: [1] }]",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := checkFlaggedMap(t, "imports: "+imports+"\n")
			if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "an import can add values") {
				t.Errorf("checkFlaggedInputs = %v, want ErrInvalid for the map", err)
			}
		})
	}
}

// TestFlaggedMapWithNoImport reads the same map in a document that lists no import.
func TestFlaggedMapWithNoImport(t *testing.T) {
	t.Parallel()

	for _, imports := range []string{"", "imports: []\n"} {
		if err := checkFlaggedMap(t, imports); err != nil {
			t.Errorf("checkFlaggedInputs with %q = %v, want no error", imports, err)
		}
	}
}

// checkFlaggedMap checks a document with imports and a login block with a flag that
// reads the map values.g.
func checkFlaggedMap(t *testing.T, imports string) error {
	t.Helper()

	doc, err := ParseDocument([]byte("schemaVersion: 1\n" + imports +
		"providers:\n  p: { use: login/x, allowUntrustedPreviews: true, with: { a: \"${ values.g }\" } }\n" +
		"values:\n  g: { a: 1 }\n"))
	if err != nil {
		t.Fatalf("ParseDocument: %v", err)
	}

	return doc.checkFlaggedInputs(func(string) ([][]string, error) { return [][]string{{"g"}}, nil })
}
