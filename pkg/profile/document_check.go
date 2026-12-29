package profile

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"opendustpan.org/opendustpan/internal/execution"
	"opendustpan.org/opendustpan/internal/ident"
)

// checkKeys refuses a key that is not text, a merge key and a duplicate key
// in the map n.
func checkKeys(n *yaml.Node) error {
	keys := map[string]bool{}

	for i := 0; i < len(n.Content); i += pairSize {
		k := n.Content[i]
		if k.Kind != yaml.ScalarNode {
			return fmt.Errorf("%w: line %d: a key must be text", ErrInvalid, k.Line)
		}

		if k.Tag == "!!merge" || k.Value == "<<" {
			return fmt.Errorf("%w: line %d: merge keys (<<) are not allowed", ErrInvalid, k.Line)
		}

		if k.Tag == "!!binary" {
			return fmt.Errorf("%w: line %d: binary keys are not allowed", ErrInvalid, k.Line)
		}

		if keys[k.Value] {
			return fmt.Errorf("%w: line %d: key %s is twice in one map", ErrInvalid, k.Line, ident.Echo(k.Value))
		}

		keys[k.Value] = true
	}

	return nil
}

// decodeValue reads n, the value of a leaf, into out. The maps in it have typed keys, so
// 1 and 0x1 are one key, and the last value replaces the other one. decodeValue refuses
// a text whose value holds fewer keys than the text. A map outside a leaf keeps the text
// of each key, so 1.1 and 1.10 are two keys there.
func decodeValue(n *yaml.Node, out *any) error {
	if err := n.Decode(out); err != nil {
		return fmt.Errorf("%w: %s", ErrInvalid, ident.Brief(err))
	}

	if keysOfNode(n) != keysOfValue(*out) {
		return fmt.Errorf("%w: line %d: a map in this value has two forms of one key, such as 1 and 0x1: "+
			"write the keys in quotes", ErrInvalid, n.Line)
	}

	return nil
}

// keysOfNode counts the keys of all the maps at and under n.
func keysOfNode(n *yaml.Node) int {
	total := 0
	if n.Kind == yaml.MappingNode {
		total = len(n.Content) / pairSize
	}

	for _, c := range n.Content {
		total += keysOfNode(c)
	}

	return total
}

// keysOfValue counts the keys of all the maps at and under v, which the decoder of YAML
// made.
func keysOfValue(v any) int {
	items := reflect.ValueOf(v)
	isMap := items.Kind() == reflect.Map

	if !isMap && items.Kind() != reflect.Slice {
		return 0
	}

	total := 0
	if isMap {
		total = items.Len()
	}

	for _, item := range items.Seq2() {
		total += keysOfValue(item.Interface())
	}

	return total
}

// checkPlain refuses an alias, a binary value and a duplicate key, at any depth.
func checkPlain(n *yaml.Node) error {
	if n.Kind == yaml.AliasNode || n.Anchor != "" {
		return fmt.Errorf("%w: line %d: anchors and aliases are not allowed", ErrInvalid, n.Line)
	}

	// The server reads the text of a node to find what it reads. The value of a binary
	// node is another text, so it could hide a read.
	if n.ShortTag() == "!!binary" {
		return fmt.Errorf("%w: line %d: binary values are not allowed: write the base64 text with no tag",
			ErrInvalid, n.Line)
	}

	if n.Kind == yaml.MappingNode {
		if err := checkKeys(n); err != nil {
			return err
		}
	}

	for _, c := range n.Content {
		if err := checkPlain(c); err != nil {
			return err
		}
	}

	return nil
}

// checkExecution checks the execution block. A stored profile thus never holds a block
// that a start would refuse.
func checkExecution(n *yaml.Node) error {
	if n == nil {
		return nil
	}

	_, err := execution.ParseNode(n)
	if errors.Is(err, execution.ErrLimit) {
		return fmt.Errorf("%w: %w", ErrLimit, err)
	}

	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	return nil
}

