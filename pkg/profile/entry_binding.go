package profile

import "slices"

// arrival says how the entries of a document arrived in a request, by entry ID. Two
// stored documents have none: each secret in them is a stored secret.
type arrival struct {
	// plain are the entries that arrived as $secret. The caller knows their
	// value.
	plain map[string]bool
	// noID are the entries that arrived with no $id.
	noID map[string]bool
}

// routingDiff is what a change does to where secrets go.
type routingDiff struct {
	// changes names each block, import, export, path and entry.
	changes []string
	// missingIDs are the stored secrets of changes that arrived with no $id.
	missingIDs []string
}

// add adds each name that changes does not hold.
func (r *routingDiff) add(names ...string) {
	for _, name := range names {
		if !slices.Contains(r.changes, name) {
			r.changes = append(r.changes, name)
		}
	}
}

// stored is the identity of one stored secret: the ID of its entry, its bytes and
// its access.
type stored struct {
	at     string
	id     string
	access string
	sealed string
}

// storedSecrets returns each secret of d that has a $sealed text.
func (d *Document) storedSecrets() []stored {
	var out []stored

	for _, l := range d.leaves {
		text := mapGet(l.node, keySealed)
		if !l.entry.Secret || text == nil {
			continue
		}

		// The parser refused each text that is not canonical base64, so one
		// text is one secret.
		out = append(out, stored{
			at: topValues + "." + l.entry.Path, id: l.entry.ID, access: l.entry.Access, sealed: text.Value,
		})
	}

	return out
}

// unboundSecrets returns each stored secret of after that before does not hold
// with the same entry ID, bytes and access. An entry with no ID is never the same
// entry.
func unboundSecrets(before, after *Document, arrived arrival) []stored {
	held := before.storedSecrets()

	var out []stored

	for _, s := range after.storedSecrets() {
		if arrived.plain[s.id] {
			continue
		}

		same := func(h stored) bool {
			return s.id != "" && h.id == s.id && h.access == s.access && h.sealed == s.sealed
		}
		if !slices.ContainsFunc(held, same) {
			out = append(out, s)
		}
	}

	return out
}

// movedBlockIDs returns each login block of after whose ID belonged to a block
// with another name and another text.
func movedBlockIDs(before, after *Document) []string {
	var out []string

	for _, a := range after.blocks {
		b, ok := before.blockByID(a.entry.ID)
		if ok && a.entry.Path != b.entry.Path && !sameBlock(a, b) {
			out = append(out, topProviders+"."+a.entry.Path)
		}
	}

	return out
}

// blockByID returns the login block with the ID id. No block has an empty ID.
func (d *Document) blockByID(id string) (blockNode, bool) {
	n := slices.IndexFunc(d.blocks, func(b blockNode) bool { return id != "" && b.entry.ID == id })
	if n < 0 {
		return blockNode{entry: newEntry(""), node: nil}, false
	}

	return d.blocks[n], true
}

// sameBlock reports whether two login blocks have the same text without their IDs.
func sameBlock(a, b blockNode) bool {
	sums := newDigests(true)

	return sums.of(withoutBlockID(topProviders, a.node)) == sums.of(withoutBlockID(topProviders, b.node))
}
