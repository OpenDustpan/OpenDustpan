package dustpan

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/audit/audittest"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// leaveRace is an installation in maintenance mode with two instances. off has
// the setting that differs from the stored state, so its start marks a waiting
// change. on has the stored setting.
type leaveRace struct {
	off, on *auditChain
	states  maintenance.Store
}

// eachLeaveRace runs test on SQLite and on PostgreSQL. waits says whether a
// change waits already at the start of the test.
func eachLeaveRace(t *testing.T, waits bool, test func(t *testing.T, r leaveRace)) {
	t.Helper()

	t.Run("sqlite", func(t *testing.T) {
		t.Parallel()
		test(t, newLeaveRace(t, openScheduleChainStore(t), waits))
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
		test(t, newLeaveRace(t, st, waits))
	})
}

func newLeaveRace(t *testing.T, st namespace.Store, waits bool) leaveRace {
	t.Helper()

	states, ok := st.(maintenance.Store)
	if !ok {
		t.Fatal("the store holds no installation state")
	}

	r := leaveRace{off: leaveChain(t, st, audit.ChainOff), on: leaveChain(t, st, audit.ChainOn), states: states}
	r.off.maint = maintenanceOf(t, states, r.off.held)
	r.on.maint = maintenanceOf(t, states, r.on.held)

	createPrincipalOfKind(t, r.off, "alice", principal.KindPerson)

	if err := states.SetState(t.Context(), maintenance.StateMaintenance); err != nil {
		t.Fatalf("enter maintenance mode: %v", err)
	}

	err := audittest.StoreRecord(t.Context(), r.on.store, audit.ChainRecord{
		ChangedAt: time.Date(2026, time.October, 8, 21, 0, 0, 0, time.UTC),
		ChangedBy: "", State: audit.ChainStateOn, Pending: waits,
		EnteredMaintenance: waits, MigratingAt: time.Time{}, LogReplaced: false,
	})
	if err != nil {
		t.Fatalf("store the record: %v", err)
	}

	return r
}

// leaveChain returns the chain of one instance with setting on st. It claims no
// migration.
func leaveChain(t *testing.T, st namespace.Store, setting audit.ChainSetting) *auditChain {
	t.Helper()

	cfg := defaultSettings()
	cfg.namespaceStore = st
	cfg.auditChain = setting

	chain, err := newAuditChain(cfg, nil)
	if err != nil || chain == nil {
		t.Fatalf("new audit chain = %v, %v", chain, err)
	}

	chain.runsMigrations = false

	return chain
}

// maintenanceOf returns the maintenance service of one instance over states.
func maintenanceOf(
	t *testing.T, states maintenance.Store, hold func(ctx context.Context) (bool, error),
) *maintenance.Service {
	t.Helper()

	maint, err := maintenance.NewService(maintenance.Config{
		Store: states, Namespaces: new(namespace.Service), Stacks: new(stack.Service),
		Updates: new(stack.Updates), Workspaces: new(workspace.Service), Jobs: nil, Hold: hold,
	})
	if err != nil {
		t.Fatalf("new maintenance service: %v", err)
	}

	return maint
}

// leaveEnd is the installation state after a race, and whether a change waits or has approval.
type leaveEnd struct {
	state    maintenance.State
	waits    bool
	approved bool
}

// mustEnd checks the installation state and whether a change waits or has approval.
func (r leaveRace) mustEnd(t *testing.T, want leaveEnd) {
	t.Helper()

	got, err := r.states.GetState(t.Context())
	if err != nil {
		t.Fatalf("read the installation state: %v", err)
	}

	rec, err := r.on.store.ChainRecord(t.Context())
	if err != nil {
		t.Fatalf("read the chain record: %v", err)
	}

	if got != want.state || rec.Pending != want.waits || !rec.MigratingAt.IsZero() != want.approved {
		t.Errorf("installation state = %s with the record %+v, want %+v", got, rec, want)
	}
}

