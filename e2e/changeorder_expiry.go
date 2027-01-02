//go:build e2e

package e2e

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changeordersvc"
	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/changeorder"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

var errNoChangeOrderStore = errors.New("the store keeps no change orders")

// IdleChangeOrderInput names the unit and write time of a seeded idle order.
type IdleChangeOrderInput struct {
	Namespace, Tool, UnitName, UnitID string
	CreatedAt                         time.Time
}

// SeedIdleChangeOrder stores one change order with an old write time through
// the same store port that the server uses. It returns the stable order ID.
func (e *Env) SeedIdleChangeOrder(ctx context.Context, tb testing.TB, input IdleChangeOrderInput) string {
	tb.Helper()

	ns, tool, unitName, unitID, createdAt := input.Namespace, input.Tool, input.UnitName, input.UnitID, input.CreatedAt

	var id string
	e.withStore(ctx, tb, func(st namespace.Store) error {
		orders, ok := st.(changeorder.Store)
		if !ok {
			return fmt.Errorf("%w: %T", errNoChangeOrderStore, st)
		}

		storedNS, err := st.GetNamespace(ctx, namespace.Name(ns))
		if err != nil {
			return fmt.Errorf("get the namespace: %w", err)
		}
		unit, err := identity.UnitObject(tool, storedNS.Name, unitName)
		if err != nil {
			return fmt.Errorf("build the unit reference: %w", err)
		}
		unit = unit.WithUnitID(unitID)
		creator := changeorder.Actor{
			PrincipalID: "prn-e2e-changeorder-expiry", Subject: "e2e-changeorder-expiry",
			Kind: identity.KindPerson, Agent: "",
		}
		o, err := changeorder.NewOrder(changeorder.Input{
			Namespace: storedNS.Name, Title: "Idle expiry", Description: "", Creator: creator,
			Units: []identity.Object{unit},
		}, createdAt)
		if err != nil {
			return fmt.Errorf("build the change order: %w", err)
		}

		entry := audit.Entry{
			At: createdAt, Namespace: storedNS.Name, Subject: creator.Subject, IDPSubject: "", TokenID: "",
			Action: string(identity.ActionChangeOrderAuthor), Object: identity.NamespaceObject(storedNS.Name).String(),
			Version: "", ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: "", UserAgent: "",
			Channel: audit.ChannelAPI, Kind: audit.KindChange, Outcome: audit.OutcomeSuccess, RequestID: "",
			ObjectID: o.ID().String(), PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0,
			PrincipalKind: audit.PrincipalKindPerson, JobID: "", Reason: "e2e idle expiry seed", Origin: nil,
		}
		stored, err := orders.CreateChangeOrder(ctx, o, changeorder.Fenced{
			Fence: storedNS.Fence(), Entries: []audit.Entry{entry},
		})
		if err != nil {
			return fmt.Errorf("store the change order: %w", err)
		}
		id = stored.ID().String()

		return nil
	})

	return id
}

// StartChangeOrderReconcile starts one run of changeorder.reconcile through
// the durable store. The server runner executes the production kind.
func (e *Env) StartChangeOrderReconcile(ctx context.Context, tb testing.TB, key string) {
	tb.Helper()

	req := durable.StartRequest{
		Key: key, Kind: durable.Kind(changeordersvc.ReconcileName),
		Version: changeordersvc.ReconcileVersion, Input: nil,
	}
	e.withStore(ctx, tb, func(st namespace.Store) error {
		var ops durable.Store
		switch s := st.(type) {
		case *sqlite.Store:
			ops = s.DurableOperations()
		case *postgres.Store:
			ops = s.DurableOperations()
		default:
			return errNoDurableOperations
		}

		if _, _, err := ops.Start(ctx, req); err != nil {
			return fmt.Errorf("start change order reconcile: %w", err)
		}

		return nil
	})
}
