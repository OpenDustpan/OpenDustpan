package sqlite

import (
	"testing"

	"opendustpan.org/opendustpan/internal/store/devstrip/devstriptest"
)

// TestDevStripStatementsUseFixedTables runs the check of the statements of the
// strip with the dialect of this adapter, so that its SQL fragments are checked.
func TestDevStripStatementsUseFixedTables(t *testing.T) {
	t.Parallel()

	devstriptest.CheckStatements(t, sqliteDevDialect)
}
