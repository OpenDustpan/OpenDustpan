package profile

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"opendustpan.org/opendustpan/internal/execution"
	"opendustpan.org/opendustpan/internal/ident"
)

// Keys of an entry (a map whose keys start with "$").
const (
	keyValue       = "$value"
	keySecret      = "$secret"
	keySealed      = "$sealed"
	keyFinal       = "$final"
	keyType        = "$type"
	keyDescription = "$description"
	keyNeverStore  = "$neverStore"
	keyID          = "$id"
	keyEntryAccess = "$access"
)

// Top-level keys of a document.
const (
	topSchemaVersion = "schemaVersion"
	topDescription   = "description"
	topImports       = "imports"
	topProviders     = "providers"
	topRotators      = "rotators"
	topValues        = "values"
	topExports       = "exports"
	topChecks        = "checks"
	topExecution     = "execution"
)

// YAML tags of the nodes that this package makes.
const (
	tagStr  = "!!str"
	tagNull = "!!null"
	tagMap  = "!!map"
	tagBool = "!!bool"
)

const (
	maxChecks = 32
	pairSize  = 2
)

// Entry is one leaf of the values of a document: a plain value or an entry
// map. A secret entry holds no value here.
type Entry struct {
	// Path joins the keys with ".". A "." or "\" in a key is written with a
	// leading "\".
	Path string
	// ID is the stable ID of an entry map. A plain value with no entry map has
	// none.
	ID string
	// Access says which jobs get a static secret. It is empty when the entry has
	// no $access. In a View, it is also the access of a value of an expression.
	Access string
	// AllowUntrustedPreviews gives a read secret to the plan of an untrusted ref.
	AllowUntrustedPreviews bool
	// AllowReviewUnitApplies gives a write secret to the applies of a review unit.
	AllowReviewUnitApplies bool

	Secret      bool
	Final       bool
	NeverStore  bool
	Description string
	// Kind is the kind of $type, or empty.
	Kind string
	// Value is the plain value of a non-secret entry.
	Value any
}

// Secret is one secret leaf of a document. Plain is set for $secret, and
// Sealed for $sealed.
type Secret struct {
	Path   string
	Plain  string
	Sealed []byte
}

// Document is a parsed and checked document.
type Document struct {
	// head is the node above root. It holds the first and the last comment.
	head   *yaml.Node
	root   *yaml.Node
	text   []byte
	leaves []leafNode
	blocks []blockNode
	// changed reports that the tree is not the text.
	changed bool
	// index finds a path under values.
	index nodeIndex
}

// leafNode is one leaf of values and the node that holds it.
type leafNode struct {
	entry Entry
	node  *yaml.Node
}

// ParseDocument parses text and checks the rules of the document format that
// need no provider and no other profile. It returns ErrInvalid for a bad
// document, ErrSchemaVersion for a higher schemaVersion, and ErrLimit for a
// document above a limit.
func ParseDocument(text []byte) (*Document, error) {
	if len(text) > MaxDocumentBytes {
		return nil, fmt.Errorf("%w: document has %d bytes, the limit is %d", ErrLimit, len(text), MaxDocumentBytes)
	}

	if !utf8.Valid(text) {
		return nil, fmt.Errorf("%w: document is not valid UTF-8", ErrInvalid)
	}

	head, err := decodeHead(text)
	if err != nil {
		return nil, err
	}

	d := &Document{
		head:    head,
		root:    head.Content[0],
		text:    slices.Clone(text),
		leaves:  nil,
		blocks:  nil,
		changed: false,
		index:   nodeIndex{},
	}
	if checkErr := d.check(); checkErr != nil {
		return nil, checkErr
	}

	d.index.add(mapGet(d.root, topValues))

	return d, nil
}

// decodeHead reads the one YAML document of text. Its content is one map.
func decodeHead(text []byte) (*yaml.Node, error) {
	dec := yaml.NewDecoder(bytes.NewReader(text))

	var doc yaml.Node

	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("%w: document is empty", ErrInvalid)
		}

		return nil, fmt.Errorf("%w: document is not valid YAML: %s", ErrInvalid, ident.Brief(err))
	}

	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: document holds more than one YAML document", ErrInvalid)
	}

	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%w: document must be a map", ErrInvalid)
	}

	return &doc, nil
}

