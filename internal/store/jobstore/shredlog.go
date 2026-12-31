package jobstore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"opendustpan.org/opendustpan/internal/historyshredsvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// ShredTx is the part of a write transaction that the tries of the shred
// operation use. The transaction checked the fence.
type ShredTx interface {
	// ShredTarget returns the row of the target called target of the record id,
	// and the column of the key blobs of the record. No other try and no
	// requeue in the namespace changes them until the transaction ends. It returns
	// history.ErrRedactionNotFound when the namespace ns has no such record, and
	// history.ErrTargetNotFound when the record has no such target.
	ShredTarget(
		ctx context.Context, ns namespace.Name, id history.RedactionID, target string,
	) (RedactionTargetRow, string, error)
	// UpdateShredTarget writes each column of row but its position and its name.
	// It returns an error when no row changed.
	UpdateShredTarget(ctx context.Context, id history.RedactionID, row RedactionTargetRow) error
	// UpdateKeyBlobs writes the column of the key blobs of the record id of the
	// namespace ns. It returns an error when no row changed, including a record
	// of another namespace.
	UpdateKeyBlobs(ctx context.Context, ns namespace.Name, id history.RedactionID, keys string) error
	// AppendAuditEntry appends e to the audit chain of its namespace and returns
	// the stored entry, with its hash.
	AppendAuditEntry(ctx context.Context, e audit.Entry) (audit.Entry, error)
}

// ErrShredNotStored reports an update of a shred target or of its record that
// changed no row. The transaction then ends with no change.
var ErrShredNotStored = errors.New("the try of a shred target was not stored")

// CheckShredEntry returns e with the time at, for the audit entry of a try. It
// returns audit.ErrInvalidEntry for an entry that is not valid or that names
// another namespace than the fence.
//
// Defense in depth: the caller makes the entry from the record that it read.
// This check stays so that a try never writes to the audit log of another
// namespace.
func CheckShredEntry(e audit.Entry, at time.Time, fence namespace.Fence) (audit.Entry, error) {
	e.At = at

	if err := e.Validate(); err != nil {
		return audit.Entry{}, fmt.Errorf("audit entry of a shred: %w", err)
	}

	if e.Namespace != fence.Namespace {
		return audit.Entry{}, fmt.Errorf("%w: the audit entry names another namespace than the fence",
			audit.ErrInvalidEntry)
	}

	return e, nil
}

// StartShred is the transaction of historyshredsvc.Log.StartShred. The caller
// checked s and e.
func StartShred(
	ctx context.Context, tx ShredTx, s historyshredsvc.Start, e audit.Entry, ns namespace.Name,
) (historyshredsvc.Try, error) {
	row, stored, err := tx.ShredTarget(ctx, ns, s.ID, s.Target)
	if err != nil {
		return historyshredsvc.Try{}, err
	}

	target, err := FromRedactionTargetRow(row)
	if err != nil {
		return historyshredsvc.Try{}, err
	}

	next, try, err := historyshredsvc.StartTry(target, s.At, s.TryID)
	if err != nil {
		return historyshredsvc.Try{}, err
	}

	if err := addKeyBlobs(ctx, tx, ns, s, stored); err != nil {
		return historyshredsvc.Try{}, err
	}

	if err := saveShred(ctx, tx, s.ID, ToRedactionTargetRow(row.Ordinal, next), e); err != nil {
		return historyshredsvc.Try{}, err
	}

	return try, nil
}

// addKeyBlobs adds each key of s that the column stored does not hold, in key
// order.
func addKeyBlobs(
	ctx context.Context, tx ShredTx, ns namespace.Name, s historyshredsvc.Start, stored string,
) error {
	keys, err := decodeKeys(string(s.ID), stored)
	if err != nil {
		return err
	}

	before := slices.Clone(keys)

	for _, key := range s.KeyBlobs {
		if !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}

	if slices.Equal(keys, before) {
		return nil
	}

	slices.Sort(keys)

	raw, err := encodeKeys(keys)
	if err != nil {
		return err
	}

	return tx.UpdateKeyBlobs(ctx, ns, s.ID, raw)
}

// FinishShred is the transaction of historyshredsvc.Log.FinishShred. The caller
// checked f and e.
func FinishShred(ctx context.Context, tx ShredTx, f historyshredsvc.Finish, e audit.Entry, ns namespace.Name) error {
	return changeShred(ctx, tx, shredRef{id: f.ID, target: f.Target, ns: ns}, e,
		func(t history.ShredTarget) (history.ShredTarget, bool, error) {
			return historyshredsvc.FinishTry(t, f.TryID, f.At)
		})
}

// NoteShredFailure is the transaction of historyshredsvc.Log.NoteShredFailure.
// The caller checked f and e.
func NoteShredFailure(
	ctx context.Context, tx ShredTx, f historyshredsvc.Failure, e audit.Entry, ns namespace.Name,
) error {
	return changeShred(ctx, tx, shredRef{id: f.ID, target: f.Target, ns: ns}, e,
		func(t history.ShredTarget) (history.ShredTarget, bool, error) { return historyshredsvc.FailTry(t, f) })
}

// shredRef names one target of one record of the namespace ns.
type shredRef struct {
	id     history.RedactionID
	target string
	ns     namespace.Name
}

// changeShred stores the result of change on one target, and the audit entry e
// when change asks for it. A change that asks for no entry and changes no
// field writes nothing: for example a finish or a failure on a done target.
func changeShred(
	ctx context.Context, tx ShredTx, ref shredRef, e audit.Entry,
	change func(history.ShredTarget) (history.ShredTarget, bool, error),
) error {
	row, _, err := tx.ShredTarget(ctx, ref.ns, ref.id, ref.target)
	if err != nil {
		return err
	}

	target, err := FromRedactionTargetRow(row)
	if err != nil {
		return err
	}

	next, audited, err := change(target)
	if err != nil {
		return fmt.Errorf("redaction %s: %w", ref.id, err)
	}

	if !audited {
		if next == target {
			return nil
		}

		return tx.UpdateShredTarget(ctx, ref.id, ToRedactionTargetRow(row.Ordinal, next))
	}

	return saveShred(ctx, tx, ref.id, ToRedactionTargetRow(row.Ordinal, next), e)
}

// saveShred stores the target row and the audit entry e.
func saveShred(
	ctx context.Context, tx ShredTx, id history.RedactionID, row RedactionTargetRow, e audit.Entry,
) error {
	if err := tx.UpdateShredTarget(ctx, id, row); err != nil {
		return err
	}

	if _, err := tx.AppendAuditEntry(ctx, e); err != nil {
		return fmt.Errorf("append audit entry of a shred: %w", err)
	}

	return nil
}
