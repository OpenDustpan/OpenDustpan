package jobstore

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/historyshredsvc"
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
	KeyBlobs     string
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
	NextTryAtMs int64
	Reason      string
	Failures    int64
	ErasedCount int64
	TryID       string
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

	for _, key := range slices.Concat(r.Blobs, r.KeyBlobs) {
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

// MaxShredErrorLength is the longest error text of a shred target of a
// tombstone, in bytes.
const MaxShredErrorLength = 4096

// CheckShredFailure checks a failed try before a store notes it. The rules of
// a failure are historyshredsvc.Failure.Validate: the reason, the time and the
// fields of a try that started. This check stays in jobstore, beside the other
// boundary checks of a record, so that every adapter applies the same rules.
func CheckShredFailure(f historyshredsvc.Failure) error {
	return f.Validate()
}

// CheckTargetRow checks a stored shred target of a redaction that comes from a
// backup, which is untrusted.
//
// Defense in depth: the database checks the kind and the state too. This check
// stays because a file can come with a schema of its own.
func CheckTargetRow(row RedactionTargetRow, kind string) error {
	if _, err := FromRedactionTargetRow(row); err != nil {
		return err
	}

	if row.Ref != history.LiveTarget {
		if err := checkTargetName(row.Ref); err != nil {
			return err
		}
	}

	switch {
	case kind != TargetKind(row.Ref):
		return fmt.Errorf("%w: the kind %q does not fit the target", history.ErrInvalidRedaction, kind)
	case min(row.Ordinal, row.DoneAtMs, row.Attempts, row.LastTryAtMs, row.NextTryAtMs, row.Failures,
		row.ErasedCount) < 0:
		return fmt.Errorf("%w: a shred target has a negative number", history.ErrInvalidRedaction)
	}

	return nil
}

// CheckTombstoneTargetRow checks a stored shred target of a tombstone that
// comes from a backup, which is untrusted. The schema does not limit the
// length of the reason in last_error, so the restore checks its size.
//
// Defense in depth: the database checks the kind and the state too. This check
// stays because a file can come with a schema of its own.
func CheckTombstoneTargetRow(row TombstoneTargetRow, kind string) error {
	if _, err := FromTombstoneTargetRow(row); err != nil {
		return err
	}

	if row.Ref != history.LiveTarget {
		if err := checkTargetName(row.Ref); err != nil {
			return err
		}
	}

	switch {
	case kind != TargetKind(row.Ref):
		return fmt.Errorf("%w: the kind %q does not fit the target", history.ErrInvalidRedaction, kind)
	case len(row.LastError) > MaxShredErrorLength:
		return fmt.Errorf(
			"%w: the error text is longer than %d bytes",
			history.ErrInvalidRedaction,
			MaxShredErrorLength,
		)
	case min(row.Ordinal, row.DoneAtMs, row.Attempts, row.LastTryAtMs) < 0:
		return fmt.Errorf("%w: a shred target has a negative number", history.ErrInvalidRedaction)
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
// each name in targets. All are pending, and their next try is due at the time at.
func PendingTargets(targets []string, at time.Time) []history.ShredTarget {
	out := make([]history.ShredTarget, 0, len(targets)+1)
	out = append(out, historyshredsvc.PendingTarget(history.LiveTarget, at))

	for _, name := range targets {
		out = append(out, historyshredsvc.PendingTarget(name, at))
	}

	return out
}

// TargetKind returns the column kind of a shred target: "live" or "backup".
func TargetKind(name string) string {
	if name == history.LiveTarget {
		return "live"
	}

	return "backup"
}

// encodeKeys returns keys as a JSON array of strings, "[]" for none.
func encodeKeys(keys []blob.Key) (string, error) {
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		out = append(out, string(key))
	}

	raw, err := json.Marshal(out)
	if err != nil {
		return "", fmt.Errorf("encode blob keys: %w", err)
	}

	return string(raw), nil
}

// decodeKeys reads a JSON array of blob keys of the redaction id. It refuses a
// key that is not valid: the database of another version is untrusted.
func decodeKeys(id, raw string) ([]blob.Key, error) {
	var keys []string
	if err := json.Unmarshal([]byte(raw), &keys); err != nil {
		return nil, fmt.Errorf("decode blob keys of redaction %s: %w", id, err)
	}

	var out []blob.Key

	for _, k := range keys {
		key, err := blob.ParseKey(k)
		if err != nil {
			return nil, fmt.Errorf("decode blob keys of redaction %s: %w", id, err)
		}

		out = append(out, key)
	}

	return out, nil
}

// ToRedactionRow converts r to its row.
func ToRedactionRow(r history.Redaction) (RedactionRow, error) {
	blobs, err := encodeKeys(r.Blobs)
	if err != nil {
		return RedactionRow{}, err
	}

	keyBlobs, err := encodeKeys(r.KeyBlobs)
	if err != nil {
		return RedactionRow{}, err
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
		BlobKeys:     blobs,
		KeyBlobs:     keyBlobs,
		RedactedAtMs: r.At.UnixMilli(),
	}, nil
}

// FromRedactionRow converts a row and its targets to a record. It refuses a
// row that holds a blob key that is not valid: the database of another version
// is untrusted.
func FromRedactionRow(row RedactionRow, targets []history.ShredTarget) (history.Redaction, error) {
	blobs, err := decodeKeys(row.ID, row.BlobKeys)
	if err != nil {
		return history.Redaction{}, err
	}

	keyBlobs, err := decodeKeys(row.ID, row.KeyBlobs)
	if err != nil {
		return history.Redaction{}, err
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
		KeyBlobs:  keyBlobs,
		Targets:   targets,
	}, nil
}

// checkShredState checks the state of a stored shred target.
func checkShredState(state string) error {
	if s := history.ShredState(state); s != history.ShredPending && s != history.ShredDone {
		return fmt.Errorf("%w: decode shred target: unknown state %q", history.ErrInvalidRedaction, state)
	}

	return nil
}

// FromRedactionTargetRow converts a row to a shred target. It refuses a state
// and a reason that this version does not know, a number that no store writes,
// and fields that contradict the state.
func FromRedactionTargetRow(row RedactionTargetRow) (history.ShredTarget, error) {
	if err := checkShredState(row.State); err != nil {
		return history.ShredTarget{}, err
	}

	state := history.ShredState(row.State)
	reason := historyshredsvc.Reason(row.Reason)
	if reason != "" && !reason.Valid() {
		return history.ShredTarget{}, fmt.Errorf("%w: decode shred target: unknown reason",
			history.ErrInvalidRedaction)
	}

	if err := checkShredCounts(row); err != nil {
		return history.ShredTarget{}, err
	}

	if err := checkShredStateFields(row, state, reason); err != nil {
		return history.ShredTarget{}, err
	}

	// A pending target with a zero next try is due at once: a requeue writes
	// it that way. A pending target with a reason always has a next try.
	out := historyshredsvc.PendingTarget(row.Ref, timeOfMillis(row.NextTryAtMs))
	out.State = state
	out.Reason = string(reason)
	out.Attempts = int(row.Attempts)
	out.Failures = int(row.Failures)
	out.Erased = int(row.ErasedCount)
	out.TryID = row.TryID
	out.DoneAt = timeOfMillis(row.DoneAtMs)
	out.LastTryAt = timeOfMillis(row.LastTryAtMs)

	return out, nil
}

// checkShredCounts refuses a negative count in a row of another version.
//
// Defense in depth: the database checks the columns too. This check stays so
// that a row of another version cannot give a negative position in the list of
// the blobs or a negative pause.
func checkShredCounts(row RedactionTargetRow) error {
	if row.Failures < 0 || row.ErasedCount < 0 || row.Attempts < 0 {
		return fmt.Errorf("%w: decode shred target: a count is out of range", history.ErrInvalidRedaction)
	}

	return nil
}

// checkShredStateFields refuses fields that contradict the state.
func checkShredStateFields(row RedactionTargetRow, state history.ShredState, reason historyshredsvc.Reason) error {
	if state == history.ShredPending {
		if row.DoneAtMs != 0 {
			return fmt.Errorf("%w: decode shred target: pending with a done time", history.ErrInvalidRedaction)
		}

		if reason != "" && row.NextTryAtMs == 0 {
			return fmt.Errorf("%w: decode shred target: pending with a reason and no next try",
				history.ErrInvalidRedaction)
		}

		return nil
	}

	if row.DoneAtMs <= 0 {
		return fmt.Errorf("%w: decode shred target: done without a time", history.ErrInvalidRedaction)
	}

	if row.NextTryAtMs != 0 || reason != "" || row.Failures != 0 || row.TryID != "" {
		return fmt.Errorf("%w: decode shred target: done with pending fields", history.ErrInvalidRedaction)
	}

	return nil
}

// ToRedactionTargetRow converts the target at the position ordinal to its row.
func ToRedactionTargetRow(ordinal int64, t history.ShredTarget) RedactionTargetRow {
	return RedactionTargetRow{
		Ordinal: ordinal, Ref: t.Target, State: string(t.State), DoneAtMs: millisOf(t.DoneAt),
		Attempts: int64(t.Attempts), LastTryAtMs: millisOf(t.LastTryAt), NextTryAtMs: millisOf(t.NextTryAt),
		Reason: t.Reason, Failures: int64(t.Failures), ErasedCount: int64(t.Erased),
		TryID: t.TryID,
	}
}

// timeOfMillis returns the time of a column, and the zero time for 0.
func timeOfMillis(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}

	return time.UnixMilli(ms).UTC()
}

// millisOf returns the column of a time, and 0 for the zero time.
func millisOf(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}

	return t.UnixMilli()
}
