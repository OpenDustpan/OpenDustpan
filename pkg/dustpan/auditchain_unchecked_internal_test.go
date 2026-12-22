package dustpan

import (
	"context"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// keptState is the state of an installation whose maintenance mode a restore
// with unchecked data keeps: the store refuses each leave that names none.
type keptState struct {
	maintenance.Store
}

// SetStateIf implements maintenance.Store.
func (keptState) SetStateIf(context.Context, maintenance.State, maintenance.State) error {
	return &maintenance.UncheckedRestoreError{Restore: "rst-aaaaaaaaaaaaaaaaaaaa"}
}

// TestAuditChainKeepsTheModeOfAnUncheckedRestore proves that the two automatic
// leaves of the audit chain do not open an installation whose restored data is
// unchecked. The chain ends its own part and does not fail, so the mode then
// belongs to the restore.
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
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			chain := newTestAuditChain(t, audit.ChainOn)

			state, ok := chain.store.(maintenance.Store)
			if !ok {
				t.Fatal("chain store holds no installation state")
			}

			maint, err := maintenance.NewService(maintenance.Config{
				Store: keptState{Store: state}, Namespaces: new(namespace.Service), Stacks: new(stack.Service),
				Updates: new(stack.Updates), Workspaces: new(workspace.Service), Hold: nil,
			})
			if err != nil {
				t.Fatalf("maintenance service: %v", err)
			}

			chain.maint = maint

			if err := state.SetState(t.Context(), maintenance.StateMaintenance); err != nil {
				t.Fatalf("enter maintenance mode: %v", err)
			}

			rec := audit.ChainRecord{
				ChangedAt: time.Now(), ChangedBy: "", State: audit.ChainStateOn, Pending: false,
				EnteredMaintenance: true, MigratingAt: time.Time{}, LogReplaced: false,
			}
			if err := chain.store.SaveChainRecord(t.Context(), rec); err != nil {
				t.Fatalf("save chain record: %v", err)
			}

			if err := leave(chain, t.Context(), rec); err != nil {
				t.Fatalf("leave of the chain: %v", err)
			}

			if got, err := state.GetState(t.Context()); err != nil || got != maintenance.StateMaintenance {
				t.Fatalf("state after the chain = %q, %v, want maintenance", got, err)
			}

			got, err := chain.store.ChainRecord(t.Context())
			if err != nil || got.EnteredMaintenance {
				t.Fatalf("chain record = %+v, %v, want no maintenance mode of the chain", got, err)
			}
		})
	}
}
