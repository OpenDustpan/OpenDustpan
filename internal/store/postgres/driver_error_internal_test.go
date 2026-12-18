package postgres

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"opendustpan.org/opendustpan/internal/quota"
	"opendustpan.org/opendustpan/internal/unmanaged"
)

// wantNoDriverError fails the test when err is nil, when its text does not
// name the step, or when the driver error of PostgreSQL is in its chain.
func wantNoDriverError(t *testing.T, err error, step string) {
	t.Helper()

	if err == nil {
		t.Fatalf("%s: got nil, want an error", step)
	}

	if _, ok := errors.AsType[*pgconn.PgError](err); ok {
		t.Fatalf("%s: *pgconn.PgError is in the chain of %v", step, err)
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

			s := openUnmanagedScansInternalStore(t)
			fence := quotaConflictFence(t, s)

			// A check that is not validated refuses each new row.
			_, err := s.pool.Exec(
				t.Context(), `ALTER TABLE `+tc.table+` ADD CONSTRAINT refused_by_the_test CHECK (false) NOT VALID`,
			)
			if err != nil {
				t.Fatalf("add the constraint: %v", err)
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

	s := openUnmanagedScansInternalStore(t)
	seedUnmanaged(t, s)

	acme, err := s.GetNamespace(t.Context(), "acme")
	if err != nil {
		t.Fatalf("get namespace acme: %v", err)
	}

	_, err = s.pool.Exec(
		t.Context(), `ALTER TABLE unmanaged_targets ADD CONSTRAINT refused_by_the_test CHECK (false) NOT VALID`,
	)
	if err != nil {
		t.Fatalf("add the constraint: %v", err)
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
