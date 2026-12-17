package postgres

// White-box test of the namespace check of the job group of an inventory row.
// The check is the last layer: the test sends a hostile row straight to it,
// as if the statement had no namespace guard. The
// inventory_jobns_internal_test.go name keeps the white-box package under the
// testpackage exception in .golangci.yml.

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/inventory"
)

func TestInventoryEntryRefusesForeignJobGroup(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		unitNS  string
		jobNS   string
		wantErr error
	}{
		{"no job group", "ns-alpha", "", nil},
		{"job group of the namespace of the unit", "ns-alpha", "ns-alpha", nil},
		{"job group of another namespace", "ns-alpha", "ns-beta", inventory.ErrForeignJob},
		{"job group and no namespace of the unit", "", "ns-beta", inventory.ErrForeignJob},
		{"job group with a namespace ID that differs in case", "ns-alpha", "ns-ALPHA", inventory.ErrForeignJob},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var row db.ListInventoryRow
			row.Namespace, row.Tool, row.Name, row.UnitID = "alpha", "opentofu", "web", "unit-1"
			row.UnitNamespaceID, row.WaitNamespaceID = tc.unitNS, tc.jobNS
			row.QueuedSinceMs, row.HasQueued, row.ApprovalSinceMs, row.HasApproval = 1000, 1, 2000, 1

			entry, err := inventoryEntry(&row)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("inventoryEntry = %v, want %v", err, tc.wantErr)
			}

			if tc.wantErr != nil && (entry.UnitID != "" || len(entry.StatesOf()) != 0) {
				t.Fatalf("inventoryEntry returned the entry %+v with the error, want no entry", entry)
			}

			if tc.wantErr == nil && entry.UnitID != "unit-1" {
				t.Fatalf("inventoryEntry = %+v, want unit-1", entry)
			}
		})
	}
}
