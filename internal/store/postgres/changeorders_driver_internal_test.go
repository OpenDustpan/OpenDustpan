package postgres

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/store/changeorderstore"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/changeorder"
)

// goodChangeOrderRow returns a stored change order row that the schema
// takes.
func goodChangeOrderRow() changeorderstore.Row {
	return changeorderstore.Row{
		ID: string(changeorder.NewID()), NamespaceName: "acme", Title: "t", Description: "",
		CreatorID: "prn-alice", CreatorSubject: "alice", CreatorKind: "person", State: "planning",
		Version: 1, Revision: 1, ClosedByID: "", ClosedBySubject: "", ClosedByKind: "", CloseReason: "",
		ClosedAtMs: nil, CreatedAtMs: 1, UpdatedAtMs: 1,
	}
}

// driverErrorCase is one write of TestChangeOrderWriteDriverErrors.
type driverErrorCase struct {
	name  string
	write func(ctx context.Context, tx changeOrderTx, nsID string) error
	want  error
}

// driverErrorCases returns the writes that the schema refuses.
func driverErrorCases() []driverErrorCase {
	unit := changeorderstore.UnitRow{UnitID: "unit-1", Tool: "pulumi", Name: "net"}

	return []driverErrorCase{
		{
			name: "check violation on insert",
			write: func(ctx context.Context, tx changeOrderTx, nsID string) error {
				r := goodChangeOrderRow()
				r.State = "merged"

				return tx.Insert(ctx, nsID, r, nil)
			},
			want: changeorder.ErrInvalid,
		},
		{
			name: "same ID two times",
			write: func(ctx context.Context, tx changeOrderTx, nsID string) error {
				r := goodChangeOrderRow()
				if err := tx.Insert(ctx, nsID, r, nil); err != nil {
					return err
				}

				return tx.Insert(ctx, nsID, r, nil)
			},
			want: changeorder.ErrConflict,
		},
		{
			name: "same unit two times",
			write: func(ctx context.Context, tx changeOrderTx, nsID string) error {
				return tx.Insert(ctx, nsID, goodChangeOrderRow(), []changeorderstore.UnitRow{unit, unit})
			},
			want: changeorder.ErrConflict,
		},
		{
			name: "check violation on the end",
			write: func(ctx context.Context, tx changeOrderTx, nsID string) error {
				r := goodChangeOrderRow()
				if err := tx.Insert(ctx, nsID, r, nil); err != nil {
					return err
				}

				r.State, r.Version = "closed", 2
				r.ClosedAtMs = new(int64(2))

				_, err := tx.UpdateEnd(ctx, r, 1)

				return err
			},
			want: changeorder.ErrInvalid,
		},
	}
}

// TestChangeOrderWriteDriverErrors writes rows that the schema refuses
// through the transaction of the adapter, past the domain checks. Each
// write gives a domain sentinel, and the driver error does not get to the
// caller.
func TestChangeOrderWriteDriverErrors(t *testing.T) {
	t.Parallel()

	for _, c := range driverErrorCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			s := openChangeOrderStore(t)
			f := makeChangeOrderNamespace(t, s, "acme")

			err := s.inFencedTx(t.Context(), f, func(q *db.Queries) error {
				tx := changeOrderTx{q: q, locked: auditlock.Tx{}, lock: false}

				nsID, err := tx.NamespaceID(t.Context(), "acme")
				if err != nil {
					return err
				}

				return c.write(t.Context(), tx, nsID)
			})
			if !errors.Is(err, c.want) {
				t.Fatalf("error %v, want %v", err, c.want)
			}

			if isUniqueViolation(err) || isCheckViolation(err) {
				t.Fatalf("error %v holds the driver error", err)
			}
		})
	}
}
