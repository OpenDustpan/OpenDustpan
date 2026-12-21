package postgres_test

import (
	"context"
	"testing"

	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/internal/store/storetest"
)

func TestObjectContextBatch(t *testing.T) {
	t.Parallel()
	var statements []string
	s, err := postgres.Open(t.Context(), isolatedURL(t, baseURL(t)), postgres.WithQueryTracer(pageTrace{}))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(s.Close)
	ctx := context.WithValue(t.Context(), pageStatements{}, &statements)
	storetest.CheckContextBatch(ctx, t, contextHarness(s), &statements)
}
