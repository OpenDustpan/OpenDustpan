package profilecarry

import (
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/history"
)

// The reasons of the audit entries.
const (
	reasonRetracted = "the revision was retracted after the backup"
	reasonDocument  = "the backup holds another document with this revision number"
)

// Change is what a swap did with one retraction of the data before it.
type Change struct {
	backup.RetractionChange

	// NamespaceID is the ID of the namespace.
	NamespaceID string
}

// Entry returns the audit entry of c for the swap of restore, at the time at,
// in the scope @server. The ID restore is empty for a swap that no restore
// operation started.
func (c Change) Entry(restore backup.RestoreID, at time.Time) audit.Entry {
	name := "restore"
	if restore != "" {
		name += " " + restore.String()
	}

	action, reason := backup.ActionKeptRevisionRetracted, reasonRetracted
	if !c.Retracted {
		action, reason = backup.ActionLeftRevisionOpen, reasonDocument
	}

	return audit.Entry{
		At:            at.UTC(),
		Namespace:     audit.ServerScope,
		Subject:       history.ServerSubject,
		IDPSubject:    "",
		TokenID:       "",
		Action:        action,
		Object:        name + " " + c.text(),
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
		ObjectID:      c.ProfileID,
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

// text returns the part of the object text of c after the name of the restore.
func (c Change) text() string {
	revision := "revision " + number(c.Revision) + " of profile " + c.Profile + " (" + c.ProfileID +
		") of namespace " + c.Namespace

	if !c.Retracted {
		return "did not retract " + revision
	}

	out := "kept " + revision + " retracted"

	if c.RevisionBefore > 0 {
		out += ", which had the number " + number(c.RevisionBefore)
	}

	out += ", replacement " + replacementText(c.Replacement)

	if c.ReplacementChanged {
		out += " in place of " + replacementText(c.ReplacementBefore)
	}

	if len(c.Tags) > 0 {
		out += ", refused tags " + strings.Join(c.Tags, ", ")
	}

	return out
}

func number(n int64) string { return strconv.FormatInt(n, 10) }

func replacementText(n int64) string {
	if n == 0 {
		return "none"
	}

	return number(n)
}
