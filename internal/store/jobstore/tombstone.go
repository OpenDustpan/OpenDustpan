package jobstore

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// TombstoneRow is the column representation of a tombstone. Both SQL adapters
// convert their generated row types to it. Namespace is the current name of the
// namespace.
type TombstoneRow struct {
	ID           string
	Namespace    string
	Tool         string
	UnitID       string
	ActorSubject string
	ActorTokenID string
	ActorJobID   string
	AuditHash    string
	ItemKeyIDs   string
	Prefixes     string
	PurgedAtMs   int64
}

// TombstoneTargetRow is the column representation of one shred target of a
// tombstone. A tombstone target keeps the text of its last error, which the
// shred operation of tombstones stores for an operator.
type TombstoneTargetRow struct {
	Ordinal     int64
	Ref         string
	State       string
	DoneAtMs    int64
	Attempts    int64
	LastTryAtMs int64
	LastError   string
}

// FromTombstoneTargetRow converts a row to a shred target of a tombstone. It
// refuses a state that this version does not know and a number that no store
// writes: a row can come from a backup, which is untrusted.
func FromTombstoneTargetRow(row TombstoneTargetRow) (history.ShredTarget, error) {
	if err := checkShredState(row.State); err != nil {
		return history.ShredTarget{}, err
	}

	if min(row.Ordinal, row.DoneAtMs, row.Attempts, row.LastTryAtMs) < 0 {
		return history.ShredTarget{}, fmt.Errorf("%w: decode shred target: a number is negative",
			history.ErrInvalidRedaction)
	}

	return history.ShredTarget{
		DoneAt:    timeOfMillis(row.DoneAtMs),
		LastTryAt: timeOfMillis(row.LastTryAtMs),
		Target:    row.Ref,
		State:     history.ShredState(row.State),
		LastError: row.LastError,
		Attempts:  int(row.Attempts),
		NextTryAt: time.Time{},
		Reason:    "",
		Failures:  0,
		Erased:    0,
		TryID:     "",
	}, nil
}

// ToTombstoneTargetRow converts the target at the position ordinal to its row.
func ToTombstoneTargetRow(ordinal int64, t history.ShredTarget) TombstoneTargetRow {
	return TombstoneTargetRow{
		Ordinal: ordinal, Ref: t.Target, State: string(t.State), DoneAtMs: millisOf(t.DoneAt),
		Attempts: int64(t.Attempts), LastTryAtMs: millisOf(t.LastTryAt), LastError: t.LastError,
	}
}

// NewTombstone returns the tombstone of the purge that e records, for the unit
// of the namespace with the ID ns. A purge shreds no item key, so the tombstone
// names none.
func NewTombstone(ns namespace.ID, unit history.Unit, e audit.Entry) (history.Tombstone, error) {
	prefix, err := UnitBlobPrefix(ns, unit)
	if err != nil {
		return history.Tombstone{}, err
	}

	return history.Tombstone{
		At: e.At, Unit: unit, ID: history.NewTombstoneID(),
		By:        history.Actor{Subject: e.Subject, TokenID: e.TokenID, JobID: e.JobID},
		AuditHash: e.Hash, ItemKeys: nil, Prefixes: []string{prefix}, Targets: nil,
	}, nil
}

// UnitBlobPrefix returns the prefix of the blob keys of the unit.
func UnitBlobPrefix(ns namespace.ID, unit history.Unit) (string, error) {
	switch unit.Tool {
	case stack.InventoryTool:
		return stack.BlobPrefix(ns, stack.ID(unit.ID))
	case workspace.InventoryTool:
		return workspace.BlobPrefix(ns, workspace.ID(unit.ID))
	default:
		return "", fmt.Errorf("%w: unknown tool %q", history.ErrInvalidTombstone, unit.Tool)
	}
}

// CheckNewTombstone checks a tombstone, the names of its backup targets and the
// fence before a store appends them.
//
// Defense in depth: the store checks the fence in the transaction, and the
// database checks the columns. This check stays so that a tombstone that
// skipped the purge cannot reach either of them.
func CheckNewTombstone(t history.Tombstone, targets []string, fence namespace.Fence) error {
	if err := t.Validate(); err != nil {
		return fmt.Errorf("append tombstone: %w", err)
	}

	if fence.Namespace != t.Unit.Namespace {
		return fmt.Errorf("append tombstone: %w", namespace.ErrFenced)
	}

	for i, name := range targets {
		if err := checkTargetName(name); err != nil {
			return fmt.Errorf("append tombstone: %w: %w", history.ErrInvalidTombstone, err)
		}

		if slices.Contains(targets[:i], name) {
			return fmt.Errorf("append tombstone: %w: target %q is named twice", history.ErrInvalidTombstone, name)
		}
	}

	return nil
}

// ToTombstoneRow converts t to its row.
func ToTombstoneRow(t history.Tombstone) (TombstoneRow, error) {
	// A nil slice would encode as null.
	keys, err := json.Marshal(append([]secret.ItemKeyID{}, t.ItemKeys...))
	if err != nil {
		return TombstoneRow{}, fmt.Errorf("encode item keys: %w", err)
	}

	prefixes, err := json.Marshal(append([]string{}, t.Prefixes...))
	if err != nil {
		return TombstoneRow{}, fmt.Errorf("encode blob key prefixes: %w", err)
	}

	return TombstoneRow{
		ID: string(t.ID), Namespace: t.Unit.Namespace.String(), Tool: t.Unit.Tool, UnitID: t.Unit.ID,
		ActorSubject: t.By.Subject, ActorTokenID: t.By.TokenID, ActorJobID: t.By.JobID, AuditHash: t.AuditHash,
		ItemKeyIDs: string(keys), Prefixes: string(prefixes), PurgedAtMs: t.At.UnixMilli(),
	}, nil
}

// FromTombstoneRow converts a row and its targets to a tombstone. It refuses a
// row that is not a valid tombstone: a row can come from a backup, which is
// untrusted, and a prefix of it names blobs to delete.
func FromTombstoneRow(row TombstoneRow, targets []history.ShredTarget) (history.Tombstone, error) {
	var (
		keys     []secret.ItemKeyID
		prefixes []string
	)

	if err := json.Unmarshal([]byte(row.ItemKeyIDs), &keys); err != nil {
		return history.Tombstone{}, fmt.Errorf("decode item keys of tombstone %s: %w", row.ID, err)
	}

	if err := json.Unmarshal([]byte(row.Prefixes), &prefixes); err != nil {
		return history.Tombstone{}, fmt.Errorf("decode blob key prefixes of tombstone %s: %w", row.ID, err)
	}

	t := history.Tombstone{
		At:        time.UnixMilli(row.PurgedAtMs).UTC(),
		Unit:      history.Unit{Namespace: namespace.Name(row.Namespace), Tool: row.Tool, ID: row.UnitID},
		ID:        history.TombstoneID(row.ID),
		By:        history.Actor{Subject: row.ActorSubject, TokenID: row.ActorTokenID, JobID: row.ActorJobID},
		AuditHash: row.AuditHash, ItemKeys: keys, Prefixes: prefixes, Targets: targets,
	}
	if err := t.Validate(); err != nil {
		return history.Tombstone{}, fmt.Errorf("decode tombstone %s: %w", row.ID, err)
	}

	return t, nil
}
