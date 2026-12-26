package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/quota"
	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/internal/selfservice/selfservicetest"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// requestDomain is selfservicetest.Domain over a Store. Its units are
// OpenTofu workspaces.
type requestDomain struct {
	blueprintDomain
}

// CreateUnit implements selfservicetest.Domain.
func (d requestDomain) CreateUnit(
	ctx context.Context, fence namespace.Fence, tool, name string,
) (identity.Object, error) {
	d.t.Helper()

	now := time.UnixMilli(1_700_000_000_000).UTC()
	w := workspace.Workspace{
		NamespaceID: "", CreatedAt: now, UpdatedAt: now,
		Lock:         workspace.Lock{LockedAt: time.Time{}, ID: "", Holder: "", Reason: "", TokenID: "", JobID: ""},
		LastRelease:  workspace.NoRelease(),
		ID:           workspace.ID(ident.NewID("ws-")),
		Revision:     1,
		Ref:          workspace.Ref{Namespace: fence.Namespace, Name: workspace.Name(name)},
		Overrides:    namespace.Overrides{Forced: false, Unlocked: false},
		Origin:       identity.StateOrigin{Job: "", Commit: ""},
		InCollection: false,
	}

	if err := d.s.CreateWorkspace(ctx, w, fence); err != nil {
		return identity.Object{}, fmt.Errorf("create workspace %s: %w", name, err)
	}

	u, _, err := d.Unit(ctx, fence.Namespace, tool, name)

	return u, err
}

// Operation implements selfservicetest.Domain.
func (d requestDomain) Operation(ctx context.Context, key string) (durable.Kind, bool, error) {
	d.t.Helper()

	ops, err := d.s.DurableOperations().List(ctx, durable.Filter{Kind: "", States: nil, Limit: 0})
	if err != nil {
		return "", false, fmt.Errorf("list operations: %w", err)
	}

	for i := range ops {
		if ops[i].Key == key {
			return ops[i].Kind, true, nil
		}
	}

	return "", false, nil
}

// EndOperation implements selfservicetest.Domain. The cancel of a pending
// operation ends it at once.
func (d requestDomain) EndOperation(ctx context.Context, key string, kind durable.Kind) error {
	d.t.Helper()

	op, _, err := d.s.DurableOperations().Start(ctx, durable.StartRequest{Key: key, Kind: kind, Version: 1, Input: nil})
	if err != nil {
		return fmt.Errorf("start operation %s: %w", key, err)
	}

	if err := d.s.DurableOperations().Cancel(ctx, op.ID); err != nil {
		return fmt.Errorf("cancel operation %s: %w", key, err)
	}

	return nil
}

// QuotaUsage implements selfservicetest.Domain.
func (d requestDomain) QuotaUsage(ctx context.Context, checks []quota.Check, when time.Time) ([]quota.Usage, error) {
	d.t.Helper()

	return d.s.QuotaCounter().Usage(ctx, checks, when)
}

// Unit implements selfservicetest.Domain.
func (d requestDomain) Unit(
	ctx context.Context, ns namespace.Name, tool, name string,
) (identity.Object, bool, error) {
	d.t.Helper()

	w, err := d.s.GetWorkspace(ctx, workspace.Ref{Namespace: ns, Name: workspace.Name(name)})
	if errors.Is(err, workspace.ErrNotFound) {
		return identity.Object{}, false, nil
	}

	if err != nil {
		return identity.Object{}, false, fmt.Errorf("get workspace %s: %w", name, err)
	}

	u, err := identity.UnitObject(tool, ns, name)
	if err != nil {
		return identity.Object{}, false, fmt.Errorf("unit reference: %w", err)
	}

	return u.WithUnitID(string(w.ID)), true, nil
}

// unitTxDouble is a test double of selfservice.UnitTx. It writes the row of an
// empty workspace on the transaction of the store, so a rollback of the submit
// removes the row. It also writes the inventory entry, which each tool writes
// with its own rows. It is not the adapter of a tool: it writes no blueprint of
// the unit.
type unitTxDouble struct {
	tx pgx.Tx
}

// Provision implements selfservice.UnitTx.
func (u unitTxDouble) Provision(ctx context.Context, p selfservice.Provision) (identity.Object, error) {
	o, err := identity.UnitObject(p.Tool, p.Ref.Namespace, p.Unit)
	if err != nil {
		return identity.Object{}, fmt.Errorf("%w: %w", selfservice.ErrUnitName, err)
	}

	id := ident.NewID("ws-")

	res, err := u.tx.Exec(ctx, `INSERT INTO workspaces (id, namespace, name, revision, created_at_ms, updated_at_ms)
VALUES ($1, $2, $3, 1, 0, 0) ON CONFLICT DO NOTHING`, id, p.Ref.Namespace.String(), p.Unit)
	if err != nil {
		return identity.Object{}, fmt.Errorf("insert workspace: %w", err)
	}

	if res.RowsAffected() == 0 {
		return identity.Object{}, fmt.Errorf("%w: %s exists", selfservice.ErrUnitName, p.Unit)
	}

	_, err = u.tx.Exec(
		ctx,
		`INSERT INTO inventory (namespace, tool, name, unit_id, display_name, last_changed_ms)
VALUES ($1, $2, $3, $4, $3, 0)`,
		p.Ref.Namespace.String(), p.Tool, p.Unit, id,
	)
	if err != nil {
		return identity.Object{}, fmt.Errorf("insert inventory entry: %w", err)
	}

	return o.WithUnitID(id), nil
}

func selfServiceRequestHarness(base string) selfservicetest.Factory {
	return func(t *testing.T) selfservicetest.Harness {
		t.Helper()

		s := openURL(t, isolatedURL(t, base))

		return selfservicetest.Harness{
			Requests:   s.SelfServiceRequests(func(tx pgx.Tx) selfservice.UnitTx { return unitTxDouble{tx: tx} }),
			Blueprints: s.SelfServiceBlueprints(),
			Domain:     requestDomain{blueprintDomain{t: t, s: s}},
		}
	}
}

func TestSelfServiceRequestsConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	selfservicetest.Run(t, selfServiceRequestHarness(base))
}
