package issuercarry

import (
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/history"
)

// Change is what a swap did with signing keys of one namespace.
type Change struct {
	// Action is backup.ActionKeptIssuerKeys, backup.ActionEndedIssuerKeys or
	// backup.ActionKeptIssuerKeysActive.
	Action                 string
	NamespaceID, Namespace string
	// Keys names each key that the change is about, with its state after the
	// swap.
	Keys []Key
	// Reason says why the restore made the change.
	Reason string
}

// Entry returns the audit entry of c for the swap of restore, at the time at,
// in the scope @server. It names the IDs of the keys, never key material. The
// ID restore is empty for a swap that no restore operation started.
func (c Change) Entry(restore backup.RestoreID, at time.Time) audit.Entry {
	name := "restore"
	if restore != "" {
		name += " " + restore.String()
	}

	changes := make([]audit.Change, 0, len(c.Keys))
	for _, k := range c.Keys {
		changes = append(changes, audit.Change{Key: k.ID, Old: nil, New: string(k.State), Layer: "", TakesEffect: ""})
	}

	return audit.Entry{
		At:            at.UTC(),
		Namespace:     audit.ServerScope,
		Subject:       history.ServerSubject,
		IDPSubject:    "",
		TokenID:       "",
		Action:        c.Action,
		Object:        name + " " + c.text() + " of namespace " + c.Namespace,
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       changes,
		SourceIP:      "",
		UserAgent:     "",
		Channel:       audit.ChannelAPI,
		Kind:          audit.KindChange,
		Outcome:       audit.OutcomeSuccess,
		RequestID:     "",
		ObjectID:      c.NamespaceID,
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		PrincipalKind: "",
		JobID:         "",
		Reason:        c.Reason,
		Origin:        nil,
	}
}

// text returns the part of the object text of c between the names of the
// restore and of the namespace.
func (c Change) text() string {
	switch c.Action {
	case backup.ActionKeptIssuerKeysActive:
		return "brought back the signing keys of the OIDC issuer"
	case backup.ActionEndedIssuerKeys:
		return "ended the signing keys of the OIDC issuer"
	default:
		return "kept the previous signing key state of the OIDC issuer"
	}
}
