package configedit

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

const (
	// configKey is the section of a stack settings file that an edit changes.
	configKey = "config"
	// secureKey marks an encrypted value.
	secureKey = "secure"
	// mergeKey merges a mapping into the mapping around it. The Pulumi CLI
	// also merges when the key has quotes.
	mergeKey = "<<"
	// newIndent is the indent of the first key of a config section.
	newIndent = "  "
)

// pulumiKey is a config key: the namespace, one ':' and the name.
var pulumiKey = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_./-]*:[A-Za-z0-9_][A-Za-z0-9_./-]*$`)

func checkPulumiKey(key string) error {
	if !pulumiKey.MatchString(key) {
		return fmt.Errorf("%w: key %s is not <namespace>:<name>", ErrInvalid, shown(key))
	}

	return nil
}

// checkPulumiValue refuses a value that the Pulumi CLI reads in a different
// way than it is written: the key secure at any level, which marks ciphertext
// and where a person can write a secret by mistake, a merge key, and a number
// that loses digits, and a text that breaksBlock refuses.
func checkPulumiValue(v *value) error {
	if v.hasKey(secureKey) {
		return fmt.Errorf("%w: a value with the key %q", ErrSecret, secureKey)
	}

	if v.hasKey(mergeKey) {
		return fmt.Errorf("%w: a value with the key %q", ErrInvalid, mergeKey)
	}

	return v.each(func(v *value) error {
		if v.kind == kindNumber && !exactNumber(v.text) {
			return fmt.Errorf("%w: a number has more digits than the Pulumi CLI keeps. Send it as text", ErrInvalid)
		}

		if v.kind == kindString && breaksBlock(v.text) || slices.ContainsFunc(v.keys, isMultiline) {
			return fmt.Errorf("%w: a text with more than one line cannot start with a line break or a tab, "+
				"and a key has one line", ErrInvalid)
		}

		return nil
	})
}

// breaksBlock reports whether the Pulumi CLI can read text as a different text.
// The CLI parses the file, writes it again and parses the result. It writes a
// text with more than one line as a block, which loses a line break at the
// start, and which is not YAML when the text starts with a tab.
func breaksBlock(text string) bool {
	return isMultiline(text) && strings.ContainsAny(text[:1], "\n\t\r") ||
		isMultiline(text) && slices.ContainsFunc([]string{"\u0085", "\u2028", "\u2029"}, func(start string) bool {
			return strings.HasPrefix(text, start)
		})
}

func isMultiline(text string) bool { return strings.Contains(text, "\n") }

// exactNumber reports whether text is an int64, or a number that a float64
// writes with the same digits.
func exactNumber(text string) bool {
	if _, err := strconv.ParseInt(text, 10, 64); err == nil {
		return true
	}

	f, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return false
	}

	want, ok := new(big.Rat).SetString(text)
	if !ok {
		return false
	}

	got, ok := new(big.Rat).SetString(strconv.FormatFloat(f, 'g', -1, 64))

	return ok && got.Cmp(want) == 0
}

// patch is new text for one entry of the config section, or its removal.
type patch struct {
	remove bool
	text   string
}

// applyPulumi changes the keys of edits in a Pulumi.<stack>.yaml file. It
// parses the file one time, so its cost does not grow with the number of the
// edits.
func applyPulumi(doc []byte, edits []edit) ([]byte, error) {
	s, err := parseSettings(doc)
	if err != nil {
		return nil, err
	}

	patches, added := map[int]patch{}, []string{}
	at := s.config.index()

	for _, e := range edits {
		i, found := at[e.key]
		if !found {
			if e.value != nil {
				added = append(added, e.key+": "+e.value.render(quoteYAML))
			}

			continue
		}

		old := s.config.entries[i].value
		if hasSecure(old) {
			return nil, errEncrypted(e.key)
		}

		switch {
		case e.value == nil:
			patches[i] = patch{remove: true, text: ""}
		case !sameYAML(old, e.value):
			text, err := s.replaced(i, e.value.render(quoteYAML))
			if err != nil {
				return nil, err
			}

			patches[i] = patch{remove: false, text: text}
		default:
			// The file has this value already.
		}
	}

	return s.write(patches, added)
}

func errEncrypted(key string) error {
	return fmt.Errorf("%w: key %s is encrypted in the file", ErrSecret, shown(key))
}

// entry is one key of a block mapping. first and end are its lines: the line
// of the key and the line after the last line of its value.
type entry struct {
	key, value *yaml.Node
	first, end int
}

// mapping is one block mapping of a file.
type mapping struct {
	indent  int
	entries []entry
}

// index returns the position of each key in entries.
func (m *mapping) index() map[string]int {
	at := make(map[string]int, len(m.entries))
	for i, e := range m.entries {
		at[canonicalKey(e.key.Value)] = i
	}

	return at
}

// canonicalKey returns the short form of a config key. The Pulumi CLI reads
// aws:config:region as aws:region.
func canonicalKey(key string) string {
	if parts := strings.Split(key, ":"); len(parts) == 3 && parts[1] == configKey {
		return parts[0] + ":" + parts[2]
	}

	return key
}

// settings is a parsed stack settings file.
type settings struct {
	// lines are the lines of the file, each with its line end.
	lines []string
	root  mapping
	// configAt is the place of the config section in root, or -1.
	configAt int
	// config is the config section. It has no entries when the section is
	// absent or empty.
	config mapping
}

// parseSettings parses doc and finds the lines of the keys. It refuses each
// file whose lines it cannot tell for sure.
func parseSettings(doc []byte) (*settings, error) {
	root, err := parseYAML(doc)
	if err != nil {
		return nil, err
	}

	s := &settings{
		lines: strings.SplitAfter(string(doc), "\n"), root: mapping{indent: 0, entries: nil},
		configAt: -1, config: mapping{indent: 0, entries: nil},
	}
	if s.lines[len(s.lines)-1] == "" {
		s.lines = s.lines[:len(s.lines)-1]
	}

	if len(root.Content) == 0 {
		return s, nil
	}

	s.root, err = s.blockMapping(root, len(s.lines))
	if err != nil {
		return nil, err
	}

	at, ok := s.root.index()[configKey]
	if !ok {
		return s, nil
	}

	s.configAt = at

	section := s.root.entries[s.configAt]
	if isNull(section.value) || section.value.Kind == yaml.MappingNode && len(section.value.Content) == 0 {
		return s, nil
	}

	err = checkConfigKeys(section.value)
	if err != nil {
		return nil, err
	}

	s.config, err = s.blockMapping(section.value, section.end)

	return s, err
}

// checkConfigKeys refuses a key with no namespace. The Pulumi CLI reads size as
// <project>:size, and the file does not tell the name of the project. So the
// key could be the long name of an edited key, and hold a secret.
func checkConfigKeys(config *yaml.Node) error {
	for _, p := range pairs(config) {
		if !strings.Contains(p.key.Value, ":") {
			return fmt.Errorf("%w: the config key %s has no namespace. Write it as <project>:<name>",
				ErrFile, shown(p.key.Value))
		}
	}

	return nil
}

// parseYAML returns the root mapping of doc. The mapping is empty for a file
// with no content. It refuses what a plain edit of lines could break: an anchor, an
// alias, a tag, a second document and an unusual line break.
func parseYAML(doc []byte) (*yaml.Node, error) {
	if !utf8.Valid(doc) || bytes.ContainsAny(doc, "\u0085\u2028\u2029\ufeff\x00") ||
		bytes.Count(doc, []byte("\r")) != bytes.Count(doc, []byte("\r\n")) {
		return nil, fmt.Errorf("%w: it has a character that a settings file cannot have", ErrFile)
	}

	dec := yaml.NewDecoder(bytes.NewReader(doc))

	var file, second yaml.Node

	err := dec.Decode(&file)
	if errors.Is(err, io.EOF) {
		return new(yaml.Node), nil
	}

	if err != nil || len(file.Content) != 1 {
		// The error of the parser can hold a part of the file.
		return nil, fmt.Errorf("%w: it is not YAML", ErrFile)
	}

	if err := dec.Decode(&second); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: it has more than one YAML document", ErrFile)
	}

	root := file.Content[0]
	if isNull(root) {
		return new(yaml.Node), nil
	}

	if root.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%w: it is not one YAML mapping", ErrFile)
	}

	return root, checkPlain(root)
}

// checkPlain refuses an anchor, an alias, a tag, a merge key, a key with more
// than one line and a text that breaksBlock refuses, at each level of n. A merge
// key needs no anchor: its value can be a mapping.
func checkPlain(n *yaml.Node) error {
	if n.Anchor != "" || n.Kind == yaml.AliasNode || n.Style&yaml.TaggedStyle != 0 {
		return fmt.Errorf("%w: line %d has an anchor, an alias or a tag", ErrFile, n.Line)
	}

	if n.Kind == yaml.ScalarNode && breaksBlock(n.Value) {
		return fmt.Errorf("%w: line %d has a text that starts with a line break or a tab, "+
			"which the Pulumi CLI changes", ErrFile, n.Line)
	}

	for i, c := range n.Content {
		if n.Kind == yaml.MappingNode && i%2 == 0 && (c.Value == mergeKey || isMultiline(c.Value)) {
			return fmt.Errorf("%w: line %d has a merge key, or a key with more than one line", ErrFile, c.Line)
		}

		if err := checkPlain(c); err != nil {
			return err
		}
	}

	return nil
}

// blockMapping finds the lines of the entries of n, which ends before the line
// end.
func (s *settings) blockMapping(n *yaml.Node, end int) (mapping, error) {
	if n.Kind != yaml.MappingNode || n.Style&yaml.FlowStyle != 0 || len(n.Content) == 0 {
		return mapping{}, fmt.Errorf("%w: line %d is not a mapping with one key on each line", ErrFile, n.Line)
	}

	m := mapping{indent: n.Content[0].Column - 1, entries: nil}
	seen := map[string]bool{}

	for i := 0; i+1 < len(n.Content); i += 2 {
		e := entry{key: n.Content[i], value: n.Content[i+1], first: n.Content[i].Line - 1, end: end}
		if i+2 < len(n.Content) {
			e.end = n.Content[i+2].Line - 1
		}

		if e.key.Kind != yaml.ScalarNode || e.key.Column-1 != m.indent || e.first >= e.end || e.end > len(s.lines) ||
			keyEnd(s.lines[e.first], m.indent, e.key) < 0 {
			return mapping{}, fmt.Errorf("%w: line %d has a key in a form that is not supported", ErrFile, e.key.Line)
		}

		name := canonicalKey(e.key.Value)
		if seen[name] {
			return mapping{}, errTwice(name)
		}

		seen[name] = true
		e.end = s.trimEnd(e, m.indent)
		m.entries = append(m.entries, e)
	}

	return m, nil
}

// trimEnd returns the end of e without the empty lines and the comments that
// follow its value. They belong to the next key. In a block text, a line with
// more indent than the key can look like a comment, so it stays.
func (s *settings) trimEnd(e entry, indent int) int {
	end, least := e.end, s.quotedEnd(e)
	block := lastText(e.value).Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0

	for end > least {
		line := s.lines[end-1]
		text := strings.TrimLeft(line, " ")

		if strings.TrimSpace(line) != "" && (text[0] != '#' || block && len(line)-len(text) > indent) {
			break
		}

		end--
	}

	return end
}

// lastText returns the last scalar of n that has text in the file. A key of a
// flow mapping can have no value.
func lastText(n *yaml.Node) *yaml.Node {
	for len(n.Content) > 0 {
		last := len(n.Content) - 1
		if c := n.Content[last]; n.Kind == yaml.MappingNode && isNull(c) && c.Value == "" {
			last--
		}

		n = n.Content[last]
	}

	return n
}

// quotedEnd returns the first line that can be after e: the line after the
// closing quote when the last text of e has quotes, because a line in quotes can
// look like a comment, and else the line after the key.
func (s *settings) quotedEnd(e entry) int {
	last := lastText(e.value)

	quote := byte('"')
	if last.Style&yaml.SingleQuotedStyle != 0 {
		quote = '\''
	} else if last.Style&yaml.DoubleQuotedStyle == 0 {
		return max(e.first+1, last.Line)
	}

	// The column of the parser counts characters.
	from := len(string([]rune(s.lines[last.Line-1])[:last.Column-1])) + 1

	for at := last.Line - 1; at < e.end; at++ {
		if closes(s.lines[at][from:], quote) {
			return at + 1
		}

		from = 0
	}

	return e.end
}

// closes reports whether text, which starts in quotes, has the closing quote.
func closes(text string, quote byte) bool {
	for i := 0; i < len(text); i++ {
		switch {
		case text[i] == '\\' && quote == '"':
			i++
		case text[i] != quote:
		case quote == '\'' && i+1 < len(text) && text[i+1] == quote:
			i++
		default:
			return true
		}
	}

	return false
}

// keyEnd returns the position after the ':' of the key at the start of line,
// or -1 when the line does not start with the key in a plain or quoted form.
func keyEnd(line string, indent int, key *yaml.Node) int {
	if indent < 0 || len(line) < indent || strings.Trim(line[:indent], " ") != "" {
		return -1
	}

	rest := line[indent:]

	for _, form := range []string{key.Value, `"` + key.Value + `"`, `'` + key.Value + `'`} {
		after, ok := strings.CutPrefix(rest, form)
		if !ok {
			continue
		}

		if trimmed := strings.TrimLeft(after, " \t"); strings.HasPrefix(trimmed, ":") {
			return len(line) - len(trimmed) + 1
		}
	}

	return -1
}

// lineEnd returns the line end of the file.
func (s *settings) lineEnd() string {
	if len(s.lines) > 0 && strings.HasSuffix(s.lines[0], "\r\n") {
		return "\r\n"
	}

	return "\n"
}

// write returns the file with the patches of the config section, and with the
// lines of added at the end of the section. It copies each other line.
func (s *settings) write(patches map[int]patch, added []string) ([]byte, error) {
	out := make([]string, 0, len(s.lines)+len(added)+1)
	line := 0

	for i, e := range s.config.entries {
		p, ok := patches[i]
		if !ok {
			continue
		}

		out = append(out, s.lines[line:e.first]...)
		line = e.end

		if !p.remove {
			out = append(out, p.text)
		}
	}

	if len(added) > 0 {
		p, err := s.end()
		if err != nil {
			return nil, err
		}

		out = append(append(out, s.lines[line:p.from]...), p.header...)
		line = p.to

		for _, text := range added {
			out = append(out, p.indent+text+s.lineEnd())
		}
	}

	return s.join(append(out, s.lines[line:]...)), nil
}

// join joins lines. The last line of a file can have no line end, and a line
// after it needs one.
func (s *settings) join(lines []string) []byte {
	var b bytes.Buffer

	for i, line := range lines {
		b.WriteString(line)

		if i+1 < len(lines) && !strings.HasSuffix(line, "\n") {
			b.WriteString(s.lineEnd())
		}
	}

	return append([]byte{}, b.Bytes()...)
}

// place is the place for new keys. The lines of header replace the lines from,
// up to and without to, and the new keys follow with the indent.
type place struct {
	from, to int
	header   []string
	indent   string
}

// end returns the place after the last key of the config section, and makes the
// section when the file has none.
func (s *settings) end() (place, error) {
	if n := len(s.config.entries); n > 0 {
		at := s.config.entries[n-1].end
		if err := checkSpace(s.config.indent); err != nil {
			return place{}, err
		}

		return place{from: at, to: at, header: nil, indent: strings.Repeat(" ", s.config.indent)}, nil
	}

	if s.configAt < 0 {
		n := len(s.lines)

		return place{from: n, to: n, header: []string{configKey + ":" + s.lineEnd()}, indent: newIndent}, nil
	}

	section := s.root.entries[s.configAt]
	if section.end != section.first+1 {
		return place{}, fmt.Errorf("%w: line %d has a config section in a form that is not supported",
			ErrFile, section.key.Line)
	}

	header := s.lines[section.first]

	// An empty section can be written as {}.
	if section.value.Kind == yaml.MappingNode {
		at := keyEnd(header, s.root.indent, section.key)
		header = header[:at] + strings.Replace(header[at:], " {}", "", 1)
	}

	return place{from: section.first, to: section.end, header: []string{header}, indent: newIndent}, nil
}

// replaced returns the line of entry i of the config section with text as its
// value. It keeps the key, and a comment after a value on one line.
func (s *settings) replaced(i int, text string) (string, error) {
	e := s.config.entries[i]
	line := s.lines[e.first]
	body := strings.TrimRight(line, "\r\n")
	at := keyEnd(line, s.config.indent, e.key)
	tail := ""

	switch comment := e.value.LineComment; {
	case e.end != e.first+1:
		// A comment inside a value on more than one line goes with the value.
	case isNull(e.value) && strings.HasPrefix(strings.TrimLeft(body[at:], " \t"), "#"):
		tail = body[at:]
	case comment != "":
		before, ok := strings.CutSuffix(body, comment)
		if !ok {
			return "", fmt.Errorf("%w: line %d has a comment in a form that is not supported", ErrFile, e.key.Line)
		}

		tail = before[len(strings.TrimRight(before, " \t")):] + comment
		if tail == comment {
			// A quoted value can have its comment with no space before it.
			tail = " " + comment
		}
	default:
		// The line has no comment.
	}

	return line[:at] + " " + text + tail + line[len(body):], nil
}

// tagNull is the YAML tag of a null value.
const tagNull = "!!null"

func isNull(n *yaml.Node) bool { return n.Kind == yaml.ScalarNode && n.Tag == tagNull }

// hasSecure reports whether a mapping in n, at any level, has the key secure.
func hasSecure(n *yaml.Node) bool {
	for i, c := range n.Content {
		if n.Kind == yaml.MappingNode && i%2 == 0 && c.Value == secureKey || hasSecure(c) {
			return true
		}
	}

	return false
}

// sameYAML reports whether n holds v.
func sameYAML(n *yaml.Node, v *value) bool {
	switch v.kind {
	case kindObject:
		return sameMapping(n, v)
	case kindArray:
		return n.Kind == yaml.SequenceNode && slices.EqualFunc(n.Content, v.items, sameYAML)
	case kindString, kindNumber, kindBool, kindNull:
		return n.Kind == yaml.ScalarNode && n.Value == v.text && slices.Contains(scalarTags(v.kind), n.Tag)
	default:
		return false
	}
}

func sameMapping(n *yaml.Node, v *value) bool {
	if n.Kind != yaml.MappingNode {
		return false
	}

	return slices.EqualFunc(pairs(n), v.keys, func(p pair, key string) bool {
		return p.key.Tag == "!!str" && p.key.Value == key
	}) && slices.EqualFunc(pairs(n), v.items, func(p pair, item *value) bool { return sameYAML(p.value, item) })
}

// scalarTags returns the YAML types that a JSON scalar can have.
func scalarTags(k kind) []string {
	return map[kind][]string{
		kindString: {"!!str"}, kindNumber: {"!!int", "!!float"}, kindBool: {"!!bool"}, kindNull: {tagNull},
		kindArray: nil, kindObject: nil,
	}[k]
}

// sameNode reports whether a and b hold the same data, whatever their format.
func sameNode(a, b *yaml.Node) bool {
	return a.Kind == b.Kind && a.Tag == b.Tag && a.Value == b.Value && slices.EqualFunc(a.Content, b.Content, sameNode)
}

// verifyPulumi reads both files with the YAML parser only. It does not use the lines
// that apply worked with.
func verifyPulumi(before, after []byte, edits []edit) error {
	was, err := sections(before)
	if err != nil {
		return err
	}

	now, err := sections(after)
	if err != nil {
		return err
	}

	same := func(a, b pair) bool { return sameNode(a.key, b.key) && sameNode(a.value, b.value) }
	if !slices.EqualFunc(was.others, now.others, same) ||
		!slices.EqualFunc(unnamed(was.config, edits), unnamed(now.config, edits), same) {
		return fmt.Errorf("%w: the edit would change a different key", ErrFile)
	}

	return verifyEdited(was, now, edits)
}

// verifyEdited checks the keys that edits names.
func verifyEdited(was, now parts, edits []edit) error {
	old, err := was.index()
	if err != nil {
		return err
	}

	held, err := now.index()
	if err != nil {
		return err
	}

	for _, e := range edits {
		// Defense in depth: apply refuses an encrypted value too. This check
		// stays so that a mistake in apply cannot replace one.
		if n := old[e.key]; n != nil && hasSecure(n) {
			return errEncrypted(e.key)
		}

		n := held[e.key]
		if (n == nil) != (e.value == nil) || n != nil && !sameYAML(n, e.value) {
			return fmt.Errorf("%w: key %s would not have the new value", ErrFile, shown(e.key))
		}
	}

	return nil
}

// unnamed returns the pairs of config that edits does not name.
func unnamed(config []pair, edits []edit) []pair {
	keys := named(edits)

	return slices.DeleteFunc(slices.Clone(config), func(p pair) bool { return keys[canonicalKey(p.key.Value)] })
}

// pair is one key of a mapping.
type pair struct{ key, value *yaml.Node }

// parts are the keys of a stack settings file: those of its config section,
// and the others.
type parts struct{ others, config []pair }

// index returns the value of each key of the config section. It refuses a key
// that the section has twice.
func (p parts) index() (map[string]*yaml.Node, error) {
	at := make(map[string]*yaml.Node, len(p.config))

	for _, c := range p.config {
		key := canonicalKey(c.key.Value)
		if at[key] != nil {
			return nil, errTwice(key)
		}

		at[key] = c.value
	}

	return at, nil
}

func sections(doc []byte) (parts, error) {
	var out parts

	n, err := parseYAML(doc)
	if err != nil {
		return out, err
	}

	seen := false

	for _, p := range pairs(n) {
		if p.key.Value != configKey {
			out.others = append(out.others, p)

			continue
		}

		if seen {
			return parts{}, fmt.Errorf("%w: it has the key %q twice", ErrFile, configKey)
		}

		seen = true

		if p.value.Kind != yaml.MappingNode && !isNull(p.value) {
			return parts{}, fmt.Errorf("%w: line %d is not a mapping", ErrFile, p.value.Line)
		}

		if err := checkConfigKeys(p.value); err != nil {
			return parts{}, err
		}

		out.config = pairs(p.value)
	}

	return out, nil
}

func pairs(n *yaml.Node) []pair {
	var out []pair
	for i := 0; i+1 < len(n.Content); i += 2 {
		out = append(out, pair{n.Content[i], n.Content[i+1]})
	}

	return out
}

func lookupPulumi(doc []byte, keys []string) (map[string]string, error) {
	file, err := sections(doc)
	if err != nil {
		return nil, err
	}

	at, err := file.index()
	if err != nil {
		return nil, err
	}

	found := map[string]string{}

	for _, key := range keys {
		if n := at[key]; n != nil {
			var b strings.Builder

			writeNode(&b, n)
			found[key] = b.String()
		}
	}

	return found, nil
}

// writeNode writes a text that is equal for two nodes only when they hold the
// same data.
func writeNode(b *strings.Builder, n *yaml.Node) {
	fmt.Fprintf(b, "%d %s %q [", n.Kind, n.Tag, n.Value)

	for _, c := range n.Content {
		writeNode(b, c)
	}

	b.WriteByte(']')
}
