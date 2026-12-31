// Package configedit changes single keys of the config file of a unit and
// keeps every other byte of the file. It has no I/O.
//
// It edits two formats: an OpenTofu variables file (*.tfvars.json) and a
// Pulumi stack settings file (Pulumi.<stack>.yaml). An editor finds the bytes
// of one key and replaces only them. Then it parses the old and the new file
// and refuses the edit when anything but the named keys differs.
//
// No error of the package holds a value of an edit or of a file.
package configedit

import (
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
)

var (
	// ErrInvalid means that a key or a value of the edit is not valid. The
	// caller can send a different edit.
	ErrInvalid = errors.New("the edit is not valid")
	// ErrFile means that the editor cannot change the file and keep the rest
	// of it, for example because the file does not parse or has a key twice.
	ErrFile = errors.New("the file cannot be edited")
	// ErrSecret means that the edit would replace a secret value of the file,
	// or would write one.
	ErrSecret = errors.New("the edit names a secret value")
)

// MaxFileBytes is the size of the largest file that the package edits.
const MaxFileBytes = 1 << 20

const (
	// maxKeys is the most keys of one edit, the same number as the limit of a
	// job.
	maxKeys = 256
	// maxSpace is the most bytes of space before a key that a new key gets too.
	// The editor writes this space one time for each new key.
	maxSpace = 1024
	// maxShownKey is the most bytes of a key of a file in an error.
	maxShownKey = 200
)

// Format is the format of a config file.
type Format int

// The formats. The zero value is not a format.
const (
	// FormatTofuVariables is a *.tfvars.json file. A key is the name of a
	// variable.
	FormatTofuVariables Format = iota + 1
	// FormatPulumiSettings is a Pulumi.<stack>.yaml file. A key is a name in
	// its config section, for example app:size.
	FormatPulumiSettings
)

// FormatOf returns the format of the file at p, from its name. It returns
// false for each other file, also for the project file Pulumi.yaml.
func FormatOf(p string) (Format, bool) {
	name := path.Base(p)

	if stem, ok := strings.CutSuffix(name, ".tfvars.json"); ok && stem != "" {
		return FormatTofuVariables, true
	}

	if rest, ok := strings.CutPrefix(name, "Pulumi."); ok {
		if stack, ok := strings.CutSuffix(rest, ".yaml"); ok && stack != "" {
			return FormatPulumiSettings, true
		}
	}

	return 0, false
}

// editor changes the files of one format.
type editor struct {
	// checkKey refuses a key that is not valid in the format.
	checkKey func(key string) error
	// checkValue refuses a new value that the format cannot hold.
	checkValue func(v *value) error
	// apply changes the keys of edits in doc. A nil doc is a missing file.
	apply func(doc []byte, edits []edit) ([]byte, error)
	// verify refuses the change from before to after when a key that edits
	// does not name differs, or when a key of edits has a different value.
	verify func(before, after []byte, edits []edit) error
	// lookup returns a text for the value of each key of keys that doc holds.
	// Two values are equal when their texts are equal.
	lookup func(doc []byte, keys []string) (map[string]string, error)
	// values returns the value of each key of keys that doc holds.
	values func(doc []byte, keys []string) (map[string]Value, error)
}

// edit is one key and its new value. A nil value deletes the key.
type edit struct {
	key   string
	value *value
}

func (f Format) editor() (editor, error) {
	switch f {
	case FormatTofuVariables:
		return editor{
			checkKey:   checkTofuKey,
			checkValue: checkTofuValue,
			apply:      applyTofu,
			verify:     verifyTofu,
			lookup:     lookupTofu,
			values:     valuesTofu,
		}, nil
	case FormatPulumiSettings:
		return editor{
			checkKey: checkPulumiKey, checkValue: checkPulumiValue, apply: applyPulumi, verify: verifyPulumi,
			lookup: lookupPulumi, values: valuesPulumi,
		}, nil
	default:
		var none editor

		return none, fmt.Errorf("%w: unknown format", ErrFile)
	}
}

// Check checks the keys and the values of an edit without the file. Each value
// is JSON, and null deletes the key. It returns an error that wraps ErrInvalid
// or ErrSecret and names the first key that fails.
func Check(f Format, keys map[string][]byte) error {
	_, _, err := parseEdits(f, keys)

	return err
}

// Apply returns doc with the new value of each key of keys. A nil doc is a
// file that does not exist, and Apply makes its content. The result equals doc
// when the edit changes nothing, so it is nil for a delete in a missing file. The
// errors wrap ErrInvalid, ErrFile or ErrSecret.
func Apply(f Format, doc []byte, keys map[string][]byte) ([]byte, error) {
	ed, edits, err := parseEdits(f, keys)
	if err != nil {
		return nil, err
	}

	err = checkSize(doc)
	if err != nil {
		return nil, err
	}

	// A delete in a file that does not exist makes no file.
	if doc == nil && deletesOnly(edits) {
		return nil, nil
	}

	out, err := ed.apply(doc, edits)
	if err != nil {
		return nil, err
	}

	err = checkSize(out)
	if err != nil {
		return nil, err
	}

	// Defense in depth: apply changes only the bytes of the named keys. This
	// check parses both files and does not rely on the positions that apply
	// computed.
	err = ed.verify(doc, out, edits)
	if err != nil {
		return nil, err
	}

	return out, nil
}

