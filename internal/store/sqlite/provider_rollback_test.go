package sqlite_test

import (
	"path/filepath"
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/session/sessiontest"
)

func TestProviderAuditRollback(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "dustpan.db")
	copyTemplateFrom(t, templateAt(t, conformanceInstallTime()), path)
	s := openPath(t, path)
	sessiontest.RunProviderAuditRollback(t, s, func() error {
		return breakFirstAdminAudit(t.Context(), sqlite.DB(s))
	})
}
