package dustpan

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/metrics"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/trigger"
)

// bareNamespaceStore is a namespace store with no optional port: no check of
// the binary minimum and no restore rows.
type bareNamespaceStore struct {
	namespace.Store
}

// restoreRowsStore is a namespace store that keeps restore rows and has no
// other optional port.
type restoreRowsStore struct {
	namespace.Store
	backup.RestoreOperations
}

// auditOnlyStore is a namespace store that keeps audit entries and has no
// check of the binary minimum, so only the check of the minimum refuses it.
type auditOnlyStore struct {
	namespace.Store
	noAudit
	audit.ServerStore
}

// bareInventoryReader is an inventory reader that counts no blob purge
// records.
type bareInventoryReader struct {
	inventory.Reader
}

// TestStartRefusesAStoreWithoutAPort proves that each start step refuses a
// store that lacks a port that the step needs, with ErrMissingOption, and
// that no step skips its check silently. Each row sends the hostile value
// directly to one step.
func TestStartRefusesAStoreWithoutAPort(t *testing.T) {
	t.Parallel()

	tests := []struct {
		run  func(t *testing.T) error
		name string
	}{
		{
			name: "start without the check of the binary minimum",
			run: func(*testing.T) error {
				cfg := defaultSettings()
				cfg.namespaceStore = auditOnlyStore{Store: nil, noAudit: noAudit{Store: nil}, ServerStore: nil}

				return checkOptionalStores(cfg)
			},
		},
		{
			name: "restore start check without the check of the binary minimum",
			run: func(*testing.T) error {
				_, err := restoreMinimumAdmit(bareNamespaceStore{Store: nil})

				return err
			},
		},
		{
			name: "store check without the maintenance service",
			run: func(*testing.T) error {
				cfg := defaultSettings()
				cfg.namespaceStore = restoreRowsStore{Store: nil, RestoreOperations: nil}

				_, err := storeCheckAdmit(cfg, nil)

				return err
			},
		},
		{
			name: "store check without restore rows",
			run: func(*testing.T) error {
				cfg := defaultSettings()
				cfg.namespaceStore = bareNamespaceStore{Store: nil}

				_, err := storeCheckAdmit(cfg, &maintenance.Service{})

				return err
			},
		},
		{
			name: "blob purge gauges without a count of the purge records",
			run: func(*testing.T) error {
				cfg := defaultSettings()
				cfg.inventoryReader = bareInventoryReader{Reader: nil}

				return registerBlobPurgeMetrics(metrics.NewRegistry(), cfg)
			},
		},
		{
			name: "triggers without a reader of the classifications",
			run: func(*testing.T) error {
				cfg := defaultSettings()
				cfg.namespaceStore = unclassedStore{Store: nil, RecordStore: nil, noAudit: noAudit{Store: nil}}
				cfg.triggerStore = noTriggers{Store: nil}
				cfg.triggerLimits = struct{ trigger.LimitReader }{nil}
				cfg.inventoryReader = bareInventoryReader{Reader: nil}
				cfg.authorizer = identity.AdminOnly{}

				var svc services
				svc.namespaces = new(namespace.Service)

				_, _, err := triggerPortsOf(svc, cfg)

				return err
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if err := tt.run(t); !errors.Is(err, ErrMissingOption) {
				t.Fatalf("start step = %v, want ErrMissingOption", err)
			}
		})
	}
}

// TestRestoreLiveErrorNamesTheMinimumCheck proves that the start error of a
// restore names the missing check of the binary minimum.
func TestRestoreLiveErrorNamesTheMinimumCheck(t *testing.T) {
	t.Parallel()

	err := restoreLiveError(bareNamespaceStore{Store: nil})
	if !strings.Contains(err.Error(), "MinimumChecker") {
		t.Fatalf("restoreLiveError = %v, want the name MinimumChecker", err)
	}
}

// TestStoreCheckAdmitRefusesWithoutItsInputs proves that the admit steps of a
// store check refuse when they have no maintenance service or no restore
// rows, as if the start check had failed to refuse them.
func TestStoreCheckAdmitRefusesWithoutItsInputs(t *testing.T) {
	t.Parallel()

	if err := refuseInMaintenance(t.Context(), nil); !errors.Is(err, errStoreCheckNoMaintenance) {
		t.Errorf("refuseInMaintenance(nil) = %v, want errStoreCheckNoMaintenance", err)
	}

	if err := refuseWhileRestoring(t.Context(), nil); !errors.Is(err, errStoreCheckNoRestores) {
		t.Errorf("refuseWhileRestoring(nil) = %v, want errStoreCheckNoRestores", err)
	}
}