func checkSchemaVersion(n *yaml.Node) error {
	if n == nil {
		return fmt.Errorf("%w: schemaVersion is required: add \"schemaVersion: %d\"", ErrInvalid, SchemaVersion)
	}

	var v int
	if err := n.Decode(&v); err != nil || v < 1 {
		return fmt.Errorf("%w: schemaVersion must be a whole number of 1 or more", ErrInvalid)
	}

	if v > SchemaVersion {
		return fmt.Errorf("%w: schemaVersion %d, the server reads up to %d", ErrSchemaVersion, v, SchemaVersion)
	}

	return nil
}

func checkDescription(n *yaml.Node) error {
	if n == nil {
		return nil
	}

	if n.Kind != yaml.ScalarNode || utf8.RuneCountInString(n.Value) > MaxDescription {
		return fmt.Errorf("%w: description must be text of at most %d characters", ErrInvalid, MaxDescription)
	}

	return nil
}

func checkImports(n *yaml.Node) error {
	if n == nil {
		return nil
	}

	if n.Kind != yaml.SequenceNode || len(n.Content) > MaxImports {
		return fmt.Errorf("%w: imports must be a list of at most %d items", ErrInvalid, MaxImports)
	}

	for _, item := range n.Content {
		name := importName(item)

		base, _, _ := strings.Cut(name, "@")
		if _, err := ParseName(base); err != nil {
			return fmt.Errorf("%w: imports: %s is not a profile name", ErrInvalid, ident.Echo(name))
		}
	}

	return nil
}

// importName returns the profile name, with its tag, of one import item.
func importName(item *yaml.Node) string {
	if item.Kind == yaml.ScalarNode {
		return item.Value
	}

	if item.Kind == yaml.MappingNode {
		if p := mapGet(item, "profile"); p != nil && p.Kind == yaml.ScalarNode {
			return p.Value
		}
	}

	return ""
}

func checkBlocks(n *yaml.Node, key string, limit int) error {
	if n == nil {
		return nil
	}

	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("%w: %s must be a map of blocks", ErrInvalid, key)
	}

	if len(n.Content)/pairSize > limit {
		return fmt.Errorf("%w: %s holds more than %d blocks", ErrLimit, key, limit)
	}

	for i := 0; i < len(n.Content); i += pairSize {
		block := n.Content[i+1]

		if use := useOf(block); use == nil || use.Kind != yaml.ScalarNode || use.ShortTag() == tagNull {
			return fmt.Errorf(
				"%w: %s.%s must be a map with a \"use\" key",
				ErrInvalid,
				key,
				pathKey(n.Content[i].Value),
			)
		}
	}

	return nil
}

// useOf returns the "use" key of a block, or nil.
func useOf(block *yaml.Node) *yaml.Node {
	if block.Kind != yaml.MappingNode {
		return nil
	}

	return mapGet(block, "use")
}

func checkChecks(n *yaml.Node) error {
	if n == nil {
		return nil
	}

	if n.Kind != yaml.SequenceNode || len(n.Content) > maxChecks {
		return fmt.Errorf("%w: checks must be a list of at most %d rules", ErrInvalid, maxChecks)
	}

	for _, c := range n.Content {
		if c.Kind != yaml.MappingNode || mapGet(c, "rule") == nil {
			return fmt.Errorf("%w: each item of checks needs a \"rule\"", ErrInvalid)
		}
	}

	return nil
}

// collectLeaves checks the values tree n and stores its leaves.
func (d *Document) collectLeaves(n *yaml.Node) error {
	d.leaves = nil

	if n == nil {
		return nil
	}

	count := 0

	return walkValues(n, "", 1, &count, func(e Entry, node *yaml.Node) {
		d.leaves = append(d.leaves, leafNode{entry: e, node: node})
	})
}

