package storetest

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/durable"
)

// requireBackupStatus reads the status of id and fails unless the row is
// running and the operation recorded want claim expiries.
func requireBackupStatus(t *testing.T, s BackupStore, id backup.ID, want int64) {
	t.Helper()

	got, count, err := s.GetBackupStatus(t.Context(), id)
	if err != nil {
		t.Fatalf("status of backup %s: %v", id, err)
	}

	if got.ID != id || got.State != backup.StateRunning || count != want {
		t.Fatalf("status of backup %s = %+v with %d expiries, want running with %d", id, got, count, want)
	}
}

// testBackupStatusNoOperation reads zero expiries for a row that has no
// operation.
func testBackupStatusNoOperation(t *testing.T, newStore BackupFactory) {
	t.Helper()

	s := newStore(t)
	r := mustCreateBackup(t, s, newBackupRecord(backup.ID(ident.NewID("bkp-")), now()))

	requireNoBackupOperation(t, s, r.ID)
	requireBackupStatus(t, s, r.ID, 0)
}

// testBackupStatusExpiry reads one expiry after a worker takes the
// operation over from a claim that expired.
func testBackupStatusExpiry(t *testing.T, newStore BackupFactory) {
	t.Helper()

	s := newStore(t)
	r := newBackupRecord(backup.ID(ident.NewID("bkp-")), now())

	claim := durable.StartClaim{Owner: startClaimOwner, Lease: startClaimShortLease}
	if _, err := s.StartBackupClaimed(t.Context(), r, backupStartRequest(r.ID), claim); err != nil {
		t.Fatalf("start backup with a short claim: %v", err)
	}

	requireBackupStatus(t, s, r.ID, 0)

	waitForClaim(t, s.DurableOperationsPort(), durable.ClaimRequest{
		Owner: "worker", Kinds: []durable.Kind{backup.OperationKind}, MaxVersions: nil, Lease: backupLongLease,
		TakeCanceled: false,
	})

	requireBackupStatus(t, s, r.ID, 1)
}

// testBackupStatusRelease reads zero expiries after the holder releases its
// claim and a worker claims the operation again.
func testBackupStatusRelease(t *testing.T, newStore BackupFactory) {
	t.Helper()

	s := newStore(t)
	ctx := t.Context()
	r := newBackupRecord(backup.ID(ident.NewID("bkp-")), now())

	op, err := s.StartBackupClaimed(ctx, r, backupStartRequest(r.ID),
		durable.StartClaim{Owner: startClaimOwner, Lease: backupLongLease})
	if err != nil {
		t.Fatalf("start backup with a claim: %v", err)
	}

	ops := s.DurableOperationsPort()
	if err := ops.Release(ctx, op.Claim); err != nil {
		t.Fatalf("release the claim of the start: %v", err)
	}

	req := durable.ClaimRequest{
		Owner: "worker", Kinds: []durable.Kind{backup.OperationKind}, MaxVersions: nil, Lease: backupLongLease,
		TakeCanceled: false,
	}
	if _, err := ops.Claim(ctx, req); err != nil {
		t.Fatalf("claim after the release: %v", err)
	}

	requireBackupStatus(t, s, r.ID, 0)
}

// testBackupStatusUnknown returns ErrNotFound for an ID that has no row.
func testBackupStatusUnknown(t *testing.T, newStore BackupFactory) {
	t.Helper()

	s := newStore(t)

	_, count, err := s.GetBackupStatus(t.Context(), backup.ID(ident.NewID("bkp-")))
	if !errors.Is(err, backup.ErrNotFound) || count != 0 {
		t.Fatalf("status of an unknown backup = %d expiries, err %v, want 0 and ErrNotFound", count, err)
	}
}
