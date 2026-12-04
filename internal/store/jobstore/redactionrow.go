package jobstore

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// MaxRedactionTargetLength is the longest name of a shred target, in bytes.
const MaxRedactionTargetLength = 512

// MaxRedactionPage is the largest page of a list of redactions.
const MaxRedactionPage = 1000

// RedactionRow is the column representation of a redaction. Both SQL adapters
// convert their generated row types to it.
type RedactionRow struct {
	ID           string
	Namespace    string
	Tool         string
	UnitID       string
	Kind         string
	ItemID       string
	Cause        string
	Reason       string
	ActorSubject string
	ActorTokenID string
	ActorJobID   string
	ItemKeyID    string
	AuditHash    string
	BlobKeys     string
	RedactedAtMs int64
}

// RedactionTargetRow is the column representation of one shred target.
type RedactionTargetRow struct {
	Ordinal     int64
	Ref         string
	State       string
	DoneAtMs    int64
	Attempts    int64
	LastTryAtMs int64
	LastError   string
}

// CheckNewRedaction checks a record, the names of its backup targets and the
// fence before a store appends them. It returns an error that wraps
// history.ErrInvalidRedaction (or the error of Redaction.Validate), and
// namespace.ErrFenced when the fence names another namespace than the item.
//
// Defense in depth: the store checks the fence in the transaction, and the
// database checks the columns. This check stays so that a record that skipped
// the service cannot reach either of them.
func CheckNewRedaction(r history.Redaction, targets []string, fence namespace.Fence) error {
	if err := r.Validate(); err != nil {
		return fmt.Errorf("append redaction: %w", err)
	}

	if fence.Namespace != r.Item.Unit.Namespace {
		return fmt.Errorf("append redaction: %w", namespace.ErrFenced)
	}

	for i, name := range targets {
		if err := checkTargetName(name); err != nil {
			return fmt.Errorf("append redaction: %w", err)
		}

		if slices.Contains(targets[:i], name) {
			return fmt.Errorf("append redaction: %w: target %q is named twice", history.ErrInvalidRedaction, name)
		}
	}

	for _, key := range r.Blobs {
		if _, err := blob.ParseKey(string(key)); err != nil {
			return fmt.Errorf("append redaction: %w: %w", history.ErrInvalidRedaction, err)
		}
	}

	return nil
}

// checkTargetName checks the name of one backup target.
func checkTargetName(name string) error {
	switch {
	case name == "" || name == history.LiveTarget:
		return fmt.Errorf("%w: a backup target needs its own name", history.ErrInvalidRedaction)
	case len(name) > MaxRedactionTargetLength:
		return fmt.Errorf("%w: a target name is longer than %d bytes", history.ErrInvalidRedaction,
			MaxRedactionTargetLength)
	case strings.ContainsAny(name, "\r\n\x00"):
		return fmt.Errorf("%w: a target name holds a control character", history.ErrInvalidRedaction)
	}

	return nil
}

// CheckRedactionPage checks the size of a page.
func CheckRedactionPage(limit int) error {
	if limit < 1 || limit > MaxRedactionPage {
		return fmt.Errorf("%w: the page size %d is not from 1 to %d", history.ErrInvalidRedaction, limit,
			MaxRedactionPage)
	}

	return nil
}

// PendingTargets returns the shred targets of a new record: LiveTarget, then
// each name in targets, all pending.
func PendingTargets(targets []string) []history.ShredTarget {
	out := make([]history.ShredTarget, 0, len(targets)+1)
	out = append(out, pendingTarget(history.LiveTarget))

	for _, name := range targets {
		out = append(out, pendingTarget(name))
	}

	return out
}

func pendingTarget(name string) history.ShredTarget {
	return history.ShredTarget{
		DoneAt: time.Time{}, LastTryAt: time.Time{}, Target: name, State: history.ShredPending,
		LastError: "", Attempts: 0,
	}
}

// TargetKind returns the column kind of a shred target: "live" or "backup".
func TargetKind(name string) string {
	if name == history.LiveTarget {
		return "live"
	}

	return "backup"
}

// ToRedactionRow converts r to its row.
func ToRedactionRow(r history.Redaction) (RedactionRow, error) {
	keys := make([]string, 0, len(r.Blobs))
	for _, key := range r.Blobs {
		keys = append(keys, string(key))
	}

	raw, err := json.Marshal(keys)
	if err != nil {
		return RedactionRow{}, fmt.Errorf("encode blob keys: %w", err)
	}

	return RedactionRow{
		ID:           string(r.ID),
		Namespace:    r.Item.Unit.Namespace.String(),
		Tool:         r.Item.Unit.Tool,
		UnitID:       r.Item.Unit.ID,
		Kind:         string(r.Item.Kind),
		ItemID:       r.Item.Item,
		Cause:        string(r.Cause),
		Reason:       r.Reason,
		ActorSubject: r.By.Subject,
		ActorTokenID: r.By.TokenID,
		ActorJobID:   r.By.JobID,
		ItemKeyID:    string(r.ItemKey),
		AuditHash:    r.AuditHash,
		BlobKeys:     string(raw),
		RedactedAtMs: r.At.UnixMilli(),
	}, nil
}

// FromRedactionRow converts a row and its targets to a record. It refuses a
// row that holds a blob key that is not valid: the database of another version
// is untrusted.
func FromRedactionRow(row RedactionRow, targets []history.ShredTarget) (history.Redaction, error) {
	var keys []string
	if err := json.Unmarshal([]byte(row.BlobKeys), &keys); err != nil {
		return history.Redaction{}, fmt.Errorf("decode blob keys of redaction %s: %w", row.ID, err)
	}

	var blobs []blob.Key

	for _, k := range keys {
		key, err := blob.ParseKey(k)
		if err != nil {
			return history.Redaction{}, fmt.Errorf("decode blob keys of redaction %s: %w", row.ID, err)
		}

		blobs = append(blobs, key)
	}

	return history.Redaction{
		At: time.UnixMilli(row.RedactedAtMs).UTC(),
		Item: history.ItemRef{
			Unit: history.Unit{Namespace: namespace.Name(row.Namespace), Tool: row.Tool, ID: row.UnitID},
			Kind: secret.ItemKind(row.Kind),
			Item: row.ItemID,
		},
		ID:        history.RedactionID(row.ID),
		By:        history.Actor{Subject: row.ActorSubject, TokenID: row.ActorTokenID, JobID: row.ActorJobID},
		Reason:    row.Reason,
		Cause:     history.Cause(row.Cause),
		ItemKey:   secret.ItemKeyID(row.ItemKeyID),
		AuditHash: row.AuditHash,
		Blobs:     blobs,
		Targets:   targets,
	}, nil
}

// FromRedactionTargetRow converts a row to a shred target.
func FromRedactionTargetRow(row RedactionTargetRow) (history.ShredTarget, error) {
	state := history.ShredState(row.State)
	if state != history.ShredPending && state != history.ShredDone {
		return history.ShredTarget{}, fmt.Errorf("%w: decode shred target: unknown state %q",
			history.ErrInvalidRedaction, row.State)
	}

	out := pendingTarget(row.Ref)
	out.State = state
	out.Attempts = int(row.Attempts)
	out.LastError = row.LastError

	if row.DoneAtMs != 0 {
		out.DoneAt = time.UnixMilli(row.DoneAtMs).UTC()
	}

	if row.LastTryAtMs != 0 {
		out.LastTryAt = time.UnixMilli(row.LastTryAtMs).UTC()
	}

	return out, nil
}
