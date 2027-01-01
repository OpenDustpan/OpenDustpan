package backup

import (
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// The actions of the audit entries that a restore writes for the content that
// a person removed after the backup and that the restore removes again. The
// server acts on its own here.
const (
	// ActionPurgedAgain is the action of the entry of a stack or workspace that
	// the backup holds and that was purged after it.
	ActionPurgedAgain = "restore:purge-again"
	// ActionRedactedAgain is the action of the entry of a plan or a log version
	// that the backup holds readable and that was redacted after it.
	ActionRedactedAgain = "restore:redact-again"
	// ActionShredStopped is the action of the entry of a purge or redaction
	// record that came from a backup and that names content which this
	// installation did not remove. The record stays, and the server removes
	// nothing for it.
	ActionShredStopped = "restore:stop-shred"
)

// PurgedAgainEntry returns the audit entry of the purge that the swap of
// restore applied again to the unit, at the time at, in the scope @server. The
// entry names IDs only. The ID restore is empty for a swap that no restore
// operation started.
func PurgedAgainEntry(restore RestoreID, unit history.Unit, id history.TombstoneID, at time.Time) audit.Entry {
	return shredEntry(ActionPurgedAgain, restoreText(restore)+" purged "+unit.Tool+" unit "+unit.ID+
		" of namespace "+knownNamespace(unit.Namespace)+" again", unit.ID,
		"tombstone "+string(id)+" says that it was purged after the backup", at)
}

// RedactedAgainEntry returns the audit entry of the redaction r that the swap
// of restore applied again, at the time at, in the scope @server. The entry
// names IDs only, never the reason of the person or a text of the item.
func RedactedAgainEntry(restore RestoreID, r history.Redaction, at time.Time) audit.Entry {
	return shredEntry(ActionRedactedAgain, restoreText(restore)+" redacted "+string(r.Item.Kind)+" "+r.Item.Item+
		" of "+r.Item.Unit.Tool+" unit "+r.Item.Unit.ID+" of namespace "+knownNamespace(r.Item.Unit.Namespace)+" again",
		r.Item.Item, "redaction "+string(r.ID)+" says that it was redacted after the backup", at)
}

// ShredStoppedEntry returns the audit entry of the record, a redaction or a
// tombstone, that the swap of restore did not apply at the time at, in the
// scope @server. The entry names what the record is about, because a real purge
// or redaction deletes the record later. The item of a tombstone is empty.
func ShredStoppedEntry(restore RestoreID, record string, item history.ItemRef, at time.Time) audit.Entry {
	return stoppedEntry(restore, record, item,
		"the record comes from a backup, and this installation did not remove the content that it names", at)
}

// ShredNoTargetEntry returns the entry of a record that had no shred target
// before the swap. Nobody compared the record with the content of the
// installation, so the reason does not say who removed what. The rest is the
// same as in ShredStoppedEntry.
func ShredNoTargetEntry(restore RestoreID, record string, item history.ItemRef, at time.Time) audit.Entry {
	return stoppedEntry(restore, record, item,
		"the record has no shred target, so the server removes nothing for it", at)
}

func stoppedEntry(restore RestoreID, record string, item history.ItemRef, reason string, at time.Time) audit.Entry {
	subject := item.Unit.Tool + " unit " + item.Unit.ID + " of namespace " + knownNamespace(item.Unit.Namespace)
	if item.Item != "" {
		subject = string(item.Kind) + " " + item.Item + " of " + subject
	}

	return shredEntry(
		ActionShredStopped,
		restoreText(restore)+" stopped record "+record+" of "+subject,
		record,
		reason,
		at,
	)
}

// knownNamespace returns name when it is a valid name of a namespace, and a
// fixed text for any other name.
//
// Defense in depth: the import of a backup checks the name too. This check
// stays so that a line break or a very long name reaches no audit entry. It
// does not rely on the import, and it does not stop the restore.
func knownNamespace(name namespace.Name) string {
	if _, err := namespace.ParseName(name.String()); err != nil {
		return "(name not valid)"
	}

	return name.String()
}

// restoreText names restore in the object text of an entry.
func restoreText(restore RestoreID) string {
	if restore == "" {
		return "restore"
	}

	return "restore " + restore.String()
}

func shredEntry(action, object, objectID, reason string, at time.Time) audit.Entry {
	return audit.Entry{
		At:            at.UTC(),
		Namespace:     audit.ServerScope,
		Subject:       history.ServerSubject,
		IDPSubject:    "",
		TokenID:       "",
		Action:        action,
		Object:        object,
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "",
		UserAgent:     "",
		Channel:       audit.ChannelAPI,
		Kind:          audit.KindChange,
		Outcome:       audit.OutcomeSuccess,
		RequestID:     "",
		ObjectID:      objectID,
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		PrincipalKind: "",
		JobID:         "",
		Reason:        reason,
		Origin:        nil,
	}
}

// ShredChanges is what a swap did with the records of the purges and the
// redactions, for the answer of the restore.
type ShredChanges struct {
	// PurgedUnits is the count of the restored stacks and workspaces that the
	// swap purged again.
	PurgedUnits int64 `json:"purgedUnits"`
	// RedactedItems counts the restored file sets, plans and log versions that
	// the swap redacted again.
	RedactedItems int64 `json:"redactedItems"`
	// StoppedRecords is the count of the records of a backup that name content
	// which this installation did not remove, and of the records that had no
	// shred target already. The server removes nothing for them.
	StoppedRecords int64 `json:"stoppedRecords"`
}

// Empty reports whether the swap purged and redacted nothing again and stopped
// no record.
func (c ShredChanges) Empty() bool {
	return c == ShredChanges{PurgedUnits: 0, RedactedItems: 0, StoppedRecords: 0}
}

// valid reports whether no count is negative.
func (c ShredChanges) valid() bool {
	return min(c.PurgedUnits, c.RedactedItems, c.StoppedRecords) >= 0
}
