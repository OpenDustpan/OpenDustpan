package configedit

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

const (
	// configKey is the section of a stack settings file that an edit changes.
	configKey = "config"
	// secureKey marks an encrypted value.
	secureKey = "secure"
	// newIndent is the indent of the first key of a config section.
	newIndent = "  "
)

// pulumiKey is a config key: the namespace, one ':' and the name.
var pulumiKey = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_./-]*:[A-Za-z0-9_][A-Za-z0-9_./-]*$`)

// pulumiEditor edits a Pulumi.<stack>.yaml file.
type pulumiEditor struct{}

func (pulumiEditor) checkKey(key string) error {
	if !pulumiKey.MatchString(key) {
		return fmt.Errorf("%w: key %q is not <namespace>:<name>", ErrInvalid, key)
	}

	return nil
}

// checkValue refuses a value with the key secure at any level. The Pulumi CLI
// reads such a value as ciphertext, and a person can write a secret there by
// mistake.
func (pulumiEditor) checkValue(v *value) error {
	if v.hasKey(secureKey) {
		return fmt.Errorf("%w: a value with the key %q", ErrSecret, secureKey)
	}

	return nil
}

func (pulumiEditor) apply(doc []byte, edits []edit) ([]byte, error) {
	var out []byte

	if doc != nil {
		// The result of a change that does nothing is doc and not nil.
		out = append([]byte{}, doc...)
	}

	for _, e := range edits {
		next, err := applyPulumi(out, e)
		if err != nil {
			return nil, err
		}

		out = next
	}

	return out, nil
}

func applyPulumi(doc []byte, e edit) ([]byte, error) {
	s, err := parseSettings(doc)
	if err != nil {
		return nil, err
	}

	i := s.config.find(e.key)
	if i >= 0 && hasSecure(s.config.entries[i].value) {
		return nil, fmt.Errorf("%w: key %q is encrypted in the file", ErrSecret, e.key)
	}

	switch {
	case e.value == nil && i < 0, i >= 0 && e.value != nil && sameYAML(s.config.entries[i].value, e.value):
		return doc, nil
	case e.value == nil:
		return s.remove(i), nil
	case i >= 0:
		return s.replace(i, e.value.render(quoteYAML))
	default:
		return s.insert(e.key + ": " + e.value.render(quoteYAML))
	}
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

func (m *mapping) find(key string) int {
	return slices.IndexFunc(m.entries, func(e entry) bool { return canonicalKey(e.key.Value) == key })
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

	if root == nil {
		return s, nil
	}

	s.root, err = s.blockMapping(root, len(s.lines))
	if err != nil {
		return nil, err
	}

	s.configAt = s.root.find(configKey)
	if s.configAt < 0 {
		return s, nil
	}

	section := s.root.entries[s.configAt]
	if isNull(section.value) || section.value.Kind == yaml.MappingNode && len(section.value.Content) == 0 {
		return s, nil
	}

	s.config, err = s.blockMapping(section.value, section.end)

	return s, err
}

// parseYAML returns the root mapping of doc, or nil for a file with no
// content. It refuses what a plain edit of lines could break: an anchor, an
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
		return nil, nil //nolint:nilnil // A file with no content has no root and is no error.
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
		return nil, nil //nolint:nilnil // A file with no content has no root and is no error.
	}

	if root.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%w: it is not one YAML mapping", ErrFile)
	}

	return root, checkPlain(root)
}

// checkPlain refuses an anchor, an alias and a tag at each level of n.
func checkPlain(n *yaml.Node) error {
	if n.Anchor != "" || n.Kind == yaml.AliasNode || n.Style&yaml.TaggedStyle != 0 {
		return fmt.Errorf("%w: line %d has an anchor, an alias or a tag", ErrFile, n.Line)
	}

	for _, c := range n.Content {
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
			return mapping{}, fmt.Errorf("%w: it has the key %q twice", ErrFile, name)
		}

		seen[name] = true
		e.end = s.trimEnd(e, m.indent)
		m.entries = append(m.entries, e)
	}

	return m, nil
}

// trimEnd returns the end of e without the empty lines and the comments that
// follow its value. They belong to the next key.
func (s *settings) trimEnd(e entry, indent int) int {
	end := e.end

	for end > e.first+1 {
		line := s.lines[end-1]
		text := strings.TrimLeft(line, " ")

		if strings.TrimSpace(line) != "" && (text[0] != '#' || len(line)-len(text) > indent) {
			break
		}

		end--
	}

	return end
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

func (s *settings) join(from, to int, lines ...string) []byte {
	// The last line of a file can have no line end. A line after it needs one.
	if from > 0 && len(lines) > 0 && !strings.HasSuffix(s.lines[from-1], "\n") {
		s.lines[from-1] += s.lineEnd()
	}

	return []byte(strings.Join(slices.Replace(slices.Clone(s.lines), from, to, lines...), ""))
}

// remove deletes the lines of entry i of the config section.
func (s *settings) remove(i int) []byte {
	e := s.config.entries[i]

	return s.join(e.first, e.end)
}

// replace writes text as the value of entry i of the config section. It keeps
// the key, and a comment after a value on one line.
func (s *settings) replace(i int, text string) ([]byte, error) {
	e := s.config.entries[i]
	line := s.lines[e.first]
	body := strings.TrimRight(line, "\r\n")
	head := line[:keyEnd(line, s.config.indent, e.key)]
	tail := ""

	if comment := e.value.LineComment; comment != "" && e.end == e.first+1 {
		before, ok := strings.CutSuffix(body, comment)
		if !ok {
			return nil, fmt.Errorf("%w: line %d has a comment in a form that is not supported", ErrFile, e.key.Line)
		}

		tail = before[len(strings.TrimRight(before, " \t")):] + comment
	}

	return s.join(e.first, e.end, head+" "+text+tail+line[len(body):]), nil
}

// insert puts text at the end of the config section, and makes the section
// when the file has none.
func (s *settings) insert(text string) ([]byte, error) {
	if n := len(s.config.entries); n > 0 {
		at := s.config.entries[n-1].end

		return s.join(at, at, strings.Repeat(" ", s.config.indent)+text+s.lineEnd()), nil
	}

	added := []string{newIndent + text + s.lineEnd()}

	if s.configAt < 0 {
		return s.join(len(s.lines), len(s.lines), append([]string{configKey + ":" + s.lineEnd()}, added...)...), nil
	}

	section := s.root.entries[s.configAt]
	if section.end != section.first+1 {
		return nil, fmt.Errorf("%w: line %d has a config section in a form that is not supported",
			ErrFile, section.key.Line)
	}

	line := s.lines[section.first]
	rest := line[keyEnd(line, s.root.indent, section.key):]
	head := line

	// An empty section can be written as {}.
	if section.value.Kind == yaml.MappingNode {
		head = strings.TrimSuffix(line, rest) + strings.Replace(rest, " {}", "", 1)
	}

	return s.join(section.first, section.end, append([]string{head}, added...)...), nil
}

func isNull(n *yaml.Node) bool { return n.Kind == yaml.ScalarNode && n.Tag == "!!null" }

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
	switch k {
	case kindString:
		return []string{"!!str"}
	case kindNumber:
		return []string{"!!int", "!!float"}
	case kindBool:
		return []string{"!!bool"}
	case kindNull:
		return []string{"!!null"}
	case kindArray, kindObject:
	default:
	}

	return nil
}

// sameNode reports whether a and b hold the same data, whatever their format.
func sameNode(a, b *yaml.Node) bool {
	return a.Kind == b.Kind && a.Tag == b.Tag && a.Value == b.Value && slices.EqualFunc(a.Content, b.Content, sameNode)
}

// verify reads both files with the YAML parser only. It does not use the lines
// that apply worked with.
func (pulumiEditor) verify(before, after []byte, edits []edit) error {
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

	for _, e := range edits {
		if !holds(now.config, e) {
			return fmt.Errorf("%w: key %q would not have the new value", ErrFile, e.key)
		}
	}

	return nil
}

// unnamed returns the pairs of config that edits does not name.
func unnamed(config []pair, edits []edit) []pair {
	return slices.DeleteFunc(slices.Clone(config), func(p pair) bool {
		return slices.ContainsFunc(edits, func(e edit) bool { return e.key == canonicalKey(p.key.Value) })
	})
}

// holds reports whether config has the key of e one time with its value, or
// not at all when e deletes it.
func holds(config []pair, e edit) bool {
	found := slices.DeleteFunc(slices.Clone(config), func(p pair) bool { return canonicalKey(p.key.Value) != e.key })
	if e.value == nil {
		return len(found) == 0
	}

	return len(found) == 1 && sameYAML(found[0].value, e.value)
}

// pair is one key of a mapping.
type pair struct{ key, value *yaml.Node }

// parts are the keys of a stack settings file: those of its config section,
// and the others.
type parts struct{ others, config []pair }

func sections(doc []byte) (parts, error) {
	var out parts

	n, err := parseYAML(doc)
	if err != nil || n == nil {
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

		if p.value.Kind == yaml.MappingNode {
			out.config = pairs(p.value)
		} else if !isNull(p.value) {
			return parts{}, fmt.Errorf("%w: line %d is not a mapping", ErrFile, p.value.Line)
		}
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

func (pulumiEditor) lookup(doc []byte, keys []string) (map[string]string, error) {
	file, err := sections(doc)
	if err != nil {
		return nil, err
	}

	found := map[string]string{}

	for _, p := range file.config {
		key := canonicalKey(p.key.Value)
		if !slices.Contains(keys, key) {
			continue
		}

		if _, twice := found[key]; twice {
			return nil, fmt.Errorf("%w: it has the key %q twice", ErrFile, key)
		}

		found[key] = nodeText(p.value)
	}

	return found, nil
}

// nodeText returns a text that is equal for two nodes only when they hold the
// same data.
func nodeText(n *yaml.Node) string {
	var b strings.Builder

	fmt.Fprintf(&b, "%d %s %q [", n.Kind, n.Tag, n.Value)

	for _, c := range n.Content {
		b.WriteString(nodeText(c))
	}

	b.WriteByte(']')

	return b.String()
}
