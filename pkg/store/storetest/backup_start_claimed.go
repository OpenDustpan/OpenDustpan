package storetest

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/durable"
)

// startClaimOwner is the owner of the claim that a claimed start takes.
const startClaimOwner = "restore-a"

// testBackupStartClaimed starts a backup with a claim: the row is running,
// and the operation is running under a live claim of the starter, so no
// other claimer can take it while the claim lasts.
func testBackupStartClaimed(t *testing.T, newStore BackupFactory) {
	t.Helper()

	s := newStore(t)
	ctx := t.Context()
	r := newBackupRecord(backup.ID(ident.NewID("bkp-")), now())
	before := time.Now()

	op, err := s.StartBackupClaimed(ctx, r, backupStartRequest(r.ID),
		durable.StartClaim{Owner: startClaimOwner, Lease: backupLongLease})
	if err != nil {
		t.Fatalf("start backup with a claim: %v", err)
	}

	if op.Key != backup.OperationKey(r.ID) || op.State != durable.StateRunning || op.Attempt != 1 ||
		op.Claim.Owner != startClaimOwner || op.Claim.Operation != op.ID || op.Claim.Token <= 0 {
		t.Fatalf("started operation = %+v, want a running first attempt under the claim of %s", op, startClaimOwner)
	}

	// The store clock sets the expiry. Half the lease is far from both the
	// start and the full lease, so a skew of the test clock cannot move the
	// check.
	if op.Claim.ExpiresAt.Before(before.Add(backupLongLease / 2)) {
		t.Fatalf("claim expires at %v, want about the lease of %v after %v", op.Claim.ExpiresAt, backupLongLease,
			before)
	}

	if got := mustGetBackup(t, s, r.ID); got.State != backup.StateRunning {
		t.Fatalf("backup row after a claimed start = %+v, want running", got)
	}

	ops := s.DurableOperationsPort()

	_, err = ops.Claim(ctx, durable.ClaimRequest{
		Owner: "worker", Kinds: []durable.Kind{backup.OperationKind}, MaxVersions: nil, Lease: backupLongLease,
		TakeCanceled: false,
	})
	if !errors.Is(err, durable.ErrNoWork) {
		t.Fatalf("claim by a worker after a claimed start = %v, want ErrNoWork", err)
	}

	if _, err := ops.Extend(ctx, op.Claim, backupLongLease); err != nil {
		t.Fatalf("renewal of the claim of the start = %v, want nil", err)
	}

	checkClaimedStartIsAClaim(t, newStore(t), op)
}

// checkClaimedStartIsAClaim starts a backup in the empty store s and claims it
// with a second call, and proves that op, the operation of a claimed start, has
// the same fields: an adapter can have two statements for the two claims. The
// times are not equal, so it checks each one in its own operation.
func checkClaimedStartIsAClaim(t *testing.T, s BackupStore, op durable.Operation) {
	t.Helper()

	r := mustStartBackup(t, s, newBackupRecord(backup.ID(ident.NewID("bkp-")), now()))

	want, err := s.DurableOperationsPort().Claim(t.Context(), durable.ClaimRequest{
		Owner: startClaimOwner, Kinds: []durable.Kind{backup.OperationKind}, MaxVersions: nil, Lease: backupLongLease,
		TakeCanceled: false,
	})
	if err != nil || want.Key != backup.OperationKey(r.ID) {
		t.Fatalf("claim after a start = %+v, %v; want the operation of backup %s", want, err, r.ID)
	}

	checkClaimTimes(t, "a claimed start", op)
	checkClaimTimes(t, "a claim after a start", want)

	// The two operations differ only in the backup and in the times.
	op.ID, op.Key, op.Input, op.Claim.Operation = want.ID, want.Key, want.Input, want.Claim.Operation
	op.Claim.ExpiresAt, op.NotBefore = want.Claim.ExpiresAt, want.NotBefore
	op.CreatedAt, op.UpdatedAt = want.CreatedAt, want.UpdatedAt

	if !reflect.DeepEqual(op, want) {
		t.Errorf("operation of a claimed start = %+v, want the fields of a claim: %+v", op, want)
	}
}

// startClaimSlack is the longest time between two times that the store writes in
// one start or one claim, and between the clocks of the test and the store.
const startClaimSlack = time.Minute

// checkClaimTimes checks the times of the operation op, which got its claim just
// now with backupLongLease.
func checkClaimTimes(t *testing.T, name string, op durable.Operation) {
	t.Helper()

	for field, got := range map[string]time.Duration{
		"start":               time.Since(op.CreatedAt),
		"update":              time.Since(op.UpdatedAt),
		"start to due time":   op.NotBefore.Sub(op.CreatedAt),
		"start to the update": op.UpdatedAt.Sub(op.CreatedAt),
	} {
		if got.Abs() > startClaimSlack {
			t.Errorf("%s: %s is off by %v, want at most %v: %+v", name, field, got, startClaimSlack, op)
		}
	}

	// One read of the store clock gives the time of the claim and its expiry.
	if got := op.Claim.ExpiresAt.Sub(op.UpdatedAt); got != backupLongLease {
		t.Errorf("%s: the claim ends %v after the update, want %v", name, got, backupLongLease)
	}

	if op.UpdatedAt.Before(op.CreatedAt) {
		t.Errorf("%s: updated %v, before the start %v", name, op.UpdatedAt, op.CreatedAt)
	}
}

