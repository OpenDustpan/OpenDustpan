package changeorderstore_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/changeorderstore"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/changeorder"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// TestCreateRefusesAnotherFenceAlone sends a create with a zero fence and
// with the fence of another namespace straight to Create, as if the adapter
// skipped changeorder.CheckWrite. Create refuses each one before it reads
// the transaction, so a nil Tx is enough.
func TestCreateRefusesAnotherFenceAlone(t *testing.T) {
	t.Parallel()

	u, err := identity.UnitObject("pulumi", "acme", "net")
	if err != nil {
		t.Fatalf("UnitObject: %v", err)
	}

	o, err := changeorder.NewOrder(changeorder.Input{
		Namespace: "acme", Title: "t", Description: "", Units: []identity.Object{u.WithUnitID("unit-1")},
		Creator: changeorder.Actor{PrincipalID: "prn-alice", Subject: "alice", Kind: identity.KindPerson, Agent: ""},
	}, time.UnixMilli(1_800_000_000_000))
	if err != nil {
		t.Fatalf("NewOrder: %v", err)
	}

	for name, f := range map[string]namespace.Fence{
		"zero fence":                 {Namespace: "", FailoverVersion: 0},
		"fence of another namespace": {Namespace: "beta", FailoverVersion: 1},
	} {
		err := changeorderstore.Create(t.Context(), noTx{t: t}, o, changeorder.Fenced{Fence: f, Entries: nil})
		if !errors.Is(err, changeorder.ErrInvalid) {
			t.Errorf("%s: Create = %v, want ErrInvalid", name, err)
		}
	}
}

// TestCheckStagedRefusesARowWithNoNamespace sends a staged row whose
// namespace the backup does not hold.
func TestCheckStagedRefusesARowWithNoNamespace(t *testing.T) {
	t.Parallel()

	rows := []changeorderstore.StagedRow{{
		ID: string(changeorder.NewID()), NamespaceName: "", Title: "t", Description: "", CreatorID: "prn-alice",
		CreatorSubject: "alice", CreatorKind: "person", State: "planning", Version: 1, Revision: 1, ClosedByID: "",
		ClosedBySubject: "", ClosedByKind: "", CloseReason: "", ClosedAtMs: nil, CreatedAtMs: 1, UpdatedAtMs: 1,
		HasNamespace: false,
	}}

	if err := changeorderstore.CheckStaged(rows, nil); !errors.Is(err, changeorder.ErrInvalid) {
		t.Fatalf("CheckStaged = %v, want ErrInvalid", err)
	}
}

// noTx is a transaction that fails the test on each call.
type noTx struct {
	t *testing.T
}

var errNoTx = errors.New("the test transaction takes no call")

func (n noTx) NamespaceID(context.Context, namespace.Name) (string, error) { return "", n.fail() }

func (n noTx) InventoryRows(context.Context, namespace.Name, string) ([]changeorderstore.InventoryRow, error) {
	return nil, n.fail()
}

func (n noTx) CountOpen(context.Context, string) (int64, error) { return 0, n.fail() }

func (n noTx) CountOpenOfUnit(context.Context, string) (int64, error) { return 0, n.fail() }

func (n noTx) Get(context.Context, string) (changeorderstore.Row, error) {
	return changeorderstore.Row{}, n.fail()
}

func (n noTx) Units(context.Context, string, int64) ([]changeorderstore.UnitRow, error) {
	return nil, n.fail()
}

func (n noTx) List(context.Context, changeorderstore.ListQuery) ([]changeorderstore.Row, error) {
	return nil, n.fail()
}

func (n noTx) Insert(context.Context, string, changeorderstore.Row, []changeorderstore.UnitRow) error {
	return n.fail()
}

func (n noTx) UpdateEnd(context.Context, changeorderstore.Row, int64) (int64, error) {
	return 0, n.fail()
}

func (n noTx) Append(context.Context, audit.Entry) error { return n.fail() }

func (n noTx) fail() error {
	n.t.Error("Create used the transaction")

	return errNoTx
}