// Verify refuses the change of a file from before to after when it is not the
// edit of keys: a key that keys does not name differs, or a key of keys does not
// have its new value. It compares the data and not the bytes, so it accepts a
// change of a comment. A nil before is a file that did not exist. The errors
// wrap ErrInvalid, ErrFile or ErrSecret.
func Verify(f Format, before, after []byte, keys map[string][]byte) error {
	ed, edits, err := parseEdits(f, keys)
	if err != nil {
		return err
	}

	err = checkSize(before)
	if err != nil {
		return err
	}

	err = checkSize(after)
	if err != nil {
		return err
	}

	if after == nil {
		if before == nil && deletesOnly(edits) {
			return nil
		}

		return fmt.Errorf("%w: the edit would remove the file", ErrFile)
	}

	return ed.verify(before, after, edits)
}

// deletesOnly reports whether each edit deletes its key.
func deletesOnly(edits []edit) bool {
	return !slices.ContainsFunc(edits, func(e edit) bool { return e.value != nil })
}

// named returns the keys of edits.
func named(edits []edit) map[string]bool {
	keys := make(map[string]bool, len(edits))
	for _, e := range edits {
		keys[e.key] = true
	}

	return keys
}

// Changed returns the names in keys whose values differ between base and head,
// in order. A nil file does not exist. A difference in space, comments or
// quotes is no change. A value that has the same data in a different form, for
// example 1.0 and 1, or an object with its keys in a different order, counts as
// a change, so that no change stays hidden. The errors wrap ErrInvalid or
// ErrFile.
func Changed(f Format, base, head []byte, keys []string) ([]string, error) {
	ed, err := f.editor()
	if err != nil {
		return nil, err
	}

	old, err := lookup(ed, base, keys)
	if err != nil {
		return nil, err
	}

	now, err := lookup(ed, head, keys)
	if err != nil {
		return nil, err
	}

	var changed []string

	for _, k := range slices.Sorted(slices.Values(keys)) {
		was, had := old[k]
		is, has := now[k]

		if had != has || was != is {
			changed = append(changed, k)
		}
	}

	return slices.Compact(changed), nil
}

func lookup(ed editor, doc []byte, keys []string) (map[string]string, error) {
	for _, k := range keys {
		if err := ed.checkKey(k); err != nil {
			return nil, err
		}
	}

	if err := checkSize(doc); err != nil {
		return nil, err
	}

	return ed.lookup(doc, keys)
}

// shown returns key in quotes for an error. It cuts a long key, because the text
// comes from the file.
func shown(key string) string {
	if len(key) > maxShownKey {
		return fmt.Sprintf("%.200q...", key)
	}

	return strconv.Quote(key)
}

func errTwice(key string) error {
	return fmt.Errorf("%w: it has the key %s twice", ErrFile, shown(key))
}

func checkSpace(n int) error {
	if n > maxSpace {
		return fmt.Errorf("%w: it has more than %d bytes of space before a key", ErrFile, maxSpace)
	}

	return nil
}

func checkSize(doc []byte) error {
	if len(doc) > MaxFileBytes {
		return fmt.Errorf("%w: it has more than %d bytes", ErrFile, MaxFileBytes)
	}

	return nil
}

// parseEdits checks the keys and the values, and returns them in the order of
// the keys, so that the same edit always makes the same bytes.
func parseEdits(f Format, keys map[string][]byte) (editor, []edit, error) {
	var none editor

	ed, err := f.editor()
	if err != nil {
		return none, nil, err
	}

	if len(keys) == 0 {
		return none, nil, fmt.Errorf("%w: it names no key", ErrInvalid)
	}

	// Defense in depth: the job service limits the keys of a job too. This check
	// stays so that the work of this package has a limit for each caller.
	if len(keys) > maxKeys {
		return none, nil, fmt.Errorf("%w: it names more than %d keys", ErrInvalid, maxKeys)
	}

	edits := make([]edit, 0, len(keys))

	for _, k := range slices.Sorted(maps.Keys(keys)) {
		if err := ed.checkKey(k); err != nil {
			return none, nil, err
		}

		v, err := parseValue(keys[k])
		if err != nil {
			return none, nil, fmt.Errorf("key %s: %w", shown(k), err)
		}

		if v.kind == kindNull {
			edits = append(edits, edit{key: k, value: nil})

			continue
		}

		if err := ed.checkValue(v); err != nil {
			return none, nil, fmt.Errorf("key %s: %w", shown(k), err)
		}

		edits = append(edits, edit{key: k, value: v})
	}

	return ed, edits, nil
}
