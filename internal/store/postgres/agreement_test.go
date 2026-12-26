package postgres_test

import (
	"os"
	"testing"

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
	})
}
