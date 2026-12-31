package postgres_test

import (
	"os"
	"testing"

	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/session/sessiontest"
)

func TestProviderAuditRollback(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL suite", envURL)
	}

	s := openURLAt(t, emptySchemaURL(t, base), conformanceInstallTime())
	sessiontest.RunProviderAuditRollback(t, s, func() error {
		return breakFirstAdminAudit(t.Context(), postgres.Pool(s))
	})
}
