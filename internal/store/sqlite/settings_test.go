package sqlite_test

import (
	"path/filepath"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/setting/settingtest"
)

// TestSettingStoreConformance runs the conformance suite of the settings port.
func TestSettingStoreConformance(t *testing.T) {
	t.Parallel()

	settingtest.Run(t, func(t *testing.T) settingtest.Harness {
		t.Helper()

		path := filepath.Join(t.TempDir(), "dustpan.db")

		copyTemplate(t, path)

		s := openPath(t, path)

		// The install writes its entries to the server scope at open, so the
		// harness reads the entries that a case appends above them.
		base := len(allAuditEntries(t, s, audit.ServerScope))

		return settingtest.Harness{
			Store: s.SettingStore(),
			Namespace: func(t *testing.T, name string) namespace.Fence {
				t.Helper()

				return ensureNamespace(t, s, namespace.Name(name))
			},
			Audit: func(t *testing.T, scope namespace.Name) []audit.Entry {
				t.Helper()

				entries := allAuditEntries(t, s, scope)
				if scope == audit.ServerScope {
					entries = entries[base:]
				}

				return entries
			},
		}
	})
}
