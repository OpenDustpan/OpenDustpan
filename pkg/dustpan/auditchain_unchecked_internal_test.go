package dustpan

import (
	"context"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/audit/audittest"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// keptState is the state of an installation whose maintenance mode a restore
// with unchecked data keeps: the store refuses each leave that names none.
type keptState struct {
	maintenance.Store

	running bool
	called  bool
}

// LeaveMaintenance implements maintenance.Store.
func (s *keptState) LeaveMaintenance(context.Context) error {
	s.called = true

	return &maintenance.UncheckedRestoreError{Restore: "rst-aaaaaaaaaaaaaaaaaaaa", Running: s.running}
}

// TestAuditChainKeepsTheModeOfAnUncheckedRestore proves that the two automatic
// leaves of the audit chain do not open an installation whose restored data is
// unchecked. The chain ends its own part and does not fail. The note of the chain
// stays with the mode.
func TestAuditChainKeepsTheModeOfAnUncheckedRestore(t *testing.T) {
	t.Parallel()

	for name, leave := range map[string]func(*auditChain, context.Context, audit.ChainRecord) error{
		"a canceled change": func(c *auditChain, ctx context.Context, rec audit.ChainRecord) error {
			_, err := c.leaveForCancel(ctx, rec)

			return err
		},
		"the end of a migration": func(c *auditChain, ctx context.Context, _ audit.ChainRecord) error {
			return c.leaveAfterMigration(ctx)
		},
	} {
		for phase, running := range map[string]bool{"running": true, "failed": false} {
			t.Run(name+"/"+phase, func(t *testing.T) {
				t.Parallel()

				chain, state, rec := keptChain(t, running)

				if err := leave(chain, t.Context(), rec); err != nil {
					t.Fatalf("leave of the chain: %v", err)
				}

				mustKeepMode(t, chain, state)
			})
		}
	}
}

// keptChain returns a chain that entered the maintenance mode that a restore
// keeps, its store and its record.
func keptChain(t *testing.T, running bool) (*auditChain, *keptState, audit.ChainRecord) {
	t.Helper()

	chain := newTestAuditChain(t, audit.ChainOn)

	state, ok := chain.store.(maintenance.Store)
	if !ok {
		t.Fatal("chain store holds no installation state")
	}

	kept := &keptState{Store: state, running: running, called: false}
	maint, err := maintenance.NewService(maintenance.Config{
		Store: kept, Namespaces: new(namespace.Service), Stacks: new(stack.Service),
		Updates: new(stack.Updates), Workspaces: new(workspace.Service), Jobs: nil, Hold: nil,
	})
	if err != nil {
		t.Fatalf("maintenance service: %v", err)
	}

	chain.maint = maint

	if err = state.SetState(t.Context(), maintenance.StateMaintenance); err != nil {
		t.Fatalf("enter maintenance mode: %v", err)
	}

	rec := audit.ChainRecord{
		ChangedAt: time.Date(2026, time.October, 8, 21, 0, 0, 0, time.UTC),
		ChangedBy: "", State: audit.ChainStateOn, Pending: false,
		EnteredMaintenance: true, MigratingAt: time.Time{}, LogReplaced: false,
	}

	if err = audittest.StoreRecord(t.Context(), chain.store, rec); err != nil {
		t.Fatalf("save chain record: %v", err)
	}

	return chain, kept, rec
}

// mustKeepMode fails the test unless the installation is in maintenance mode and
// the chain keeps its note.
func mustKeepMode(t *testing.T, chain *auditChain, state *keptState) {
	t.Helper()

	if !state.called {
		t.Fatal("the chain never tried to leave maintenance mode")
	}

	got, err := state.GetState(t.Context())
	if err != nil || got != maintenance.StateMaintenance {
		t.Fatalf("state after the chain = %q, %v, want maintenance", got, err)
	}

	rec, err := chain.store.ChainRecord(t.Context())
	if err != nil || !rec.EnteredMaintenance {
		t.Fatalf("chain record = %+v, %v, want the maintenance note of the chain", rec, err)
	}
}