// TestLeaveKeepsMaintenanceOfAWaitThatStartsDuringIt leaves maintenance mode on
// one instance. After that instance read that no change waits, another instance
// starts with another setting, so a change waits, and a person approves it. The
// leave must not end the maintenance mode of the wait and of its migration.
func TestLeaveKeepsMaintenanceOfAWaitThatStartsDuringIt(t *testing.T) {
	t.Parallel()

	start := func(t *testing.T, r leaveRace) {
		t.Helper()

		if err := r.off.startUp(t.Context()); err != nil {
			t.Errorf("start of the other instance: %v", err)
		}
	}
	approve := func(t *testing.T, r leaveRace) {
		t.Helper()
		start(t, r)

		if err := r.off.Approve(t.Context(), approver()); err != nil {
			t.Errorf("approve: %v", err)
		}
	}

	for name, other := range map[string]func(t *testing.T, r leaveRace){"waits": start, "approved": approve} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			eachLeaveRace(t, false, func(t *testing.T, r leaveRace) {
				t.Helper()

				leaving := maintenanceOf(t, r.states, func(ctx context.Context) (bool, error) {
					held, err := r.on.held(ctx)

					other(t, r)

					return held, err
				})

				if err := leaving.Leave(t.Context()); err == nil {
					t.Error("the leave succeeded while a change waits")
				}

				r.mustEnd(t, leaveEnd{state: maintenance.StateMaintenance, waits: true, approved: name == "approved"})
			})
		})
	}
}

// leavingStore runs after when a leave ended maintenance mode, before the caller
// of the leave goes on.
type leavingStore struct {
	maintenance.Store

	after func()
}

func (s *leavingStore) LeaveMaintenance(ctx context.Context) error {
	if err := s.Store.LeaveMaintenance(ctx); err != nil {
		return fmt.Errorf("leave: %w", err)
	}

	s.after()

	return nil
}

// enterAfterLeave lets off enter maintenance mode again and store its note, just
// after a leave of on ended the mode.
func (r leaveRace) enterAfterLeave(t *testing.T) {
	t.Helper()

	r.on.maint = maintenanceOf(t, &leavingStore{Store: r.states, after: func() {
		err := r.states.SetStateIf(t.Context(), maintenance.StateNormal, maintenance.StateMaintenance)
		if err != nil {
			t.Errorf("enter for the approval: %v", err)
		}

		if err = r.off.markEnteredMaintenance(t.Context()); err != nil {
			t.Errorf("note the entry of the approval: %v", err)
		}
	}}, r.on.held)
}

// TestLostApprovalLeavesTheMaintenanceItEntered withdraws a wait on one
// instance. After the withdrawal left maintenance mode, an approval on another
// instance enters the mode again and stores its note. The approval loses. Then
// nothing waits, so the mode must end.
func TestLostApprovalLeavesTheMaintenanceItEntered(t *testing.T) {
	t.Parallel()

	eachLeaveRace(t, true, func(t *testing.T, r leaveRace) {
		t.Helper()

		old, err := r.off.store.ChainRecord(t.Context())
		if err != nil {
			t.Fatalf("read the record of the approval: %v", err)
		}

		r.enterAfterLeave(t)

		if err := r.on.startUp(t.Context()); err != nil {
			t.Fatalf("start: %v", err)
		}

		r.mustEnd(t, leaveEnd{state: maintenance.StateMaintenance, waits: false, approved: false})

		change := audit.ChainChange{At: r.off.chainNow(), By: "alice", To: audit.ChainStateOff}
		approved := chainMigration{Change: change, Started: audit.ChangeOf(old)}
		if err := r.off.commitApproval(t.Context(), approver(), approved); err == nil {
			t.Fatal("the approval won after the withdrawal")
		}

		if err := r.off.undoApprovalEntry(t.Context()); err != nil {
			t.Errorf("undo the approval: %v", err)
		}

		r.mustEnd(t, leaveEnd{state: maintenance.StateNormal, waits: false, approved: false})
	})
}

// TestEndOfAMigrationKeepsTheNoteOfALaterEntry leaves maintenance mode at the end
// of a migration on one instance. Then an approval on another instance enters the
// mode again and stores its note. The first instance must not clear that note, or
// no instance leaves the mode later.
func TestEndOfAMigrationKeepsTheNoteOfALaterEntry(t *testing.T) {
	t.Parallel()

	eachLeaveRace(t, false, func(t *testing.T, r leaveRace) {
		t.Helper()

		if err := r.on.markEnteredMaintenance(t.Context()); err != nil {
			t.Fatalf("note the entry of the migration: %v", err)
		}

		r.enterAfterLeave(t)

		if err := r.on.leaveAfterMigration(t.Context()); err != nil {
			t.Fatalf("leave after the migration: %v", err)
		}

		r.mustEnd(t, leaveEnd{state: maintenance.StateMaintenance, waits: false, approved: false})

		rec, err := r.on.store.ChainRecord(t.Context())
		if err != nil || !rec.EnteredMaintenance {
			t.Errorf("record = %+v, %v; want the note of the later entry", rec, err)
		}
	})
}
