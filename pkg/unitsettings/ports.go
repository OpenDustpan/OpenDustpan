package unitsettings

import (
	"context"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Store keeps the settings record of each unit and the unit defaults of each
// namespace. A SQL adapter serves it from the database of the namespace of the
// unit. Every write carries the fence of that namespace, and the store checks
// it in the transaction of the write. A write appends its audit entry in that
// transaction (fail closed).
//
// The store keys a record by the stable unit ID, so a rename keeps the record
// and a deleted and re-created name does not get it. The purge of a unit
// removes its record in the transaction of the purge.
//
// The store checks no grant. The caller checks the actions on the unit and on
// the connection and the pool that the settings name. The store does not check
// that the pool and the connection exist: a pool or a connection can end
// after the write, so the planner checks them again at the start of a job.
//
// When the context of a write carries an idempotency.Completion, the store
// stores the answer of the request in the transaction of the write, as its
// last step. Put passes the PutResult to the Completion, also for a write
// that changes nothing. Delete passes a Settings that holds only the unit.
// SetDefaults passes the stored NamespaceDefaults, and SetCollectionDefaults the
// Levels that it returns. A write that fails stores
// no answer. The write returns idempotency.ErrLost, and changes nothing (no
// row and no audit entry), when the pending record of the request is not in
// place.
//
// A version is a count of writes. A write names the version that the caller
// read, and 0 names a unit that has no record. The check runs in the
// transaction of the write, so two writers with one version cannot both win.
type Store interface {
	// Get returns the record of unit, the unit reference with its stable unit
	// ID. It returns ErrNotFound when the unit has no record, ErrInvalid for
	// a unit that fails Validate or for a stored record that fails Parse (the
	// caller fails closed), and ErrUnknownUnit when the unit does not exist.
	Get(ctx context.Context, unit identity.Object) (Settings, error)
	// Put stores s as the record of s.Unit and returns the stored record and
	// the levels above it, read in the same transaction. The caller computes the
	// effective value from the returned levels, so a change of the defaults, or a
	// move to another collection, between an earlier read and the write cannot
	// give a value from the old levels.
	//
	// expected is the version that the caller read: 0 creates the record and
	// fails when one exists. In one transaction it checks the fence, checks
	// that the unit exists with its stable ID and its name, checks the
	// version, runs Validate, writes the record with Version one above the
	// stored one and UpdatedAt set to e.At, reads the levels above the unit,
	// and appends the entry that ChangeEntry makes from e.
	//
	// It stores the form that Canonical gives: a directory of RootDirectory
	// is stored, compared, audited and returned as empty.
	//
	// It sets Settings.Approved to the result of Approve, with the attachments
	// that cover the unit in the same transaction.
	//
	// A write that changes no field (Equal) of a record at expected writes
	// nothing: no new version, no new time and no audit entry. The result is
	// the stored record and the levels that the write read.
	//
	// It returns:
	//   - ErrInvalid when s fails Validate, or when e fails validation or
	//     names another namespace than the unit, or when the stored defaults of
	//     a level above the unit fail Validate.
	//   - ErrUnknownUnit when the unit does not exist in its namespace, or its
	//     stable ID and its name point to different units.
	//   - ErrConflict when the stored version is not expected, or when the
	//     attachments are not the ones of the approval.
	//   - ErrOverrideForbidden when s sets an apply timing that a level
	//     above the unit forbids (CheckOverride).
	//   - namespace.ErrFenced when the fence is stale or belongs to another
	//     namespace than the unit.
	//   - namespace.ErrNotFound when the namespace of the unit has no row.
	//
	// On every error the store changes nothing.
	Put(ctx context.Context, s *Settings, expected int64, fence namespace.Fence, e audit.Entry) (PutResult, error)
	// Delete removes the record of unit and appends the entry that ResetEntry
	// makes from e. expected is the version that the caller read, and it must
	// be one or more. It returns ErrNotFound when the unit has no record,
	// ErrConflict when the stored version is not expected, ErrUnknownUnit,
	// ErrInvalid, and namespace.ErrFenced. On every error the store changes
	// nothing.
	Delete(ctx context.Context, unit identity.Object, expected int64, fence namespace.Fence, e audit.Entry) error
	// Defaults returns the unit defaults of the namespace ns. A namespace that
	// never set them gives the zero value with Version 0. It returns
	// namespace.ErrNotFound for an unknown namespace, and ErrInvalid for a
	// stored value that fails Validate.
	Defaults(ctx context.Context, ns namespace.Name) (NamespaceDefaults, error)
	// SetDefaults stores d as the unit defaults of d.Namespace and returns them, with
	// the same rules for expected, the fence and the audit entry as Put (the
	// entry is DefaultsEntry of e). It returns ErrInvalid, ErrConflict,
	// namespace.ErrNotFound and namespace.ErrFenced. A write that changes no
	// value writes nothing. The change applies to the jobs that start later.
	// It changes no record of a unit.
	SetDefaults(ctx context.Context, d NamespaceDefaults, expected int64, fence namespace.Fence,
		e audit.Entry) (NamespaceDefaults, error)
	// Levels returns the defaults above unit, the unit reference with its stable
	// unit ID: the ones of its namespace and of the collection that it is in now.
	// A unit in no collection gives the zero CollectionDefaults. It returns
	// ErrUnknownUnit and ErrInvalid as Get does.
	Levels(ctx context.Context, unit identity.Object) (Levels, error)
	// CollectionLevels returns the defaults of c, the collection reference with
	// its stable ID, and the ones of its namespace. A collection that never set
	// them has Version 0. It returns ErrUnknownCollection when no collection has
	// that name and that ID, and ErrInvalid for a reference without an ID or for a
	// stored value that fails Validate.
	CollectionLevels(ctx context.Context, c identity.Object) (Levels, error)
	// SetCollectionDefaults stores d as the defaults of d.Collection, with the same
	// rules for expected, the fence and the audit entry as Put (the entry is
	// CollectionDefaultsEntry of e). It returns the stored defaults and the ones of
	// the namespace, read in the same transaction. It returns ErrInvalid,
	// ErrUnknownCollection, ErrConflict, ErrOverrideForbidden when the namespace
	// forbids the timing (CheckCollectionOverride), and namespace.ErrFenced. A
	// write that changes no value writes nothing. It changes no record of a unit.
	// The delete of the collection removes its defaults.
	SetCollectionDefaults(ctx context.Context, d *CollectionDefaults, expected int64, fence namespace.Fence,
		e audit.Entry) (Levels, error)
}

// PutResult is the result of Store.Put: the stored record of the unit and the
// levels above it, read in the transaction of the write. A caller computes the
// effective value of the unit from these levels, so the
// value matches the record that the write stored.
type PutResult struct {
	// Settings is the stored record of the unit.
	Settings Settings
	// Levels are the defaults above the unit, read in the transaction of the
	// write.
	Levels Levels
}
