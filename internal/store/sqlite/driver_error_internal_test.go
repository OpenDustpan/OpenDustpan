package sqlite

import (
	"errors"
	"strings"
	"testing"
	"time"

	sqlite3 "github.com/ncruces/go-sqlite3"

	"opendustpan.org/opendustpan/internal/quota"
	"opendustpan.org/opendustpan/internal/unmanaged"
)

// wantNoDriverError fails the test when err is nil or when the driver error
// of SQLite is in the chain of err, as a pointer or as a result code.
func wantNoDriverError(t *testing.T, err error, step string) {
	t.Helper()

	if err == nil {
		t.Fatalf("%s: got nil, want an error", step)
	}

	if _, ok := errors.AsType[*sqlite3.Error](err); ok {
		t.Fatalf("%s: *sqlite3.Error is in the chain of %v", step, err)
	}

	if _, ok := errors.AsType[sqlite3.ErrorCode](err); ok {
		t.Fatalf("%s: sqlite3.ErrorCode is in the chain of %v", step, err)
	}

	if !strings.Contains(err.Error(), step) {
		t.Fatalf("%s: the text of %q does not name the step", step, err)
	}
}

// TestQuotaInsertFailuresKeepTheDriverOutOfTheChain makes each insert of a
// reservation fail in the database, and proves that the error that the
// caller gets names the step and holds no driver error.
func TestQuotaInsertFailuresKeepTheDriverOutOfTheChain(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		table string
		step  string
	}{
		{"the reservation row", "quota_reservations", "insert quota reservation"},
		{"the key of the reservation", "quota_reservation_keys", "insert key"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := openInternalTemplated(t)
			fence := quotaConflictFence(t, s)

			err := s.ExecForTest(
				t.Context(),
				`CREATE TRIGGER refuse_`+tc.table+` BEFORE INSERT ON `+tc.table+
					` BEGIN SELECT RAISE(ABORT, 'refused by the test'); END`,
			)
			if err != nil {
				t.Fatalf("create the trigger: %v", err)
			}

			key := quotaConflictKey()
			r := quota.Reservation{
				ID: quotaConflictID, Namespace: fence.Namespace, State: quota.ReservationOpen,
				Keys: []quota.Key{key}, At: quotaConflictTime(), EndsAt: quotaConflictTime().Add(time.Hour),
			}

			err = s.QuotaCounter().InTx(t.Context(), fence, func(tx quota.Tx) error {
				_, reserveErr := tx.Reserve(t.Context(), r, []quota.Check{{Key: key, Window: 0, Max: 5}})

				return reserveErr
			})

			wantNoDriverError(t, err, tc.step)
		})
	}
}

// TestUnmanagedInsertFailuresKeepTheDriverOutOfTheChain makes the insert of a
// sweep target fail in the database, and proves that the error that the
// caller gets names the step and holds no driver error.
func TestUnmanagedInsertFailuresKeepTheDriverOutOfTheChain(t *testing.T) {
	t.Parallel()

	s := openInternalTemplated(t)
	seedUnmanaged(t, s)

	acme, err := s.GetNamespace(t.Context(), "acme")
	if err != nil {
		t.Fatalf("get namespace acme: %v", err)
	}

	err = s.ExecForTest(
		t.Context(),
		`CREATE TRIGGER refuse_targets BEFORE INSERT ON unmanaged_targets
		 BEGIN SELECT RAISE(ABORT, 'refused by the test'); END`,
	)
	if err != nil {
		t.Fatalf("create the trigger: %v", err)
	}

	target := unmanaged.Target{
		Namespace: "acme", Name: "gcp", Pool: "sweepers",
		Scopes:  []unmanaged.TargetScope{{Provider: "gcp", Scope: "project-1", Regions: nil}},
		Command: []string{"inventory-sweep"}, Every: 24 * time.Hour, Timeout: 0, Enabled: true,
		ID: "",
	}

	err = s.UnmanagedScans().CreateTarget(
		t.Context(), target, acme.Fence(), unmanagedEntry("acme", "namespace:manage-sweeps"),
	)

	wantNoDriverError(t, err, "insert sweep target")
}
