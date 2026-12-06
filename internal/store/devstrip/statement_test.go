package devstrip_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/store/devstrip"
	"opendustpan.org/opendustpan/internal/store/devstrip/devstriptest"
)

// TestStatementsNameOnlyFixedTables runs the check of the statements of the
// strip with a plain dialect. The adapters run it with their own dialect.
func TestStatementsNameOnlyFixedTables(t *testing.T) {
	t.Parallel()

	devstriptest.CheckStatements(t, devstrip.Dialect{
		Lower: func(expr string) string { return "lower(" + expr + ")" },
		Left4: func(expr string) string { return "substr(" + expr + ", 1, 4)" },
	})
}
