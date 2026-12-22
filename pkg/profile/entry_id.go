package profile

import (
	"crypto/rand"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

const (
	entryIDPrefix = "ent-"
	// blockID is the key of a login block that holds its ID.
	blockID = "id"
)

var entryIDRx = regexp.MustCompile(`^ent-[a-z2-7]{26}$`)

// EntryID is the stable ID of an entry map or of a login block. The server makes
// it at the save. It stays when the entry gets another name or another parent
// map.
type EntryID string

// newEntryID returns a new ID from at least 128 random bits.
func newEntryID() EntryID { return EntryID(entryIDPrefix + strings.ToLower(rand.Text())) }

// parseEntryID reads the ID in the node n.
func parseEntryID(n *yaml.Node) (EntryID, error) {
	if n.Kind != yaml.ScalarNode || !entryIDRx.MatchString(n.Value) {
		return "", fmt.Errorf(
			"%w: the ID of an entry is %q and 26 characters of a-z and 2-7, and only the server makes it",
			ErrInvalid,
			entryIDPrefix,
		)
	}

	return EntryID(n.Value), nil
}

// LoginBlock is one block of providers.
type LoginBlock struct {
	Name string
	// ID is empty in a document that no save of this server wrote.
	ID EntryID
	// AllowUntrustedPreviews lets the plan of an untrusted ref use the block.
	AllowUntrustedPreviews bool
}

// blockNode is one login block and the node that holds it.
type blockNode struct {
	block LoginBlock
	node  *yaml.Node
}

// collectBlocks reads the login blocks of providers. checkBlocks checked their
// form.
func (d *Document) collectBlocks(n *yaml.Node) error {
	d.blocks = nil

	if n == nil {
		return nil
	}

	for i := 0; i+1 < len(n.Content); i += pairSize {
		b := blockNode{block: LoginBlock{Name: n.Content[i].Value, ID: "", AllowUntrustedPreviews: false}, node: n.Content[i+1]}

		if idNode := mapGet(b.node, blockID); idNode != nil {
			id, err := parseEntryID(idNode)
			if err != nil {
				return fmt.Errorf("%s.%s: %w", topProviders, b.block.Name, err)
			}

			b.block.ID = id
		}

		if flag := mapGet(b.node, blockPreviews); flag != nil {
			if err := setTrue(&b.block.AllowUntrustedPreviews, blockPreviews, flag); err != nil {
				return fmt.Errorf("%s.%s: %w", topProviders, b.block.Name, err)
			}
		}

		d.blocks = append(d.blocks, b)
	}

	return nil
}

// LoginBlocks returns the blocks of providers in document order.
func (d *Document) LoginBlocks() []LoginBlock {
	out := make([]LoginBlock, 0, len(d.blocks))
	for _, b := range d.blocks {
		out = append(out, b.block)
	}

	return out
}

// identified is one place of a document that holds an ID.
type identified struct {
	at    string
	id    EntryID
	block bool
}

// identities returns each entry map and each login block that has an ID.
func (d *Document) identities() []identified {
	var out []identified

	for _, l := range d.leaves {
		if l.entry.ID != "" {
			out = append(out, identified{at: topValues + "." + l.entry.Path, id: l.entry.ID, block: false})
		}
	}

	for _, b := range d.blocks {
		if b.block.ID != "" {
			out = append(out, identified{at: topProviders + "." + b.block.Name, id: b.block.ID, block: true})
		}
	}

	return out
}

// checkUniqueIDs refuses a document that holds one ID two times.
func (d *Document) checkUniqueIDs() error {
	seen := map[EntryID]string{}

	for _, i := range d.identities() {
		if first, ok := seen[i.id]; ok {
			return fmt.Errorf("%w: %s and %s have the same ID: remove the ID of the new one", ErrInvalid, first, i.at)
		}

		seen[i.id] = i.at
	}

	return nil
}

// checkKnownIDs refuses an ID that before does not hold for the same kind of
// place. A nil before holds no ID.
func (d *Document) checkKnownIDs(before *Document) error {
	known := before.orEmpty().identities()

	for _, i := range d.identities() {
		if !slices.ContainsFunc(known, func(k identified) bool { return k.id == i.id && k.block == i.block }) {
			return fmt.Errorf("%w: %s has an ID that the revision before does not hold: remove the ID, "+
				"and the server makes one", ErrInvalid, i.at)
		}
	}

	return nil
}

// assignIDs writes an ID into each entry map and each login block that has none.
// It returns how the entries arrived.
func (d *Document) assignIDs() Arrival {
	arrived := Arrival{Plain: map[EntryID]bool{}, NoID: map[EntryID]bool{}}

	for i := range d.leaves {
		l := &d.leaves[i]
		if l.entry.ID == "" && isEntryMap(l.node) {
			l.entry.ID = newEntryID()
			d.addPair(l.node, keyID, string(l.entry.ID))
			arrived.NoID[l.entry.ID] = true
		}

		if l.entry.Secret && mapGet(l.node, keySecret) != nil {
			arrived.Plain[l.entry.ID] = true
		}
	}

	for i := range d.blocks {
		if b := &d.blocks[i]; b.block.ID == "" {
			b.block.ID = newEntryID()
			d.addPair(b.node, blockID, string(b.block.ID))
		}
	}

	return arrived
}

// addPair adds a key with a text to the map n. The document is then written again.
func (d *Document) addPair(n *yaml.Node, key, value string) {
	n.Content = append(n.Content, newNode(yaml.ScalarNode, tagStr, key), newNode(yaml.ScalarNode, tagStr, value))
	d.changed = true
}

// withoutIDs returns n with no $id at any depth. An ID says which entry it is, and
// not where a value goes, so a comparison of two documents leaves it out.
func withoutIDs(n *yaml.Node) *yaml.Node {
	if n == nil || len(n.Content) == 0 {
		return n
	}

	out := *n
	out.Content = make([]*yaml.Node, 0, len(n.Content))

	for i := 0; i < len(n.Content); i++ {
		if n.Kind == yaml.MappingNode && i%pairSize == 0 && n.Content[i].Value == keyID {
			i++

			continue
		}

		out.Content = append(out.Content, withoutIDs(n.Content[i]))
	}

	return &out
}

// withoutBlockID returns the block n of group with no ID. Only a login block has
// an ID.
func withoutBlockID(group string, n *yaml.Node) *yaml.Node {
	if group != topProviders || n == nil || n.Kind != yaml.MappingNode {
		return n
	}

	out := *n
	out.Content = nil

	for i := 0; i+1 < len(n.Content); i += pairSize {
		if n.Content[i].Value != blockID {
			out.Content = append(out.Content, n.Content[i], n.Content[i+1])
		}
	}

	return &out
}
