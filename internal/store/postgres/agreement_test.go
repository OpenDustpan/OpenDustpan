package postgres_test

import (
	"os"
	"testing"

	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/idempotency/idempotencytest"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

func TestAgreementConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	storetest.RunAgreement(t, func(t *testing.T) storetest.AgreementStore {
		t.Helper()

		return open(t, base)
	}, func(t *testing.T, s storetest.AgreementStore) idempotency.Store {
		t.Helper()

		st, ok := s.(*postgres.Store)
		if !ok {
			t.Fatalf("the store is a %T", s)
		}

		return st.Idempotency(idempotencytest.TestWrapper(t, 1))
	})
}