// Text returns the document text as parsed.
func (d *Document) Text() []byte { return d.text }

// Entries returns each leaf of values in document order. A secret entry
// holds no value. It never fails: ParseDocument checked the tree.
func (d *Document) Entries() []Entry {
	out := make([]Entry, 0, len(d.leaves))
	for _, l := range d.leaves {
		out = append(out, l.entry)
	}

	return out
}

// Secrets returns the secret leaves of values, in document order. It returns
// ErrInvalid for a $sealed value that is not base64.
func (d *Document) Secrets() ([]Secret, error) {
	var out []Secret

	var firstErr error

	for _, n := range d.secretNodes() {
		path, node := n.path, n.node

		if v := mapGet(node, keySecret); v != nil {
			out = append(out, Secret{Path: path, Plain: v.Value, Sealed: nil})

			continue
		}

		raw, err := decodeSealed(mapGet(node, keySealed))
		if err != nil && firstErr == nil {
			firstErr = fmt.Errorf("%w: %s: %s is not base64", ErrInvalid, pathText(path), keySealed)
		}

		out = append(out, Secret{Path: path, Plain: "", Sealed: raw})
	}

	return out, firstErr
}

// decodeSealed decodes the base64 text of a $sealed node.
func decodeSealed(n *yaml.Node) ([]byte, error) {
	if n == nil {
		return nil, fmt.Errorf("%w: %s is missing", ErrInvalid, keySealed)
	}

	// Only the canonical text counts, so one secret has one text: the decoder
	// ignores line ends, and accepts padding bits that are not zero.
	raw, err := base64.StdEncoding.DecodeString(n.Value)
	if err != nil || base64.StdEncoding.EncodeToString(raw) != n.Value {
		return nil, fmt.Errorf("%w: %s is not base64", ErrInvalid, keySealed)
	}

	return raw, nil
}

// Seal replaces each $secret by $sealed. seal turns the plain texts into
// ciphertexts, one for each text, in order. It returns the text to store.
// A document with no $secret and no new ID is returned as written. Otherwise the
// document is written again from its tree: comments and the order of keys stay, and
// spacing may change.
func (d *Document) Seal(seal func(plain [][]byte) ([][]byte, error)) ([]byte, error) {
	var nodes []*yaml.Node

	for _, n := range d.secretNodes() {
		if mapGet(n.node, keySecret) != nil {
			nodes = append(nodes, n.node)
		}
	}

	if len(nodes) == 0 {
		return d.storedText()
	}

	plain := make([][]byte, len(nodes))
	for i, n := range nodes {
		v := mapGet(n, keySecret)
		if v == nil {
			return nil, fmt.Errorf("%w: %s is missing", ErrInvalid, keySecret)
		}

		plain[i] = []byte(v.Value)
	}

	sealed, err := seal(plain)
	if err != nil {
		return nil, err
	}

	if len(sealed) != len(nodes) {
		return nil, fmt.Errorf("%w: sealer returned %d values for %d secrets", ErrInvalid, len(sealed), len(nodes))
	}

	for i, n := range nodes {
		for j := 0; j < len(n.Content); j += pairSize {
			if n.Content[j].Value == keySecret {
				n.Content[j].Value = keySealed
				old := n.Content[j+1]
				old.Kind, old.Style, old.Tag = yaml.ScalarNode, 0, tagStr
				old.Value = base64.StdEncoding.EncodeToString(sealed[i])
			}
		}
	}

	return d.encode()
}

// ExecutionText returns the execution block of the document as YAML text without the key
// execution, and false for a document with none. It is the text that the size limit of the block
// counts.
func (d *Document) ExecutionText() ([]byte, bool, error) {
	n := mapGet(d.root, topExecution)
	if n == nil {
		return nil, false, nil
	}

	text, err := execution.Encode(n)
	if err != nil {
		return nil, false, fmt.Errorf("%w: the execution block cannot be encoded", ErrInvalid)
	}

	return text, true, nil
}

