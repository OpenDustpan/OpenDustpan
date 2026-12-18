package postgres_test

import (
	"errors"
	"os"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/setting/settingtest"
)

// TestSettingStoreConformance runs the conformance suite of the settings port
// against PostgreSQL.
func TestSettingStoreConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	settingtest.Run(t, func(t *testing.T) settingtest.Harness {
		t.Helper()

		s := openURL(t, isolatedURL(t, base))

		// The install writes its entries to the server scope at open, so the
		// harness reads the entries that a case appends above them.
		installBase := len(allAuditEntries(t, s, audit.ServerScope))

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
					entries = entries[installBase:]
				}

				return entries
			},
		}
	})
}

func TestInheritedRevisionDuringMaintenance(t *testing.T) {
	t.Parallel()
	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL maintenance test", envURL)
	}
	s := open(t, base)
	ctx := t.Context()
	if err := s.SetState(ctx, maintenance.StateMaintenance); err != nil {
		t.Fatal(err)
	}
	settings := s.SettingStore()
	if err := settings.SyncInherited(ctx, "unlocked"); err != nil {
		t.Fatalf("record the initial state: %v", err)
	}
	if _, _, err := settings.Sync(ctx, "changed"); !errors.Is(err, maintenance.ErrInMaintenance) {
		t.Fatalf("sync the installation settings = %v, want maintenance.ErrInMaintenance", err)
	}
}
