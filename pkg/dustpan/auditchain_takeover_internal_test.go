package dustpan

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/audit/audittest"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// takeoverLease is the short lease of the takeover test, so the test
// waits only briefly for the expiry of a holder that stopped.
const takeoverLease = 300 * time.Millisecond

// takeoverHeldLease is the lease of a claim while the test writes under it.
// A slow machine cannot end it before the test shortens it to takeoverLease.
const takeoverHeldLease = time.Hour

// TestRunnerTakeoverCompletesChainMigration proves that when one holder
// claims the audit chain migration and stops without releasing it, another
// holder completes it after the lease expires: the second holder runs the
// real migration step, and a step that the first holder already recorded
// does not run again.
func TestRunnerTakeoverCompletesChainMigration(t *testing.T) {
	t.Parallel()

	chain, change, op := setupTakeoverChain(t)
	claimAndRecordTakeoverStep(t, chain, op, change)
	waitForTakeoverExpiry(t, chain, op)
	runs := runTakeoverChainRunner(t, chain)
	assertTakeoverChainComplete(t, chain, op, runs)
}

// setupTakeoverChain answers a chain with one entry, a change to off and
// its started operation.
func setupTakeoverChain(t *testing.T) (*auditChain, audit.ChainChange, durable.Operation) {
	t.Helper()

	chain := newTestAuditChain(t, audit.ChainOff)

	ns := namespace.Namespace{
		ID:                  namespace.NewID(),
		CreatedAt:           time.Now(),
		Name:                "acme",
		PrimaryInstallation: "eu-west",
		FailoverVersion:     1,
		Overrides:           namespace.Overrides{Forced: false, Unlocked: false},
	}

	if createErr := chain.namespaces.CreateNamespace(t.Context(), ns); createErr != nil {
		t.Fatalf("create namespace: %v", createErr)
	}

	stored := appendTakeoverEntry(t, chain, ns)

	if stored.Hash == "" {
		t.Fatal("entry with the chain on: no hash, want the chain on")
	}

	change := audit.ChainChange{At: time.Now(), By: "alice", To: audit.ChainStateOff}

	return chain, change, startMigration(t, chain, change)
}

// startMigration starts the operation of change and marks the stored record, as
// an approval does.
func startMigration(t *testing.T, chain *auditChain, change audit.ChainChange) durable.Operation {
	t.Helper()

	op := startOperation(t, chain, change)

	if err := audittest.ApproveRecord(t.Context(), chain.store, change); err != nil {
		t.Fatalf("mark the approval: %v", err)
	}

	return op
}

// startOperation starts the operation of change on the stored record, and does
// not mark the record.
func startOperation(t *testing.T, chain *auditChain, change audit.ChainChange) durable.Operation {
	t.Helper()

	rec, recordErr := chain.store.ChainRecord(t.Context())
	if recordErr != nil {
		t.Fatalf("chain record: %v", recordErr)
	}

	input, marshalErr := json.Marshal(chainMigration{Change: change, Started: audit.ChangeOf(rec)})
	if marshalErr != nil {
		t.Fatalf("encode migration: %v", marshalErr)
	}

	op, _, startErr := chain.durableOps.Start(t.Context(), durable.StartRequest{
		Key:     auditChainKey,
		Kind:    auditChainKind,
		Version: auditChainVersion,
		Input:   input,
	})
	if startErr != nil {
		t.Fatalf("start migration operation: %v", startErr)
	}

	return op
}

// TestMigrationAfterALaterChangeFailsAtOnce ends a later change before the
// runner claims the operation. The operation must fail after one run of its
// step, because no retry can succeed, and the later change must stay.
func TestMigrationAfterALaterChangeFailsAtOnce(t *testing.T) {
	t.Parallel()

	chain, change, op := setupTakeoverChain(t)

	later := audit.ChainRecord{
		ChangedAt: change.At.Add(time.Minute), ChangedBy: "bob", State: audit.ChainStateOn, Pending: false,
		EnteredMaintenance: false, MigratingAt: time.Time{}, LogReplaced: false,
	}
	if err := audittest.StoreRecord(t.Context(), chain.store, later); err != nil {
		t.Fatalf("store the later change: %v", err)
	}

	if got := runTakeoverChainRunner(t, chain).Load(); got != 1 {
		t.Fatalf("the step ran %d times, want 1", got)
	}

	got, err := chain.durableOps.Get(t.Context(), op.ID)
	if err != nil {
		t.Fatalf("get operation: %v", err)
	}

	if got.State != durable.StateFailed {
		t.Errorf("operation state = %s, want %s and no retry", got.State, durable.StateFailed)
	}

	rec, err := chain.store.ChainRecord(t.Context())
	if err != nil {
		t.Fatalf("chain record: %v", err)
	}

	if !audit.ChangeOf(rec).At.Equal(audit.ChangeOf(later).At.Truncate(time.Millisecond)) || rec.ChangedBy != "bob" {
		t.Errorf("chain record = %+v, want the later change %+v", rec, later)
	}
}