// storedText returns the text as written, or the text of the tree when the tree
// has changed.
func (d *Document) storedText() ([]byte, error) {
	if d.changed {
		return d.encode()
	}

	return d.text, nil
}

// RoutingChanges returns what a change from before to after changes in where
// a block sends secrets: a difference in a block of providers or rotators,
// in imports, in exports, in execution, or in a path that a block reads. A new
// command can send the secrets of its job to another place. It works on the
// syntax of the two documents. It errs on the side of reporting too much: a
// computed index counts as a read of the whole subtree. A nil before is an
// empty document. Each item names the block, the import or the path. The IDs of
// entries and of login blocks are no part of the comparison.
//
// Two more things are routing changes: a stored secret that before does not hold
// with the same entry ID, bytes and access, and a login block with the ID of
// another block.
//
// The function reads is the method Reads of the Evaluator that computes the
// expressions of an open. An expression that it refuses counts as a read of all
// values.
func RoutingChanges(before, after *Document, reads func(source string) ([][]string, error)) []string {
	return diffRouting(before, after, arrival{plain: nil, noID: nil}, readOnce(reads)).changes
}

// diffRouting is RoutingChanges for a document that arrived in a request, where a
// $secret is no stored secret.
func diffRouting(before, after *Document, arrived arrival, reads readsOf) routingDiff {
	b, a := before.orEmpty(), after.orEmpty()
	sums := newDigests(true)

	var out []string

	for _, key := range []string{topImports, topExports, topExecution} {
		if sums.of(mapGet(b.root, key)) != sums.of(mapGet(a.root, key)) {
			out = append(out, key)
		}
	}

	for _, group := range []string{topProviders, topRotators} {
		out = append(out, blockChanges(b, a, group, sums)...)
	}

	tainted := map[string][]string{}

	// A value that an export reads goes to the job proxy, to a file, to an
	// environment variable or to the configuration of a tool. A change of
	// such a value changes where a secret goes.
	for _, doc := range []*Document{b, a} {
		readers := append(routedExports(doc), mapGet(doc.root, topProviders), mapGet(doc.root, topRotators))
		maps.Copy(tainted, doc.taint(reads, readers...))
	}

	diff := routingDiff{changes: append(out, changedReads(b, a, tainted, sums)...), missingIDs: nil}
	diff.add(movedBlockIDs(b, a)...)

	for _, s := range unboundSecrets(b, a, arrived) {
		diff.add(s.at)

		if arrived.noID[s.id] {
			diff.missingIDs = append(diff.missingIDs, s.at)
		}
	}

	return diff
}

// changedReads returns the paths of reads whose value differs between the two
// documents, and the expressions among them that have another order. The open
// computes the expressions in document order: an expression that reads a later one
// gets the value of an import, so the order is a part of the value.
func changedReads(b, a *Document, reads map[string][]string, sums nodeDigests) []string {
	var out []string

	for _, k := range slices.Sorted(maps.Keys(reads)) {
		p := reads[k]
		// The same text at another depth is another value: "db: x" and
		// "db: { host: x }" give one node for the path db.host.
		was, wasDepth := b.resolve(p)
		is, isDepth := a.resolve(p)

		if wasDepth != isDepth || sums.of(was) != sums.of(is) {
			out = append(out, topValues+joinSegments(p))
		}
	}

	before, after := b.expressionOrder(reads), a.expressionOrder(reads)
	inBoth := func(list, other []string) []string {
		held := make(map[string]bool, len(other))
		for _, at := range other {
			held[at] = true
		}

		return slices.DeleteFunc(slices.Clone(list), func(at string) bool { return !held[at] })
	}

	reported := make(map[string]bool, len(out))
	for _, at := range out {
		reported[at] = true
	}

	old := inBoth(before, after)
	for i, at := range inBoth(after, before) {
		if at != old[i] && !reported[at] {
			out = append(out, at)
		}
	}

	return out
}

