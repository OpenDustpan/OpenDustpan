package configedit

import (
	"encoding/json"
	"fmt"
	"strings"

	"go.yaml.in/yaml/v3"
	"golang.org/x/text/unicode/norm"
)

// Value is the value of one key of a config file.
type Value struct {
	// JSON is the value as JSON. It is nil for a secret. See Visible for its
	// escapes.
	JSON []byte
	// Secret reports whether the file has the value in its encrypted form, or
	// an encrypted value inside it.
	Secret bool
}

// Values returns the value of each key of keys that doc has. A nil doc is a file
// that does not exist, and has no key. It never returns a value that the file
// has in its encrypted form. A number that JSON cannot write, for example 0x10,
// 017, 1_000 or .inf, is its text. The errors wrap ErrInvalid or ErrFile, and name no value.
func Values(f Format, doc []byte, keys []string) (map[string]Value, error) {
	ed, err := f.editor()
	if err != nil {
		return nil, err
	}

	for _, k := range keys {
		if keyErr := ed.checkKey(k); keyErr != nil {
			return nil, keyErr
		}
	}

	if doc == nil {
		return map[string]Value{}, nil
	}

	if sizeErr := checkSize(doc); sizeErr != nil {
		return nil, sizeErr
	}

	return ed.values(doc, keys)
}

// Visible returns the JSON text raw with a JSON escape in place of each
// character that shows as nothing, for example one that changes the direction of
// the text, so that a person who reads raw sees it. The value stays the same.
func Visible(raw []byte) []byte {
	var b strings.Builder

	// Such a character is only in a text: JSON allows no other place for it. The
	// spaces between the tokens stay.
	for _, r := range string(raw) {
		switch {
		case r == '\n' || r == '\t' || r == '\r' || !isBlank(r):
			b.WriteRune(r)
		default:
			escapeJSON(&b, r)
		}
	}

	return []byte(b.String())
}

func valuesTofu(doc []byte, keys []string) (map[string]Value, error) {
	texts, err := lookupTofu(doc, keys)
	if err != nil {
		return nil, err
	}

	found := make(map[string]Value, len(texts))
	for k, text := range texts {
		d := json.NewDecoder(strings.NewReader(text))
		// A number can be too large for a float.
		d.UseNumber()

		if err := checkKeys(d); err != nil {
			return nil, err
		}

		found[k] = Value{JSON: Visible([]byte(text)), Secret: false}
	}

	return found, nil
}

// checkKeys reads one value of d, which is valid JSON. It refuses an object that
// has a key twice, also in two Unicode forms: a reader of the answer sees only one
// of the two values.
func checkKeys(d *json.Decoder) error {
	open, err := d.Token()
	if err != nil {
		return fmt.Errorf("%w: it is not JSON", ErrFile)
	}

	if open != json.Delim('{') && open != json.Delim('[') {
		return nil
	}

	seen := map[string]bool{}

	for d.More() {
		if open == json.Delim('{') {
			if err := checkNewKey(d, seen); err != nil {
				return err
			}
		}

		if err := checkKeys(d); err != nil {
			return err
		}
	}

	if _, err := d.Token(); err != nil {
		return fmt.Errorf("%w: it is not JSON", ErrFile)
	}

	return nil
}

// checkNewKey reads a key of d, and adds it to seen.
func checkNewKey(d *json.Decoder, seen map[string]bool) error {
	key, err := d.Token()
	if err != nil {
		return fmt.Errorf("%w: it is not JSON", ErrFile)
	}

	name := norm.NFC.String(fmt.Sprint(key))
	if seen[name] {
		// The key is a part of the value, so the error does not name it.
		return fmt.Errorf("%w: a value has a key twice", ErrFile)
	}

	seen[name] = true

	return nil
}

func valuesPulumi(doc []byte, keys []string) (map[string]Value, error) {
	file, err := sections(doc)
	if err != nil {
		return nil, err
	}

	at, err := file.index()
	if err != nil {
		return nil, err
	}

	found := make(map[string]Value, len(keys))

	for _, key := range keys {
		n := at[key]
		if n == nil {
			continue
		}

		if hasSecure(n) {
			found[key] = Value{JSON: nil, Secret: true}

			continue
		}

		plain, err := plainOf(n)
		if err != nil {
			return nil, err
		}

		text, err := json.Marshal(plain)
		if err != nil {
			return nil, fmt.Errorf("%w: the value of key %s has no form in JSON", ErrFile, shown(key))
		}

		found[key] = Value{JSON: Visible(text), Secret: false}
	}

	return found, nil
}

// plainOf returns the data of n for a JSON encoder. The parser of the file
// refuses an alias and a tag, so n is a scalar, a list or a mapping. A mapping
// that has a key twice, or a key that is not a scalar, has no one form in JSON.
func plainOf(n *yaml.Node) (any, error) {
	switch n.Kind {
	case yaml.MappingNode:
		return plainMapping(n)
	case yaml.SequenceNode:
		list := make([]any, 0, len(n.Content))

		for _, c := range n.Content {
			item, err := plainOf(c)
			if err != nil {
				return nil, err
			}

			list = append(list, item)
		}

		return list, nil
	case yaml.DocumentNode, yaml.AliasNode, yaml.ScalarNode:
		return scalarOf(n), nil
	}

	return n.Value, nil
}

func plainMapping(n *yaml.Node) (map[string]any, error) {
	m, seen := map[string]any{}, map[string]bool{}

	for _, p := range pairs(n) {
		name := norm.NFC.String(p.key.Value)
		if p.key.Kind != yaml.ScalarNode || seen[name] {
			return nil, fmt.Errorf("%w: a value has a key twice, or a key that is not a text", ErrFile)
		}

		seen[name] = true

		item, err := plainOf(p.value)
		if err != nil {
			return nil, err
		}

		m[p.key.Value] = item
	}

	return m, nil
}

func scalarOf(n *yaml.Node) any {
	switch n.Tag {
	case tagNull:
		return nil
	case "!!bool":
		var b bool
		if n.Decode(&b) == nil {
			return b
		}
	case "!!int", "!!float":
		// The text of the number stays, so that no digit is lost.
		if json.Valid([]byte(n.Value)) {
			return json.Number(n.Value)
		}
	default:
		// The value is a text.
	}

	return n.Value
}
