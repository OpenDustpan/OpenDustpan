package keptaccess

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
)

// TestAColumnWithNoKindRefuses proves that a column of the list with no known
// kind stops the check, and that no known kind does.
func TestAColumnWithNoKindRefuses(t *testing.T) {
	t.Parallel()

	refs := keptRefs{names: map[string]bool{}, ids: map[string]bool{}, grants: nil}

	for _, kind := range []Ref{0, PreviewTarget + 1} {
		column := Column{Table: "grants", Name: "new", Ref: kind, Why: ""}
		if _, _, err := refs.namespacesOf(column); !errors.Is(err, backup.ErrExportRead) {
			t.Errorf("kind %d = %v, want ErrExportRead", kind, err)
		}
	}

	for _, column := range Columns() {
		if _, _, err := refs.namespacesOf(column); err != nil {
			t.Errorf("%s.%s = %v, want nil", column.Table, column.Name, err)
		}
	}
}