// expressionOrder returns the path of each expression that reads touches, in
// document order.
func (d *Document) expressionOrder(reads map[string][]string) []string {
	// above holds each path at or above a read. No path of a leaf is deeper than
	// MaxDepth.
	above := map[string]bool{}

	for _, p := range reads {
		for i := range min(len(p), MaxDepth) + 1 {
			above[joinSegments(p[:i])] = true
		}
	}

	var out []string

	for _, l := range d.leaves {
		text, ok := l.entry.Value.(string)
		if !ok || !strings.Contains(text, "${") {
			continue
		}

		at := splitJoined(l.entry.Path)
		touched := above[joinSegments(at)]

		for i := 0; i <= len(at) && !touched; i++ {
			_, touched = reads[joinSegments(at[:i])]
		}

		if touched {
			out = append(out, topValues+joinSegments(at))
		}
	}

	return out
}

// blockChanges returns the names of the blocks of one group that differ between
// the two documents.
func blockChanges(b, a *Document, group string, sums nodeDigests) []string {
	names := map[string]bool{}

	for _, doc := range []*Document{b, a} {
		if blocks := mapGet(doc.root, group); blocks != nil {
			for i := 0; i < len(blocks.Content); i += pairSize {
				names[blocks.Content[i].Value] = true
			}
		}
	}

	var changed []string

	for _, name := range slices.Sorted(maps.Keys(names)) {
		bn, an := withoutBlockID(group, blockOf(b, group, name)), withoutBlockID(group, blockOf(a, group, name))
		if sums.of(bn) != sums.of(an) {
			changed = append(changed, group+"."+name)
		}
	}

	return changed
}

func (d *Document) check() error {
	seen := map[string]*yaml.Node{}

	if err := checkPlain(d.root); err != nil {
		return err
	}

	for i := 0; i < len(d.root.Content); i += pairSize {
		key := d.root.Content[i].Value

		switch key {
		case topSchemaVersion, topDescription, topImports, topProviders, topRotators, topValues, topExports,
			topChecks, topExecution:
			seen[key] = d.root.Content[i+1]
		default:
			return fmt.Errorf("%w: unknown top-level key %s", ErrInvalid, ident.Echo(key))
		}
	}

	checks := []func() error{
		func() error { return checkSchemaVersion(seen[topSchemaVersion]) },
		func() error { return checkDescription(seen[topDescription]) },
		func() error { return checkImports(seen[topImports]) },
		func() error { _, err := d.references(); return err },
		func() error { return checkBlocks(seen[topProviders], topProviders, MaxProviderBlocks) },
		func() error { return checkBlocks(seen[topRotators], topRotators, MaxRotatorBlocks) },
		func() error { return d.checkExports(seen[topExports]) },
		func() error { return checkChecks(seen[topChecks]) },
		func() error { return checkNoEntryKeys(seen) },
		func() error { return checkExecution(seen[topExecution]) },
		func() error { return d.collectLeaves(seen[topValues]) },
		func() error { return d.collectBlocks(seen[topProviders]) },
		d.checkUniqueIDs,
		d.checkFlaggedBlocks,
	}

	for _, c := range checks {
		if err := c(); err != nil {
			return err
		}
	}

	return nil
}

// checkNoEntryKeys fails for a key that starts with "$" in any map outside
// values and execution. Only values holds entries, so a $secret elsewhere would
// stay in plain text. The strict decode of an execution block has no such key.
func checkNoEntryKeys(top map[string]*yaml.Node) error {
	for _, key := range []string{topImports, topProviders, topRotators, topExports, topChecks} {
		if n := top[key]; n != nil {
			if err := noEntryKeys(n, key); err != nil {
				return err
			}
		}
	}

	return nil
}

// maxKeyPathText is the longest path of an entry key in an error, in characters.
const maxKeyPathText = 200

func noEntryKeys(n *yaml.Node, path string) error {
	under, found := entryKeyUnder(n)
	if !found {
		return nil
	}

	slices.Reverse(under)

	return fmt.Errorf("%w: %.*s: entry keys such as $secret are allowed only under values: "+
		"put the secret in values and read it with ${ values.<path> }",
		ErrInvalid, maxKeyPathText, path+strings.Join(under, ""))
}