// walkValues checks the values tree and calls visit for each leaf.
func walkValues(n *yaml.Node, path string, depth int, count *int, visit func(Entry, *yaml.Node)) error {
	if depth > MaxDepth {
		return fmt.Errorf("%w: values are deeper than %d levels", ErrLimit, MaxDepth)
	}

	if isEntryMap(n) {
		e, err := readEntry(n, path)
		if err != nil {
			return err
		}

		return leaf(e, n, count, visit)
	}

	if n.Kind == yaml.MappingNode {
		return walkChildren(n, path, depth, count, visit)
	}

	if err := noEntryKeys(n, joinPath(topValues, pathText(path))); err != nil {
		return err
	}

	e := newEntry(path)
	if err := decodeValue(n, &e.Value); err != nil {
		return fmt.Errorf("value at %s: %w", pathText(path), err)
	}

	return leaf(e, n, count, visit)
}

// walkChildren walks the values of the map n.
func walkChildren(n *yaml.Node, path string, depth int, count *int, visit func(Entry, *yaml.Node)) error {
	for i := 0; i < len(n.Content); i += pairSize {
		// An empty key would give its children the paths of other values at the top
		// of values, and an empty segment in a path below it.
		if n.Content[i].Value == "" {
			return fmt.Errorf("%w: line %d: a key of values is empty", ErrInvalid, n.Content[i].Line)
		}

		child := joinPath(path, n.Content[i].Value)
		// The check comes before the walk of the children: each leaf holds its whole
		// path, so one long key would else be copied once for each leaf under it.
		if len(child) > MaxPathBytes {
			return fmt.Errorf("%w: line %d: the path of a value that starts with %.40q is longer than %d bytes",
				ErrLimit, n.Content[i].Line, child, MaxPathBytes)
		}

		err := walkValues(n.Content[i+1], child, depth+1, count, visit)
		if err != nil {
			return err
		}
	}

	return nil
}

func leaf(e Entry, n *yaml.Node, count *int, visit func(Entry, *yaml.Node)) error {
	*count++
	if *count > MaxLeaves {
		return fmt.Errorf("%w: values hold more than %d leaves", ErrLimit, MaxLeaves)
	}

	if visit != nil {
		visit(e, n)
	}

	return nil
}

// readEntry reads the entry map n at path.
func readEntry(n *yaml.Node, path string) (Entry, error) {
	e := newEntry(path)
	forms := 0

	for i := 0; i < len(n.Content); i += pairSize {
		form, err := e.setField(n.Content[i].Value, n.Content[i+1])
		if err == nil {
			err = checkSecretComment(n.Content[i], n.Content[i+1])
		}

		if err != nil {
			return Entry{}, fmt.Errorf("%s: %w", pathText(path), err)
		}

		if form {
			forms++
		}
	}

	if forms != 1 {
		return Entry{}, fmt.Errorf("%w: %s: an entry holds exactly one of %s, %s and %s",
			ErrInvalid, pathText(path), keyValue, keySecret, keySealed)
	}

	if e.NeverStore && !e.Secret {
		return Entry{}, fmt.Errorf("%w: %s: %s needs %s, because a %s is stored in the document",
			ErrInvalid, pathText(path), keyNeverStore, keySecret, keyValue)
	}

	if e.Access != "" && !e.Secret {
		return Entry{}, fmt.Errorf("%w: %s: %s needs %s, because each job gets a %s",
			ErrInvalid, pathText(path), keyEntryAccess, keySecret, keyValue)
	}

	if err := e.checkFlags(); err != nil {
		return Entry{}, err
	}

	return e, nil
}

