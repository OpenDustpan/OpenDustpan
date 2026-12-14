package profile

import (
	"fmt"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"

	"opendustpan.org/opendustpan/pkg/launcher"
)

const (
	fileKeyVariable = "variable"
	fileKeyContent  = "content"
)

// fileNameRe is the allowlist of a credential file name in exports.files. The
// name is used as a file name in a step, so it holds no separator and no
// upper-case letter.
var fileNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

// parseFiles checks the map n of exports.files: each key is a file name, and
// each value holds exactly the keys variable and content. The variable must be
// on the allowlist of CheckFileVariable, and no two entries may name one
// variable. The content must be one reference into values, with the rules of a
// secret field of exports.proxy.
func parseFiles(d *Document, n *yaml.Node) error {
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("%w: exports.files must be a map of file names to entries", ErrInvalid)
	}

	if len(n.Content)/pairSize > launcher.MaxCredentialFiles {
		return fmt.Errorf("%w: exports.files holds more than %d files", ErrInvalid, launcher.MaxCredentialFiles)
	}

	seenVars := map[string]string{}

	for i := 0; i+1 < len(n.Content); i += pairSize {
		name := n.Content[i].Value
		if err := parseFile(d, name, n.Content[i+1], seenVars); err != nil {
			return err
		}
	}

	return nil
}

// parseFile checks one entry of exports.files. seenVars maps each variable of
// the entries before to its file name, and parseFile adds its own variable.
func parseFile(d *Document, name string, n *yaml.Node, seenVars map[string]string) error {
	if !fileNameRe.MatchString(name) || strings.Contains(name, "..") {
		return fmt.Errorf("%w: exports.files: %q is not a file name: use 1 to 63 of a-z, 0-9, \".\", \"_\" "+
			"and \"-\", start with a letter or a digit, and do not use \"..\"", ErrInvalid, truncate(name))
	}

	path := "exports.files." + name

	if err := checkFileKeys(path, n); err != nil {
		return err
	}

	v := mapGet(n, fileKeyVariable)
	if v == nil || v.Kind != yaml.ScalarNode || v.Tag != tagStr {
		return fmt.Errorf("%w: %s needs a %q of text", ErrInvalid, path, fileKeyVariable)
	}

	if err := CheckFileVariable(v.Value); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}

	if other, dup := seenVars[v.Value]; dup {
		return fmt.Errorf("%w: %s and exports.files.%s both name the variable %s",
			ErrInvalid, path, other, v.Value)
	}

	seenVars[v.Value] = name

	c := mapGet(n, fileKeyContent)
	if c == nil {
		return fmt.Errorf("%w: %s needs a %q", ErrInvalid, path, fileKeyContent)
	}

	// The empty type gives no text rule for a header or a basic user: the content
	// of a file can hold any text. The secret rule of the field stays.
	_, err := d.proxyField(path+"."+fileKeyContent, "", fieldSecretRef, c)

	return err
}

// checkFileKeys checks that the entry n at path is a map that holds only the
// keys variable and content.
func checkFileKeys(path string, n *yaml.Node) error {
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("%w: %s must be a map with %q and %q", ErrInvalid, path, fileKeyVariable, fileKeyContent)
	}

	for i := 0; i+1 < len(n.Content); i += pairSize {
		switch k := n.Content[i].Value; k {
		case fileKeyVariable, fileKeyContent:
		default:
			return fmt.Errorf("%w: %s: unknown key %q, use only %q and %q",
				ErrInvalid, path, truncate(k), fileKeyVariable, fileKeyContent)
		}
	}

	return nil
}