// entryKeyUnder returns the parts of the path from n to the first key that starts
// with "$", the last part first. The caller joins them once: a join at each level
// would copy a long key once for each map above it, or for each key under it.
func entryKeyUnder(n *yaml.Node) ([]string, bool) {
	if n.Kind == yaml.SequenceNode {
		for i, c := range n.Content {
			if under, found := entryKeyUnder(c); found {
				return append(under, "["+strconv.Itoa(i)+"]"), true
			}
		}

		return nil, false
	}

	if n.Kind != yaml.MappingNode {
		return nil, false
	}

	for i := 0; i+1 < len(n.Content); i += pairSize {
		k := n.Content[i].Value
		if strings.HasPrefix(k, "$") {
			return []string{"." + ident.Echo(k)}, true
		}

		if under, found := entryKeyUnder(n.Content[i+1]); found {
			return append(under, "."+pathKey(k)), true
		}
	}

	return nil, false
}

// pathKey returns the key k for a path in an error text: k when it is a plain
// name, and quoted and cut otherwise, so that it cannot add a line to a log.
func pathKey(k string) string {
	if ident.Valid(k, ident.MaxEcho) {
		return k
	}

	return ident.Echo(k)
}

// maxPathText is the largest length of a path that an error text shows as it is.
const maxPathText = 500

// pathText returns the path of a value for an error text: path when no key of it
// has a hidden character and it is short, and quoted and cut otherwise.
func pathText(path string) string {
	if len(path) > maxPathText || strings.ContainsFunc(path, ident.IsHiddenRune) {
		return ident.Echo(path)
	}

	return path
}

// encode writes the document from its tree. It refuses a text that does not read
// as the same document: a save never changes a value without a word.
func (d *Document) encode() ([]byte, error) {
	var buf bytes.Buffer

	want := newDigests(false).of(d.root)
	prepare(d.root)

	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(pairSize)

	if err := enc.Encode(d.head); err != nil {
		return nil, fmt.Errorf("%w: write document: %w", ErrInvalid, err)
	}

	if err := enc.Close(); err != nil {
		return nil, fmt.Errorf("%w: write document: %w", ErrInvalid, err)
	}

	// Defense in depth: prepare avoids each form that the encoder is known to
	// change. This check finds a form that nobody knows yet.
	if err := checkWritten(buf.Bytes(), want); err != nil {
		return nil, err
	}

	return buf.Bytes(), nil
}

// checkWritten refuses a text whose digest is not want.
func checkWritten(text []byte, want digest) error {
	head, err := decodeHead(text)
	if err != nil || newDigests(false).of(head.Content[0]) != want {
		return fmt.Errorf("%w: the server cannot write this document again with the same values: "+
			"write each text of more than one line, and each empty key, in double quotes", ErrInvalid)
	}

	return nil
}

// prepare gives each scalar under n a form that the encoder writes with the same
// value.
func prepare(n *yaml.Node) {
	if n.Kind == yaml.ScalarNode && n.ShortTag() == tagNull && n.Value == "" {
		// In a flow map, the encoder writes an empty null as an empty text.
		n.Value = "null"
	}

	if n.Style&yaml.FoldedStyle != 0 {
		// The encoder adds a line end before a deeper line of a folded text.
		n.Style = yaml.LiteralStyle
	}

	// The encoder writes no indent for a literal text that starts with a gap, so
	// the gap is lost or the text is not valid.
	if first := strings.TrimLeft(n.Value, "\n"); n.Style&yaml.LiteralStyle != 0 &&
		(strings.HasPrefix(first, " ") || strings.HasPrefix(first, "\t")) {
		n.Style = yaml.DoubleQuotedStyle
	}

	for _, c := range n.Content {
		prepare(c)
	}
}

func (d *Document) orEmpty() *Document {
	if d != nil {
		return d
	}

	return &Document{
		head:    nil,
		root:    newNode(yaml.MappingNode, tagMap, ""),
		text:    nil,
		leaves:  nil,
		blocks:  nil,
		changed: false,
		index:   nil,
	}
}

type secretNode struct {
	path string
	node *yaml.Node
}

// secretNodes returns the entry maps of the secret leaves of values.
func (d *Document) secretNodes() []secretNode {
	var out []secretNode

	for _, l := range d.leaves {
		if l.entry.Secret && isEntryMap(l.node) {
			out = append(out, secretNode{path: l.entry.Path, node: l.node})
		}
	}

	return out
}