// TestMigrationWithoutStartFailsAtOnce runs an operation whose input is no JSON,
// or names no change at the approval. It must fail after one run of its step and
// change nothing.
func TestMigrationWithoutStartFailsAtOnce(t *testing.T) {
	t.Parallel()

	for name, input := range map[string]string{
		"no JSON":   `"text"`,
		"no change": `{}`,
		"no start":  `{"change":{"at":"2026-01-02T03:04:05Z","by":"alice","to":"off"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			chain := newTestAuditChain(t, audit.ChainOff)

			before, err := chain.store.ChainRecord(t.Context())
			if err != nil {
				t.Fatalf("chain record: %v", err)
			}

			op, _, err := chain.durableOps.Start(t.Context(), durable.StartRequest{
				Key: auditChainKey, Kind: auditChainKind, Version: auditChainVersion, Input: []byte(input),
			})
			if err != nil {
				t.Fatalf("start migration operation: %v", err)
			}

			runs := runTakeoverChainRunner(t, chain).Load()

			got, err := chain.durableOps.Get(t.Context(), op.ID)
			if err != nil || runs != 1 || got.State != durable.StateFailed {
				t.Fatalf("operation = %s after %d runs, %v; want %s after 1", got.State, runs, err, durable.StateFailed)
			}

			if rec, recErr := chain.store.ChainRecord(t.Context()); recErr != nil || rec != before {
				t.Fatalf("chain record = %+v, %v; want %+v", rec, recErr, before)
			}
		})
	}
}

// TestMigrationEndKeepsMaintenanceOfAnotherWait ends a migration while another
// instance waits for a change and holds maintenance mode for it. Maintenance
// mode must stay. After the wait ends, the next call leaves it.
func TestMigrationEndKeepsMaintenanceOfAnotherWait(t *testing.T) {
	t.Parallel()

	chain := newTestAuditChain(t, audit.ChainOn)

	states, ok := chain.store.(maintenance.Store)
	if !ok {
		t.Fatal("chain store holds no installation state")
	}

	maint, err := maintenance.NewService(maintenance.Config{
		Store: states, Namespaces: new(namespace.Service), Stacks: new(stack.Service),
		Updates: new(stack.Updates), Workspaces: new(workspace.Service), Jobs: nil, Hold: nil,
	})
	if err != nil {
		t.Fatalf("new maintenance service: %v", err)
	}

	chain.maint = maint

	if err = states.SetState(t.Context(), maintenance.StateMaintenance); err != nil {
		t.Fatalf("enter maintenance mode: %v", err)
	}

	rec, err := chain.store.ChainRecord(t.Context())
	if err != nil {
		t.Fatalf("chain record: %v", err)
	}

	for _, step := range []struct {
		pending bool
		want    maintenance.State
	}{{true, maintenance.StateMaintenance}, {false, maintenance.StateNormal}} {
		rec.Pending, rec.EnteredMaintenance = step.pending, true
		if err = audittest.StoreRecord(t.Context(), chain.store, rec); err != nil {
			t.Fatalf("store the record: %v", err)
		}

		if err = chain.leaveAfterMigration(t.Context()); err != nil {
			t.Fatalf("leave after the migration: %v", err)
		}

		if got, getErr := states.GetState(t.Context()); getErr != nil || got != step.want {
			t.Fatalf("state with a wait %v = %v, %v; want %v", step.pending, got, getErr, step.want)
		}
	}
}

// appendTakeoverEntry appends one reveal entry to ns.
func appendTakeoverEntry(t *testing.T, chain *auditChain, ns namespace.Namespace) audit.Entry {
	t.Helper()

	stored, appendErr := chain.entries.Append(t.Context(), ns.Fence(), audit.Entry{
		At:            time.Now(),
		Namespace:     ns.Name,
		Subject:       "admin",
		IDPSubject:    "",
		TokenID:       "",
		Action:        "unit:read-secrets",
		Object:        "opentofu:acme/prod",
		ObjectID:      "",
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "",
		UserAgent:     "",
		Channel:       audit.ChannelAPI,
		Kind:          audit.KindReveal,
		Outcome:       audit.OutcomeSuccess,
		RequestID:     "req-1",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		Reason:        "",
		PrincipalKind: "",
		JobID:         "",
		Origin:        nil,
	})
	if appendErr != nil {
		t.Fatalf("append audit entry: %v", appendErr)
	}

	return stored
}

// claimAndRecordTakeoverStep claims op as the old holder, runs the real
// migration and records its step, then stops without a release or an end
// write, as a killed instance does.
func claimAndRecordTakeoverStep(
	t *testing.T, chain *auditChain, op durable.Operation, change audit.ChainChange,
) {
	t.Helper()

	claimed, claimErr := chain.durableOps.Claim(t.Context(), durable.ClaimRequest{
		Owner: "old", Kinds: []durable.Kind{auditChainKind}, MaxVersions: nil, Lease: takeoverHeldLease,
		TakeCanceled: false,
	})
	if claimErr != nil {
		t.Fatalf("claim: %v", claimErr)
	}

	if claimed.ID != op.ID {
		t.Fatalf("claimed operation = %s, want %s", claimed.ID, op.ID)
	}

	fences, fencesErr := chain.fences(t.Context())
	if fencesErr != nil {
		t.Fatalf("fences: %v", fencesErr)
	}

	if migrateErr := audittest.Migrate(t.Context(), chain.store, fences, change); migrateErr != nil {
		t.Fatalf("migrate the chain: %v", migrateErr)
	}

	recordErr := chain.durableOps.RecordStep(t.Context(), claimed.Claim.Step(auditChainStep), nil)
	if recordErr != nil {
		t.Fatalf("record the migration step: %v", recordErr)
	}

	// The writes are done. Shorten the lease, so the claim ends soon, and
	// check that the expiry moved earlier.
	shortened, extendErr := chain.durableOps.Extend(t.Context(), claimed.Claim, takeoverLease)
	if extendErr != nil {
		t.Fatalf("shorten the lease: %v", extendErr)
	}

	if !shortened.ExpiresAt.Before(claimed.Claim.ExpiresAt) {
		t.Fatalf("expiry after the shorter lease = %v, want before %v", shortened.ExpiresAt, claimed.Claim.ExpiresAt)
	}
}

// waitForTakeoverExpiry waits until the claim of op expires.
func waitForTakeoverExpiry(t *testing.T, chain *auditChain, op durable.Operation) {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)

	for time.Now().Before(deadline) {
		got, getErr := chain.durableOps.Get(t.Context(), op.ID)
		if getErr != nil {
			t.Fatalf("get operation: %v", getErr)
		}

		if got.Claim.ExpiresAt.Before(time.Now()) {
			return
		}

		pauseTakeover(t)
	}

	t.Fatal("claim did not expire")
}

// pauseTakeover waits a short time, or fails the test when it ends first.
func pauseTakeover(t *testing.T) {
	t.Helper()

	timer := time.NewTimer(10 * time.Millisecond)
	defer timer.Stop()

	select {
	case <-timer.C:
	case <-t.Context().Done():
		t.Fatal("test context ended")
	}
}

// runTakeoverChainRunner runs the second holder once with the real
// migration step, and answers how often the step ran.
func runTakeoverChainRunner(t *testing.T, chain *auditChain) *atomic.Int32 {
	t.Helper()

	var runs atomic.Int32

	second, runnerErr := durable.NewRunner(durable.RunnerConfig{
		Store: chain.durableOps,
		Owner: "new",
		Kinds: []durable.KindSpec{{
			Kind:       auditChainKind,
			Version:    auditChainVersion,
			MinVersion: auditChainVersion,
			Steps: []durable.Step{{
				Name: auditChainStep,
				Run: func(ctx context.Context, sc durable.StepContext) ([]byte, error) {
					runs.Add(1)

					return chain.runMigrationStep(ctx, sc)
				},
			}},
			EndStuck: nil,
		}},
		Lease:                takeoverHeldLease,
		RenewEvery:           0,
		PollEvery:            0,
		MaxAttempts:          0,
		ExpiryLimit:          0,
		DeadlineReleaseLimit: 0,
		Backoff:              durable.Backoff{Base: 0, Max: 0},
		ClaimBackoff:         durable.Backoff{Base: 0, Max: 0},
		WriteTimeout:         0,
		Deferred:             nil,
		StopOnRenewalError:   false,
		Logger:               nil,
		Rand:                 func() float64 { return 0 },
	})
	if runnerErr != nil {
		t.Fatalf("new runner: %v", runnerErr)
	}

	if runErr := second.RunOnce(t.Context()); runErr != nil {
		t.Fatalf("RunOnce: %v", runErr)
	}

	return &runs
}

// assertTakeoverChainComplete proves that the second holder skipped the
// recorded step, ended the operation succeeded as a takeover, and left the
// chain migrated.
func assertTakeoverChainComplete(t *testing.T, chain *auditChain, op durable.Operation, runs *atomic.Int32) {
	t.Helper()

	if got := runs.Load(); got != 0 {
		t.Fatalf("second holder ran the recorded step %d times, want 0", got)
	}

	got, getErr := chain.durableOps.Get(t.Context(), op.ID)
	if getErr != nil {
		t.Fatalf("get operation: %v", getErr)
	}

	if got.State != durable.StateSucceeded {
		t.Fatalf("operation = %+v, want succeeded", got)
	}

	if got.Expiries != 1 {
		t.Fatalf("expiries = %d, want 1 for the takeover", got.Expiries)
	}

	if len(got.Steps) != 1 || got.Steps[0].Name != auditChainStep {
		t.Fatalf("steps = %+v, want one recorded migrate step", got.Steps)
	}

	rec, recordErr := chain.store.ChainRecord(t.Context())
	if recordErr != nil {
		t.Fatalf("chain record: %v", recordErr)
	}

	if rec.State != audit.ChainStateOff || rec.Pending {
		t.Fatalf("chain record = %+v, want off with no wait", rec)
	}
}