// checkSecretComment refuses a secret with no quotes and a comment on its line. In
// "$secret: a #b", YAML reads the secret a and the comment "#b". The end of a password
// would be lost, and the server would store it as a comment in plain text. The error
// does not quote the text. An empty secret needs quotes too: in a flow map, the parser
// gives the comment after "$secret:" to another node.
func checkSecretComment(key, val *yaml.Node) error {
	const quoted = yaml.DoubleQuotedStyle | yaml.SingleQuotedStyle | yaml.LiteralStyle | yaml.FoldedStyle

	if key.Value != keySecret || val.Style&quoted != 0 {
		return nil
	}

	if val.Value == "" {
		return fmt.Errorf("%w: line %d: %s is empty: write the secret in double quotes, also an empty one",
			ErrInvalid, key.Line, keySecret)
	}

	if key.LineComment == "" && val.LineComment == "" {
		return nil
	}

	return fmt.Errorf("%w: line %d: %s has no quotes and a comment on its line: write the secret in double "+
		"quotes, or write the comment on the line above", ErrInvalid, key.Line, keySecret)
}

// setField reads one key of an entry map into e. It reports whether the key
// holds the value of the entry.
func (e *Entry) setField(key string, val *yaml.Node) (bool, error) {
	switch key {
	case keyValue:
		if err := noEntryKeys(val, keyValue); err != nil {
			return false, err
		}

		if err := decodeValue(val, &e.Value); err != nil {
			return false, err
		}

		return true, nil
	case keySecret, keySealed:
		e.Secret = true

		if val.Kind != yaml.ScalarNode || val.Value == "" && key == keySealed {
			return false, fmt.Errorf("%w: %s must be text", ErrInvalid, key)
		}

		if key == keySealed {
			if _, err := decodeSealed(val); err != nil {
				return false, err
			}
		}

		return true, nil
	default:
		return false, e.setMeta(key, val)
	}
}

// setMeta reads one key of an entry map that does not hold the value.
func (e *Entry) setMeta(key string, val *yaml.Node) error {
	switch key {
	case keyFinal:
		return setFlag(&e.Final, key, val)
	case keyNeverStore:
		return setFlag(&e.NeverStore, key, val)
	case keyID:
		id, err := parseEntryID(val)
		e.ID = id

		return err
	case keyEntryAccess:
		access, err := parseAccess(val)
		e.Access = access

		return err
	case keyPreviews:
		return setTrue(&e.AllowUntrustedPreviews, key, val)
	case keyApplies:
		return setTrue(&e.AllowReviewUnitApplies, key, val)
	case keyDescription:
		if val.Kind != yaml.ScalarNode {
			return fmt.Errorf("%w: %s must be text", ErrInvalid, key)
		}

		// YAML has more than one text for a null, and a save can write another one.
		if val.ShortTag() != tagNull {
			e.Description = val.Value
		}

		return nil
	case keyType:
		kind, err := typeKind(val)
		e.Kind = kind

		return err
	default:
		return fmt.Errorf("%w: %s is not an entry key, and an entry map holds only keys that start with \"$\"",
			ErrInvalid, ident.Echo(key))
	}
}

func setFlag(dst *bool, key string, val *yaml.Node) error {
	if val.Kind != yaml.ScalarNode || val.Tag != tagBool {
		return fmt.Errorf("%w: %s must be true or false", ErrInvalid, key)
	}

	if err := val.Decode(dst); err != nil {
		return fmt.Errorf("%w: %s must be true or false", ErrInvalid, key)
	}

	return nil
}

func typeKind(n *yaml.Node) (string, error) {
	if n.Kind != yaml.MappingNode {
		return "", fmt.Errorf("%w: %s must be a map with a \"kind\"", ErrInvalid, keyType)
	}

	for i := 0; i < len(n.Content); i += pairSize {
		if n.Content[i].Value != "kind" {
			return "", fmt.Errorf("%w: %s holds only \"kind\"", ErrInvalid, keyType)
		}
	}

	k := mapGet(n, "kind")
	if k == nil {
		return "", fmt.Errorf("%w: %s needs a \"kind\"", ErrInvalid, keyType)
	}

	switch k.Value {
	case "string", "number", "boolean", "list", "map", "any":
		return k.Value, nil
	default:
		return "", fmt.Errorf("%w: %s kind %q is not one of string, number, boolean, list, map and any",
			ErrInvalid, keyType, k.Value)
	}
}