// nodeAt returns the node at path under the values of d, or the nearest
// node on the way when the path ends inside an entry or a plain value.
func (d *Document) nodeAt(path []string) *yaml.Node {
	n, _ := d.resolve(path)

	return n
}

// resolve returns the node of nodeAt, and how many segments of path lead to it or,
// with no node, to the last map on the way.
func (d *Document) resolve(path []string) (*yaml.Node, int) {
	cur := mapGet(d.root, topValues)

	for depth, seg := range path {
		next, ok := d.index.child(cur, seg)
		if !ok {
			return cur, depth
		}

		if next == nil {
			return nil, depth
		}

		cur = next
	}

	return cur, len(path)
}

// taint returns the paths under values that feed the nodes of readers, directly or
// through other expressions. A reader can be nil. The key escapes each segment, so
// two paths never have one key.
func (d *Document) taint(reads readsOf, readers ...*yaml.Node) map[string][]string {
	out := map[string][]string{}
	seen := map[*yaml.Node]bool{nil: true}

	var queue [][]string

	for _, n := range readers {
		queue = append(queue, refsIn(n, reads, seen)...)
	}

	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]

		key := joinSegments(p)
		if _, ok := out[key]; ok {
			continue
		}

		out[key] = p

		if target := d.nodeAt(p); target != nil {
			queue = append(queue, refsIn(target, reads, seen)...)
		}
	}

	return out
}

// newNode returns a node with the fields that this package sets.
func newNode(kind yaml.Kind, tag, value string) *yaml.Node {
	return &yaml.Node{
		Kind: kind, Style: 0, Tag: tag, Value: value, Anchor: "", Alias: nil, Content: nil,
		HeadComment: "", LineComment: "", FootComment: "", Line: 0, Column: 0,
	}
}

func newEntry(path string) Entry {
	return Entry{
		Path:   path,
		ID:     "",
		Access: "",

		AllowUntrustedPreviews: false,
		AllowReviewUnitApplies: false,

		Secret:      false,
		Final:       false,
		NeverStore:  false,
		Description: "",
		Kind:        "",
		Value:       nil,
	}
}

func mapGet(n *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(n.Content); i += pairSize {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}

	return nil
}

// routedExportKeys returns the keys of exports whose reads RoutingChanges
// follows. Each one hands a value to a run: exports.proxy to the job proxy,
// exports.files to a file, exports.variables to an environment variable, and
// exports.pulumi and exports.opentofu to the configuration of the tool.
func routedExportKeys() []string {
	return []string{exportProxy, exportFiles, exportVariables, exportPulumi, exportOpenTofu}
}

// routedExports returns the nodes of the keys of routedExportKeys that d has.
func routedExports(d *Document) []*yaml.Node {
	exports := mapGet(d.root, topExports)
	if exports == nil || exports.Kind != yaml.MappingNode {
		return nil
	}

	var out []*yaml.Node

	for _, key := range routedExportKeys() {
		if n := mapGet(exports, key); n != nil {
			out = append(out, n)
		}
	}

	return out
}

func blockOf(d *Document, group, name string) *yaml.Node {
	if blocks := mapGet(d.root, group); blocks != nil {
		return mapGet(blocks, name)
	}

	return nil
}

func isEntryMap(n *yaml.Node) bool {
	if n.Kind != yaml.MappingNode {
		return false
	}

	for i := 0; i < len(n.Content); i += pairSize {
		if strings.HasPrefix(n.Content[i].Value, "$") {
			return true
		}
	}

	return false
}

func escapeKey(k string) string {
	k = strings.ReplaceAll(k, `\`, `\\`)

	return strings.ReplaceAll(k, ".", `\.`)
}

func joinPath(parent, key string) string {
	if parent == "" {
		return escapeKey(key)
	}

	return parent + "." + escapeKey(key)
}

// joinPaths returns the path of an entry with these keys.
func joinPaths(keys []string) string {
	return strings.TrimPrefix(joinSegments(keys), ".")
}

func joinSegments(p []string) string {
	var sb strings.Builder

	for _, s := range p {
		sb.WriteString("." + escapeKey(s))
	}

	return sb.String()
}
