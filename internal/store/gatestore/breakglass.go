package gatestore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// The break-glass passes are rows of the namespace of their unit. The issue
// writes the row and its audit entry in one transaction. The use marks the
// row used, stores the decision record and appends the audit entry of the
// use in one transaction.

var _ gate.BreakGlassStore = (*Store)(nil)

// errPassNoCheck is the refusal of a use with no check of the pass.
var errPassNoCheck = errors.New("a use of a break-glass pass needs a check of the pass")

// IssueBreakGlassPass implements gate.BreakGlassStore.
func (s *Store) IssueBreakGlassPass(
	ctx context.Context, pass gate.BreakGlassPass, fence namespace.Fence, e audit.Entry,
) error {
	// Defense in depth: only the constructors of package gate make a valid
	// pass, and the service builds the pass with one. This check stays so
	// that a zero pass never becomes a row.
	if !pass.Valid() {
		return fmt.Errorf("%w: a break-glass pass that no constructor made", gate.ErrInvalid)
	}

	key := pass.Key()
	ns := key.Namespace

	if err := checkFenceOf(ns, fence); err != nil {
		return err
	}

	// Defense in depth: the transaction refuses an entry of another
	// namespace than the fence too. This check stays so that the entry of an
	// issue always names the namespace of its pass.
	if e.Namespace != ns {
		return fmt.Errorf("%w: the entry of the issue names %q, the pass is of %q", gate.ErrInvalid, e.Namespace, ns)
	}

	row := PassRow{
		ID: pass.ID(), Holder: key.Holder, UnitID: key.UnitID, Kind: string(key.Kind),
		Record: string(pass.Record()), Reason: pass.Reason(), IssuedAtMs: pass.IssuedAt().UnixMilli(),
		FinalGates: pass.FinalGates(), Unanswered: pass.UnansweredGates(),
	}

	return s.run.Write(ctx, gate.NamespaceScope(ns), fence, e, func(tx Tx) (any, error) {
		if err := checkPassRecord(ctx, tx, ns, pass); err != nil {
			return nil, err
		}

		inserted, err := tx.InsertPass(ctx, ns, row)
		if err != nil {
			return nil, err
		}

		if !inserted {
			return nil, fmt.Errorf("%w: record %s", gate.ErrPassIssued, row.Record)
		}

		return pass, nil
	})
}

// checkPassRecord returns nil when ns holds the decision record of pass and the
// record is not too old for a pass.
//
// Defense in depth: the service reads the record and checks its age too. This
// check stays so that a caller that skips the check of the service gets no pass.
// It compares with the time of issue of the pass. A caller that sets this time
// back gets a pass that expires earlier by the same time.
func checkPassRecord(ctx context.Context, tx Tx, ns namespace.Name, pass gate.BreakGlassPass) error {
	body, ok, err := tx.Record(ctx, ns, string(pass.Record()))
	if err != nil {
		return err
	}

	if !ok {
		return fmt.Errorf("%w: record %s", gate.ErrNotFound, pass.Record())
	}

	rec, err := decodeRecord(body)
	if err != nil {
		return fmt.Errorf("%w: %w", gate.ErrUnavailable, err)
	}

	return gate.CheckBreakGlassRecordAge(rec, pass.IssuedAt())
}

// UseBreakGlassPass implements gate.BreakGlassStore.
func (s *Store) UseBreakGlassPass(
	ctx context.Context, key gate.BreakGlassKey, rec gate.Record, fence namespace.Fence,
	check func(gate.BreakGlassPass) error,
) (gate.BreakGlassPass, error) {
	// Defense in depth: the service parses the pass ID at the boundary, and
	// the statement reads it by a placeholder. This check stays so that a
	// new caller cannot send other text to the statement.
	if err := gate.CheckPassID(rec.BreakGlass); err != nil {
		return gate.BreakGlassPass{}, err
	}

	if check == nil {
		return gate.BreakGlassPass{}, fmt.Errorf("%w: %w", gate.ErrInvalid, errPassNoCheck)
	}

	ns := rec.Namespace
	if ns == audit.ServerScope || ns != key.Namespace {
		return gate.BreakGlassPass{}, fmt.Errorf(
			"%w: the record of a use is a record of the namespace of the key", gate.ErrInvalid,
		)
	}

	if err := checkRecord(rec, fence); err != nil {
		return gate.BreakGlassPass{}, err
	}

	row, err := recordRow(rec, "")
	if err != nil {
		return gate.BreakGlassPass{}, err
	}

	use := PassUse{
		ID: rec.BreakGlass, Holder: key.Holder, UnitID: key.UnitID, Kind: string(key.Kind),
		AtMs: rec.At.UnixMilli(), Record: string(rec.ID),
	}

	var pass gate.BreakGlassPass

	err = s.run.Write(ctx, gate.NamespaceScope(ns), fence, gate.BreakGlassUseEntry(rec, key), func(tx Tx) (any, error) {
		found, ok, useErr := tx.UsePass(ctx, ns, use)
		if useErr != nil {
			return nil, useErr
		}

		if !ok {
			return nil, fmt.Errorf("%w: no valid break-glass pass", gate.ErrNotFound)
		}

		loaded, loadErr := loadPass(ns, &found)
		if loadErr != nil {
			return nil, loadErr
		}

		if checkErr := check(loaded); checkErr != nil {
			return nil, checkErr
		}

		pass = loaded

		return nil, insertRecord(ctx, tx, ns, row)
	})
	if err != nil {
		return gate.BreakGlassPass{}, err
	}

	return pass, nil
}

// loadPass returns the pass of a stored row of ns. A row that is not a valid
// pass is gate.ErrUnavailable, so that it passes nothing.
func loadPass(ns namespace.Name, row *PassRow) (gate.BreakGlassPass, error) {
	key := gate.BreakGlassKey{
		Holder: row.Holder, Namespace: ns, UnitID: row.UnitID, Kind: gate.OperationKind(row.Kind),
	}

	pass, err := gate.LoadBreakGlassPass(
		row.ID, row.Reason, key, gate.RecordID(row.Record), time.UnixMilli(row.IssuedAtMs).UTC(),
	)
	if err != nil {
		return gate.BreakGlassPass{}, fmt.Errorf(
			"%w: a stored break-glass pass is not valid: %w", gate.ErrUnavailable, err,
		)
	}

	if row.FinalGates {
		pass = pass.WithFinalGates()
	}

	if row.Unanswered {
		pass = pass.WithUnansweredGates()
	}

	return pass, nil
}
