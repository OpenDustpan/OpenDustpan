package backup

// The actions of the audit entries that a restore writes for the signing keys
// of the OIDC issuer of a namespace. The server acts on its own here. Each
// entry names one namespace and the IDs of the keys, never key material.
const (
	// ActionKeptIssuerKeys is the action of the entry of a namespace whose keys
	// from before the restore replaced other keys of the backup. This includes
	// a namespace whose last key was deleted after the backup.
	ActionKeptIssuerKeys = "restore:keep-issuer-keys"
	// ActionEndedIssuerKeys is the action of the entry of a namespace that keeps
	// no key because the namespace was absent, moved or had unreadable keys.
	// The namespace gets new keys.
	ActionEndedIssuerKeys = "restore:end-issuer-keys"
	// ActionKeptIssuerKeysActive is the action of the entry of a namespace that
	// a restore into an empty installation brought back with the keys of the
	// backup. An operator must check them.
	ActionKeptIssuerKeysActive = "restore:keep-issuer-keys-active"
)

// IssuerKeyChanges is what a swap did with the signing keys of the OIDC issuer
// of the namespaces, for the answer of the restore. A key of the backup never
// signs after a swap when the data before the swap does not hold it as a key
// that signs, except in an empty installation.
type IssuerKeyChanges struct {
	// EndedKeys is the count of the keys that the backup holds with more trust
	// than they have after the swap: they are retired or deleted.
	EndedKeys int64 `json:"endedKeys"`
	// KeptKeys is the count of the keys from before the restore that the backup
	// holds in another state or not at all, and that stay.
	KeptKeys int64 `json:"keptKeys"`
	// NewKeyNamespaces is the count of the namespaces that the swap left with no
	// key that signs. Each gets new keys, and its clouds must read them.
	NewKeyNamespaces int64 `json:"newKeyNamespaces"`
	// ActiveKeys counts the active and the next keys that a restore into an
	// empty installation brought back. An empty installation cannot know which
	// of them ended after the backup. It is zero for every other restore.
	ActiveKeys int64 `json:"activeKeys"`
}

// Empty reports whether the swap changed no key and brought back none that an
// operator must check.
func (c IssuerKeyChanges) Empty() bool {
	return c == IssuerKeyChanges{EndedKeys: 0, KeptKeys: 0, NewKeyNamespaces: 0, ActiveKeys: 0}
}

// valid reports whether no count is negative.
func (c IssuerKeyChanges) valid() bool {
	return min(c.EndedKeys, c.KeptKeys, c.NewKeyNamespaces, c.ActiveKeys) >= 0
}

// warnings returns the warnings of the changes that need a person.
func (c IssuerKeyChanges) warnings() []RestoreWarningCode {
	var out []RestoreWarningCode

	if c.ActiveKeys > 0 {
		out = append(out, WarnIssuerKeysActive)
	}

	if c.NewKeyNamespaces > 0 {
		out = append(out, WarnIssuerKeysNew)
	}

	return out
}
