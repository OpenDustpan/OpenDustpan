package sqlite_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/internal/store/storetest"
)

func TestObjectContextBatch(t *testing.T) {
	t.Parallel()
	var statements []string
	s := open(t)
	sqlite.TraceStatements(t, s, &statements)
	storetest.CheckContextBatch(t.Context(), t, contextHarness(s), &statements)
}
