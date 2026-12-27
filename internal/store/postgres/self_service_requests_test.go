package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/quota"
	"opendustpan.org/opendustpan/internal/selfservice/selfservicetest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
	"opendustpan.org/opendustpan/pkg/workspace/workspacetest"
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

// lifecycleEntry returns the entry of action on the unit u.
func lifecycleEntry(fence namespace.Fence, action string, u identity.Object) audit.Entry {
	var e audit.Entry

	e.At, e.Namespace, e.Subject = time.UnixMilli(1_700_000_000_000).UTC(), fence.Namespace, "alice"
	e.Action, e.Object, e.ObjectID = action, u.String(), u.UnitID()
	e.Channel, e.Kind, e.Outcome = audit.ChannelAPI, audit.KindChange, audit.OutcomeSuccess

	return e
}

// RestoreUnit implements selfservicetest.Domain.
func (d requestDomain) RestoreUnit(ctx context.Context, fence namespace.Fence, u identity.Object) error {
	d.t.Helper()

	_, err := d.s.RestoreWorkspace(
		ctx, workspace.ID(u.UnitID()), "", fence, lifecycleEntry(fence, "unit:restore", u),
	)

	return err
}

// DeleteUnit implements selfservicetest.Domain.
func (d requestDomain) DeleteUnit(ctx context.Context, fence namespace.Fence, u identity.Object) error {
	d.t.Helper()

	return workspacetest.ForceDelete(
		ctx,
		d.s,
		workspace.Ref{Namespace: fence.Namespace, Name: workspace.Name(u.UnitName())},
		fence,
		inventory.Deletion{
			Entry:      lifecycleEntry(fence, "unit:delete", u),
			PurgeAfter: time.UnixMilli(4_000_000_000_000).UTC(),
		},
	)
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

// CreateCollection implements selfservicetest.Domain.
func (d requestDomain) CreateCollection(
	ctx context.Context, fence namespace.Fence, name collection.Name,
) (string, error) {
	d.t.Helper()

	c := collection.Collection{
		CreatedAt: time.UnixMilli(1_700_000_000_000).UTC(), ID: ident.NewID("col-"),
		Ref: collection.Ref{Namespace: fence.Namespace, Name: name},
	}

	var e audit.Entry

	e.At, e.Namespace, e.Subject = c.CreatedAt, fence.Namespace, "platform"
	e.Action, e.Object = "collection:create", fence.Namespace.String()+"/"+name.String()
	e.Channel, e.Kind, e.Outcome = audit.ChannelAPI, audit.KindChange, audit.OutcomeSuccess

	if err := d.s.CreateCollection(ctx, c, fence, e); err != nil {
		return "", fmt.Errorf("create collection %s: %w", name, err)
	}

	return c.ID, nil
}

func selfServiceRequestHarness(base string) selfservicetest.Factory {
	return func(t *testing.T) selfservicetest.Harness {
		t.Helper()

		s := openURL(t, isolatedURL(t, base))

		return selfservicetest.Harness{
			Requests:   s.SelfServiceRequests(nil),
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
