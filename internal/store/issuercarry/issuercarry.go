// Package issuercarry holds the rule of a restore swap for the signing keys of
// the OIDC issuer of each namespace, and the SQL text that both dialects run
// for it.
//
// The backup holds the keys of its time. A key that was retired or deleted
// after it, for example after a leak, must not sign or be trusted again. So
// the keys of the installation before the swap replace the keys of the backup,
// for each namespace that it holds. A key that the installation does not hold
// comes back deleted, and the namespace gets new keys. The one exception is an
// empty installation, which has no keys of its own: see runnercarry.Fresh.
package issuercarry

import (
	"slices"
	"strings"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/profile"
)

// The reasons of the audit entries.
const (
	reasonKept   = "the keys from before the restore replace the keys of the backup"
	reasonNoRow  = "the installation did not hold the namespace before the restore"
	reasonMoved  = "the namespace had another primary installation before the restore"
	reasonUnread = "the server could not read the keys from before the restore"
	reasonFresh  = "the installation was empty, so it cannot know which key ended after the backup"
)

// Key is one signing key with its state. It holds no key material.
type Key struct {
	ID    string
	State profile.KeyState
}

// Namespace is one namespace of the restored data, with its keys in the backup
// and in the data before the swap.
type Namespace struct {
	ID, Name string
	// Held is true when the data before the swap holds the namespace.
	Held bool
	// Moved is true when the data before the swap names another primary
	// installation for it. Two installations never sign with one key.
	Moved bool
	// Backup and Before are the keys of the backup and of the data before the
	// swap.
	Backup, Before []Key
}

// Input is what the swap reads.
type Input struct {
	Namespaces []Namespace
	// Fresh is true when the installation before the swap never held a
	// namespace.
	Fresh bool
	// Unread is true when the server could not read the keys before the swap.
	Unread bool
}

// Plan is what the swap writes.
type Plan struct {
	// Keep holds the IDs of the namespaces whose keys from before the swap
	// replace the keys of the backup, and End the IDs of the namespaces that
	// keep no key.
	Keep, End []string
	// Changes holds the records of each changed namespace, for the audit log.
	Changes []Change
	Counts  backup.IssuerKeyChanges
}

// Decide returns the plan of in.
func Decide(in Input) Plan {
	p := Plan{
		Keep: nil, End: nil, Changes: nil,
		Counts: backup.IssuerKeyChanges{EndedKeys: 0, KeptKeys: 0, NewKeyNamespaces: 0, ActiveKeys: 0},
	}

	for i := range in.Namespaces {
		n := &in.Namespaces[i]

		switch {
		case in.Fresh:
			p.fresh(n)
		case in.Unread:
			p.end(n, reasonUnread)
		case !n.Held:
			p.end(n, reasonNoRow)
		case n.Moved:
			p.end(n, reasonMoved)
		default:
			p.keep(n)
		}
	}

	return p
}

// signs reports whether a key in the state s signs now or after a rotation.
func signs(s profile.KeyState) bool {
	return s == profile.KeyActive || s == profile.KeyNext
}

// fresh leaves the keys of n as the backup holds them.
func (p *Plan) fresh(n *Namespace) {
	var active []Key

	for _, k := range n.Backup {
		if signs(k.State) {
			active = append(active, k)
		}
	}

	p.Counts.ActiveKeys += int64(len(active))
	p.change(backup.ActionKeptIssuerKeysActive, n, active, reasonFresh)
}

// end keeps no key of n.
func (p *Plan) end(n *Namespace, reason string) {
	p.End = append(p.End, n.ID)

	ended := differences(n.Backup, nil)
	if len(ended) == 0 {
		return
	}

	p.Counts.EndedKeys += int64(len(ended))
	p.Counts.NewKeyNamespaces++
	p.change(backup.ActionEndedIssuerKeys, n, ended, reason)
}

// keep replaces the keys of n with the keys from before the swap.
func (p *Plan) keep(n *Namespace) {
	p.Keep = append(p.Keep, n.ID)

	changed := differences(n.Backup, n.Before)
	if len(changed) == 0 {
		return
	}

	for _, k := range changed {
		if trust(k.State) < trust(stateOf(n.Backup, k.ID)) {
			p.Counts.EndedKeys++
		} else {
			p.Counts.KeptKeys++
		}
	}

	if !slices.ContainsFunc(n.Before, func(k Key) bool { return signs(k.State) }) {
		p.Counts.NewKeyNamespaces++
	}

	p.change(backup.ActionKeptIssuerKeys, n, changed, reasonKept)
}

// change adds the records of keys. One audit entry holds a limited number of
// changes, so a long list gets more than one record.
func (p *Plan) change(action string, n *Namespace, keys []Key, reason string) {
	for part := range slices.Chunk(keys, audit.MaxChanges) {
		p.Changes = append(p.Changes, Change{
			Action: action, NamespaceID: n.ID, Namespace: n.Name, Keys: part, Reason: reason,
		})
	}
}

// differences returns each key whose state after the swap is not its state in
// the backup, with the state after the swap, sorted by ID. A key of only one
// side counts as deleted on the other.
func differences(restored, after []Key) []Key {
	var out []Key

	for _, k := range restored {
		if state := stateOf(after, k.ID); state != k.State {
			out = append(out, Key{ID: k.ID, State: state})
		}
	}

	for _, k := range after {
		known := slices.ContainsFunc(restored, func(r Key) bool { return r.ID == k.ID })
		if !known && k.State != profile.KeyDeleted {
			out = append(out, k)
		}
	}

	slices.SortFunc(out, func(a, b Key) int { return strings.Compare(a.ID, b.ID) })

	return out
}

func stateOf(keys []Key, id string) profile.KeyState {
	for _, k := range keys {
		if k.ID == id {
			return k.State
		}
	}

	return profile.KeyDeleted
}

// trust orders the states by the trust that a key has: a key that signs, then
// a retired key, whose public part still counts, then a deleted key.
func trust(s profile.KeyState) int {
	const (
		public  = 1
		private = 2
	)

	switch {
	case signs(s):
		return private
	case s == profile.KeyRetired:
		return public
	default:
		return 0
	}
}
