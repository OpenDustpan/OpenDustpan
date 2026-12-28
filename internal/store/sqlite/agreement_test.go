package sqlite_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/idempotency/idempotencytest"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

func TestAgreementConformance(t *testing.T) {
	t.Parallel()

	storetest.RunAgreement(t, func(t *testing.T) storetest.AgreementStore {
		t.Helper()

		return open(t)
	}, func(t *testing.T, s storetest.AgreementStore) idempotency.Store {
		t.Helper()

		st, ok := s.(*sqlite.Store)
		if !ok {
			t.Fatalf("the store is a %T", s)
		}

		return st.Idempotency(idempotencytest.TestWrapper(t, 1))
	})
}
