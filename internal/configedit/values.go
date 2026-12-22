package configedit

import (
	"encoding/json"
	"fmt"

	"go.yaml.in/yaml/v3"
)

// Value is the value of one key of a config file.
type Value struct {
	// JSON is the value as JSON. It is nil for a secret.
	JSON []byte
	// Secret reports whether the file has the value in its encrypted form, or
	// an encrypted value inside it.
	Secret bool
}

// Values returns the value of each key of keys that doc has. A nil doc is a file
// that does not exist, and has no key. It never returns a value that the file
// has in its encrypted form. A number that JSON cannot write, for example 0x10,
// is its text. The errors wrap ErrInvalid or ErrFile, and name no value.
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

func valuesTofu(doc []byte, keys []string) (map[string]Value, error) {
	texts, err := lookupTofu(doc, keys)
	if err != nil {
		return nil, err
	}

	found := make(map[string]Value, len(texts))
	for k, text := range texts {
		found[k] = Value{JSON: []byte(text), Secret: false}
	}

	return found, nil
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

		text, err := json.Marshal(plainOf(n))
		if err != nil {
			return nil, fmt.Errorf("%w: the value of key %s has no form in JSON", ErrFile, shown(key))
		}

		found[key] = Value{JSON: text, Secret: false}
	}

	return found, nil
}

// plainOf returns the data of n for a JSON encoder. The parser of the file
// refuses an alias and a tag, so n is a scalar, a list or a mapping.
func plainOf(n *yaml.Node) any {
	switch n.Kind {
	case yaml.MappingNode:
		m := make(map[string]any, len(n.Content)/2)
		for _, p := range pairs(n) {
			m[p.key.Value] = plainOf(p.value)
		}

		return m
	case yaml.SequenceNode:
		list := make([]any, 0, len(n.Content))
		for _, c := range n.Content {
			list = append(list, plainOf(c))
		}

		return list
	case yaml.DocumentNode, yaml.AliasNode, yaml.ScalarNode:
		return scalarOf(n)
	}

	return n.Value
}

func scalarOf(n *yaml.Node) any {
	switch n.Tag {
	case "!!null":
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
	}

	return n.Value
}