// testBackupStartClaimedRefused refuses a claimed start while a backup runs,
// with a taken ID and with a claim that is not valid, and stores no row and
// no operation for it.
func testBackupStartClaimedRefused(t *testing.T, newStore BackupFactory) {
	t.Helper()

	s := newStore(t)
	ctx := t.Context()
	claim := durable.StartClaim{Owner: startClaimOwner, Lease: backupLongLease}

	for name, invalid := range map[string]durable.StartClaim{
		"no owner": {Owner: "", Lease: backupLongLease},
		"no lease": {Owner: startClaimOwner, Lease: 0},
	} {
		r := newBackupRecord(backup.ID(ident.NewID("bkp-")), now())

		if _, err := s.StartBackupClaimed(ctx, r, backupStartRequest(r.ID), invalid); !errors.Is(err,
			durable.ErrInvalid) {
			t.Fatalf("claimed start with %s: err = %v, want durable.ErrInvalid", name, err)
		}

		if _, err := s.GetBackup(ctx, r.ID); !errors.Is(err, backup.ErrNotFound) {
			t.Fatalf("row of a claimed start with %s: err = %v, want ErrNotFound", name, err)
		}

		requireNoBackupOperation(t, s, r.ID)
	}

	first := mustStartBackup(t, s, newBackupRecord(backup.ID(ident.NewID("bkp-")), now()))
	second := newBackupRecord(backup.ID(ident.NewID("bkp-")), now().Add(time.Minute))

	if _, err := s.StartBackupClaimed(ctx, second, backupStartRequest(second.ID), claim); !errors.Is(err,
		backup.ErrAlreadyRunning) {
		t.Fatalf("claimed start while a backup runs: err = %v, want ErrAlreadyRunning", err)
	}

	requireNoBackupOperation(t, s, second.ID)

	if _, err := s.StartBackupClaimed(ctx, first, backupStartRequest(first.ID), claim); !errors.Is(err,
		backup.ErrAlreadyExists) {
		t.Fatalf("claimed start with a taken ID: err = %v, want ErrAlreadyExists", err)
	}

	ops := backupOperations(t, s)
	if len(ops) != 1 || ops[0].Key != backup.OperationKey(first.ID) || ops[0].State != durable.StatePending {
		t.Fatalf("operations after refused claimed starts = %+v, want only the pending operation of %s", ops,
			first.ID)
	}
}

// Durations of the takeover of a claimed start: a lease that expires inside
// the case, and the longest wait for its expiry on the store clock.
const (
	startClaimShortLease = 300 * time.Millisecond
	startClaimExpiryWait = 10 * time.Second
	startClaimPoll       = 25 * time.Millisecond
)

// testBackupStartClaimedTakeover lets the claim of a claimed start expire,
// as when the starter stops without an end write. Then a worker claims the
// operation: a second attempt with a higher token, which runs it to its end.
func testBackupStartClaimedTakeover(t *testing.T, newStore BackupFactory) {
	t.Helper()

	s := newStore(t)
	ctx := t.Context()
	r := newBackupRecord(backup.ID(ident.NewID("bkp-")), now())

	started, err := s.StartBackupClaimed(ctx, r, backupStartRequest(r.ID),
		durable.StartClaim{Owner: startClaimOwner, Lease: startClaimShortLease})
	if err != nil {
		t.Fatalf("start backup with a short claim: %v", err)
	}

	ops := s.DurableOperationsPort()
	taken := waitForClaim(t, ops, durable.ClaimRequest{
		Owner: "worker", Kinds: []durable.Kind{backup.OperationKind}, MaxVersions: nil, Lease: backupLongLease,
		TakeCanceled: false,
	})

	if taken.ID != started.ID || taken.Attempt != 2 || taken.Claim.Owner != "worker" ||
		taken.Claim.Token <= started.Claim.Token {
		t.Fatalf("takeover = %+v, want the second attempt of %s with a token above %d", taken, started.ID,
			started.Claim.Token)
	}

	// The starter lost its claim: its renewal is refused.
	if _, err := ops.Extend(ctx, started.Claim, backupLongLease); !errors.Is(err, durable.ErrClaimLost) {
		t.Fatalf("renewal by the starter after the takeover = %v, want ErrClaimLost", err)
	}

	if got := mustGetBackup(t, s, r.ID); got.State != backup.StateRunning {
		t.Fatalf("backup row after the takeover = %+v, want running", got)
	}
}

// waitForClaim claims with req until an operation is due, and fails after
// startClaimExpiryWait.
func waitForClaim(t *testing.T, ops durable.Store, req durable.ClaimRequest) durable.Operation {
	t.Helper()

	deadline := time.Now().Add(startClaimExpiryWait)

	for {
		taken, err := ops.Claim(t.Context(), req)
		if err == nil {
			return taken
		}

		if !errors.Is(err, durable.ErrNoWork) || time.Now().After(deadline) {
			t.Fatalf("claim after the expiry of the claimed start = %v, want the operation within %v", err,
				startClaimExpiryWait)
		}

		select {
		case <-t.Context().Done():
			t.Fatalf("wait for the expiry of the claimed start: %v", t.Context().Err())
		case <-time.After(startClaimPoll):
		}
	}
}
