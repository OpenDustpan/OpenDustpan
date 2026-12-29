package dustpan

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/audit/audittest"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// canceledMessage is the log message of a withdrawal.
const canceledMessage = "audit chain change canceled"

// actingChainStore runs act before the first swap of the record, as another
// instance does between the read and the write of this one.
type actingChainStore struct {
	audit.ChainStore

	act func()
}

func (s *actingChainStore) SwapChainRecord(ctx context.Context, old, next audit.ChainRecord) error {
	if act := s.act; act != nil {
		s.act = nil

		act()
	}

	return s.ChainStore.SwapChainRecord(ctx, old, next)
}

// actingApproval runs act before the first approval reaches the store.
type actingApproval struct {
	chainApprovalStore

	act func()
}

func (a *actingApproval) ApproveChainChange(
	ctx context.Context, e audit.Entry, started audit.ChainChange, fixed durable.StartRequest, retryKey string,
) (durable.Operation, error) {
	if act := a.act; act != nil {
		a.act = nil

		act()
	}

	return a.chainApprovalStore.ApproveChainChange(ctx, e, started, fixed, retryKey)
}

// withdrawRace is an installation in maintenance mode where a change to off
// waits. off is the instance that asks for the change. on is a later instance
// with the stored setting, so its start withdraws the change.
type withdrawRace struct {
	off, on *auditChain
	states  maintenance.Store
	log     *bytes.Buffer
}

// eachWithdrawRace runs test on SQLite and on PostgreSQL.
func eachWithdrawRace(t *testing.T, test func(t *testing.T, r withdrawRace)) {
	t.Helper()

	t.Run("sqlite", func(t *testing.T) {
		t.Parallel()
		test(t, newWithdrawRace(t, openScheduleChainStore(t)))
	})

	t.Run("postgres", func(t *testing.T) {
		t.Parallel()

		base := os.Getenv("DUSTPAN_TEST_POSTGRES_URL")
		if base == "" {
			t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL case")
		}

		st, err := postgres.Open(t.Context(), freshPostgresSchemaURL(t, base))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}

		t.Cleanup(st.Close)
		test(t, newWithdrawRace(t, st))
	})
}

func newWithdrawRace(t *testing.T, st namespace.Store) withdrawRace {
	t.Helper()

	off, on := chainOn(t, st, audit.ChainOff), chainOn(t, st, audit.ChainOn)
	createPrincipalOfKind(t, off, "alice", principal.KindPerson)

	states, ok := st.(maintenance.Store)
	if !ok {
		t.Fatal("the store holds no installation state")
	}

	maint, err := maintenance.NewService(maintenance.Config{
		Store: states, Namespaces: new(namespace.Service), Stacks: new(stack.Service),
		Updates: new(stack.Updates), Workspaces: new(workspace.Service), Jobs: nil, Hold: on.held,
	})
	if err != nil {
		t.Fatalf("new maintenance service: %v", err)
	}

	on.maint = maint

	var log bytes.Buffer

	on.logger = slog.New(slog.NewTextHandler(&log, nil))

	waiting := raceRecord(audit.ChainStateOn, "")
	waiting.Pending, waiting.EnteredMaintenance = true, true

	if err = audittest.StoreRecord(t.Context(), on.store, waiting); err != nil {
		t.Fatalf("store the waiting change: %v", err)
	}

	if err = states.SetState(t.Context(), maintenance.StateMaintenance); err != nil {
		t.Fatalf("enter maintenance mode: %v", err)
	}

	return withdrawRace{off: off, on: on, states: states, log: &log}
}

// chainOn returns the chain of one instance with setting on st.
func chainOn(t *testing.T, st namespace.Store, setting audit.ChainSetting) *auditChain {
	t.Helper()

	cfg := defaultSettings()
	cfg.namespaceStore = st
	cfg.auditChain = setting

	chain, err := newAuditChain(cfg, nil)
	if err != nil || chain == nil {
		t.Fatalf("new audit chain = %v, %v", chain, err)
	}

	chain.migrationsRunning.Store(true)

	return chain
}

// want checks the count of approvals, the count of withdrawals in the log and the
// installation state.
func (r withdrawRace) want(t *testing.T, approvals, withdrawals int, state maintenance.State) {
	t.Helper()

	entries, ops := len(approvalEntriesOf(t, r.off)), migrationOpCount(t, r.off)
	if entries != approvals || ops != approvals {
		t.Errorf("%d approval entries and %d operations, want %d of each", entries, ops, approvals)
	}

	if got := strings.Count(r.log.String(), canceledMessage); got != withdrawals {
		t.Errorf("the log names %d withdrawals, want %d:\n%s", got, withdrawals, r.log)
	}

	if got, err := r.states.GetState(t.Context()); err != nil || got != state {
		t.Errorf("installation state = %v, %v; want %v", got, err, state)
	}
}

