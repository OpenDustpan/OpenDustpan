package sqlite_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/store/storetest"
)

func TestAgreementConformance(t *testing.T) {
	t.Parallel()

	storetest.RunAgreement(t, func(t *testing.T) storetest.AgreementStore {
		t.Helper()

		return open(t)
	})
}