// TestStartDoesNotWithdrawAnApprovedChange starts an instance with the stored
// setting while a change waits. A person approves the change after the start read
// the record. The start must log no withdrawal and must keep maintenance mode, and
// the approved migration must end.
func TestStartDoesNotWithdrawAnApprovedChange(t *testing.T) {
	t.Parallel()

	eachWithdrawRace(t, func(t *testing.T, r withdrawRace) {
		t.Helper()

		r.on.runsMigrations = false
		r.on.store = &actingChainStore{ChainStore: r.on.store, act: func() {
			if err := r.off.Approve(t.Context(), approver()); err != nil {
				t.Errorf("approve: %v", err)
			}
		}}

		if err := r.on.startUp(t.Context()); err != nil {
			t.Fatalf("start: %v", err)
		}

		r.want(t, 1, 0, maintenance.StateMaintenance)
		runTakeoverChainRunner(t, r.on)

		rec, err := r.on.store.ChainRecord(t.Context())
		if err != nil || rec.State != audit.ChainStateOff || rec.Pending || !rec.MigratingAt.IsZero() {
			t.Errorf("record after the migration = %+v, %v; want off with no wait", rec, err)
		}

		r.want(t, 1, 0, maintenance.StateNormal)
	})
}

// TestApprovalOfAWithdrawnChangeStartsNothing withdraws the change after the
// approval read it and before the approval reaches the store.
func TestApprovalOfAWithdrawnChangeStartsNothing(t *testing.T) {
	t.Parallel()

	eachWithdrawRace(t, func(t *testing.T, r withdrawRace) {
		t.Helper()

		r.off.approve = &actingApproval{chainApprovalStore: r.off.approve, act: func() {
			if err := r.on.startUp(t.Context()); err != nil {
				t.Errorf("start: %v", err)
			}
		}}

		if err := r.off.Approve(t.Context(), approver()); !errors.Is(err, audit.ErrNoChainChange) {
			t.Errorf("approve a withdrawn change: %v, want ErrNoChainChange", err)
		}

		r.want(t, 0, 1, maintenance.StateNormal)
		checkRecord(t, r.on, raceRecord(audit.ChainStateOn, ""))
	})
}

// TestWithdrawalClearsTheTimeOfAFailedMigration withdraws a change whose
// migration ended with a failure, so the record still has the time of its
// approval.
func TestWithdrawalClearsTheTimeOfAFailedMigration(t *testing.T) {
	t.Parallel()

	failed := raceRecord(audit.ChainStateOn, "")
	failed.Pending, failed.MigratingAt = true, failed.ChangedAt.Add(time.Hour)

	chain, _ := newRacingChain(t, audit.ChainOn, failed)

	if err := chain.startUp(t.Context()); err != nil {
		t.Fatalf("start: %v", err)
	}

	checkRecord(t, chain, raceRecord(audit.ChainStateOn, ""))
}

// TestMigrationOfAnEarlierVersionNeedsANewApproval runs an operation that a
// server without the time of the approval in the record started. It must fail
// after one run and change nothing, and a new approval must then work.
func TestMigrationOfAnEarlierVersionNeedsANewApproval(t *testing.T) {
	t.Parallel()

	chain := newTestAuditChain(t, audit.ChainOff)

	before, err := chain.store.ChainRecord(t.Context())
	if err != nil {
		t.Fatalf("chain record: %v", err)
	}

	change := audit.ChainChange{At: before.ChangedAt.Add(time.Hour), By: "alice", To: audit.ChainStateOff}
	op := startOperation(t, chain, change)

	if got := runTakeoverChainRunner(t, chain).Load(); got != 1 {
		t.Fatalf("the step ran %d times, want 1", got)
	}

	if got, getErr := chain.durableOps.Get(t.Context(), op.ID); getErr != nil || got.State != durable.StateFailed {
		t.Fatalf("operation = %+v, %v; want it failed", got, getErr)
	}

	checkRecord(t, chain, before)

	if err = chain.Approve(t.Context(), approver()); err != nil {
		t.Fatalf("approve again: %v", err)
	}

	runTakeoverChainRunner(t, chain)

	rec, err := chain.store.ChainRecord(t.Context())
	if err != nil || rec.State != audit.ChainStateOff || rec.Pending {
		t.Errorf("record = %+v, %v; want off with no wait", rec, err)
	}
}

// TestNewWaitClearsAnOldApprovalMark starts an instance with another setting on
// a record that no change waits on and that still has the mark of an old
// approval, as if the end of that change had not cleared it. The new wait must
// not have the mark: a stopped worker could take it as its own approval.
func TestNewWaitClearsAnOldApprovalMark(t *testing.T) {
	t.Parallel()

	stored := raceRecord(audit.ChainStateOn, "")
	stored.MigratingAt = stored.ChangedAt.Add(time.Hour)

	chain, _ := newRacingChain(t, audit.ChainOff, stored)
	if err := chain.startUp(t.Context()); err != nil {
		t.Fatalf("start: %v", err)
	}

	want := raceRecord(audit.ChainStateOn, "")
	want.Pending = true
	checkRecord(t, chain, want)
}
