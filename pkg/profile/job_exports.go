package profile

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"opendustpan.org/opendustpan/pkg/launcher"
)

// maxRunVariableBytes is the longest value of one variable of exports.variables.
const maxRunVariableBytes = 32 << 10

// openTofuNameRe is the shape of the name of an OpenTofu variable.
var openTofuNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,127}$`)

// jobExports checks the merged exports of a job, for a unit of tool.
type jobExports struct {
	root *jobNode
	// names maps each variable to the export that sets it.
	names map[string]string
}

// checkJobExports refuses each export that a job must not deliver to a step of
// tool. It names the export and never a value. A value that is unknown at the
// start of a job gets the checks that need no value.
func checkJobExports(exports *jobNode, tool string) error {
	c := jobExports{root: exports, names: map[string]string{}}

	if err := c.files(); err != nil {
		return err
	}

	if err := c.variables(); err != nil {
		return err
	}

	if tool != string(launcher.ToolOpenTofu) {
		return nil
	}

	return c.openTofu()
}

// group returns the keys of one group of exports, in order.
func (c *jobExports) group(name string) (map[string]*jobNode, []string, error) {
	n := c.root.kids[name]
	if n == nil {
		return nil, nil, nil
	}

	if n.leaf != nil {
		return nil, nil, fmt.Errorf("%w: %s must be a map of names", ErrInvalid, exportPath(name))
	}

	return n.kids, slices.Sorted(maps.Keys(n.kids)), nil
}

// claim records that the export at path sets the variable.
func (c *jobExports) claim(variable, path string) error {
	if other, dup := c.names[variable]; dup {
		return fmt.Errorf("%w: %s and %s both set the variable %s", ErrInvalid, other, path, variable)
	}

	c.names[variable] = path

	return nil
}

func (c *jobExports) files() error {
	kids, names, err := c.group(exportFiles)
	if err != nil {
		return err
	}

	if err := c.countFiles(); err != nil {
		return err
	}

	for _, name := range names {
		if kids[name].empty() {
			continue // A null of a narrower profile removed the file.
		}

		if err := c.file(name, kids[name]); err != nil {
			return err
		}
	}

	return nil
}

// countFiles refuses more files than the launcher writes for one step.
func (c *jobExports) countFiles() error {
	kids, _, err := c.group(exportFiles)
	if err != nil {
		return err
	}

	count := 0

	for _, kid := range kids {
		if !kid.empty() {
			count++
		}
	}

	if count > launcher.MaxCredentialFiles {
		return fmt.Errorf(
			"%w: the profiles of the job export more than %d files",
			ErrLimit,
			launcher.MaxCredentialFiles,
		)
	}

	return nil
}

// file checks one file.
//
// Defense in depth: the save checks the shape of each file too. This check
// stays, because a merge makes a file from two profiles, and because a stored
// document may come from a backup.
func (c *jobExports) file(name string, n *jobNode) error {
	path := exportPath(exportFiles, name)
	if !fileNameRe.MatchString(name) || strings.Contains(name, "..") {
		return fmt.Errorf("%w: %s has a name that is not a file name", ErrInvalid, truncate(path))
	}

	if n == nil {
		return fmt.Errorf("%w: %s has no value", ErrInvalid, path)
	}

	variable, content := n.kids[fileKeyVariable].only(), n.kids[fileKeyContent].only()
	if len(n.kids) != pairSize || variable == nil || content == nil {
		return fmt.Errorf("%w: %s must hold only %q and %q", ErrInvalid, path, fileKeyVariable, fileKeyContent)
	}

	text, ok := variable.value.(string)
	if !ok || len(variable.marks.secrets) > 0 {
		return fmt.Errorf("%w: %s needs a %q of plain text", ErrInvalid, path, fileKeyVariable)
	}

	if err := CheckFileVariable(text); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}

	if err := checkFileContent(content); err != nil {
		return fmt.Errorf("%s.%s: %w", path, fileKeyContent, err)
	}

	return c.claim(text, path)
}

// checkFileContent refuses a content that is not text or that reads no secret.
func checkFileContent(l *jobLeaf) error {
	if _, ok := l.value.(string); !ok && !l.unknown {
		return fmt.Errorf("%w: the content must be text", ErrInvalid)
	}

	if len(l.marks.secrets) == 0 {
		return fmt.Errorf("%w: the content must read a secret", ErrInvalid)
	}

	return nil
}

// empty reports a node with no leaves after nulls removed its values. A
// nested removal leaves the path in the tree. An unknown leaf still counts.
func (n *jobNode) empty() bool {
	if n == nil {
		return true
	}
	if n.leaf != nil {
		return false
	}

	for _, kid := range n.kids {
		if !kid.empty() {
			return false
		}
	}

	return true
}

// kid returns the node of key below n, or nil for no node.
func (n *jobNode) kid(key string) *jobNode {
	if n == nil {
		return nil
	}

	return n.kids[key]
}

// only returns the leaf of n, or nil for a map or no node.
func (n *jobNode) only() *jobLeaf {
	if n == nil {
		return nil
	}

	return n.leaf
}

func (c *jobExports) variables() error {
	kids, names, err := c.group(exportVariables)
	if err != nil {
		return err
	}

	for _, name := range names {
		n, path := kids[name], exportPath(exportVariables, name)
		if n.empty() {
			continue // A null of a narrower profile removed the variable.
		}

		if err = CheckRunVariable(name); err != nil {
			return fmt.Errorf("%s: %w", exportPath(exportVariables), err)
		}

		leaf := n.only()
		if leaf == nil {
			return fmt.Errorf("%w: %s must be text, a number or a boolean", ErrInvalid, path)
		}

		if len(leaf.marks.secrets) > 0 {
			return fmt.Errorf("%w: %s", ErrSecretVariable, path)
		}

		if _, err = variableText(leaf.value); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}

		if err := c.claim(name, path); err != nil {
			return err
		}
	}

	return nil
}

// variableText returns the text of a variable: text as it is, and a number or
// a boolean as JSON.
func variableText(v any) (string, error) {
	var text string

	switch EvalKindOf(v) {
	case EvalString:
		s, ok := v.(string)
		if !ok {
			return "", fmt.Errorf("%w: the value must be text, a number or a boolean", ErrInvalid)
		}

		text = s
	case EvalNumber, EvalBoolean:
		raw, err := json.Marshal(v)
		if err != nil {
			return "", fmt.Errorf("%w: the value has no JSON form", ErrInvalid)
		}

		text = string(raw)
	default:
		return "", fmt.Errorf("%w: the value must be text, a number or a boolean", ErrInvalid)
	}

	if strings.ContainsRune(text, 0) {
		return "", fmt.Errorf("%w: the value holds a NUL byte", ErrInvalid)
	}

	if len(text) > maxRunVariableBytes {
		return "", fmt.Errorf("%w: the value is over %d bytes", ErrLimit, maxRunVariableBytes)
	}

	return text, nil
}

// checkBothPhases refuses a variable of OpenTofu that reads a secret with an access.
// An apply takes its variables from the saved plan. So it would get a read secret, and
// its log could not hide it, because the open of the apply does not decrypt it. It would
// never get a write secret.
func checkBothPhases(marks jobMarks, path string) error {
	for _, s := range marks.secrets {
		if s.access != "" {
			return fmt.Errorf(
				"%w: %s reads the secret %s of profile %q, which has %s: %s. An apply takes its variables "+
					"from the plan: remove the access, or export the secret in %s",
				ErrInvalid,
				path,
				s.path,
				s.from.Name,
				keyEntryAccess,
				s.access,
				exportPath(exportFiles),
			)
		}
	}

	return nil
}

func (c *jobExports) openTofu() error {
	kids, names, err := c.group(exportOpenTofu)
	if err != nil {
		return err
	}

	for _, name := range names {
		if kids[name].empty() {
			continue // A narrower profile removed the variable.
		}

		path := exportPath(exportOpenTofu, truncate(name))
		if !openTofuNameRe.MatchString(name) {
			return fmt.Errorf("%w: %s is not the name of an OpenTofu variable", ErrInvalid, path)
		}

		// OpenTofu writes each variable to its plan and may write it to its
		// state.
		marks := kids[name].read(nil).marks
		if marks.never {
			return fmt.Errorf("%w: %s, because OpenTofu stores its variables", ErrNeverStore, path)
		}

		if refused := checkBothPhases(marks, path); refused != nil {
			return refused
		}

		if v, ok := kids[name].plain(); ok {
			if _, err = json.Marshal(v); err != nil {
				return fmt.Errorf("%w: %s has no JSON form", ErrInvalid, path)
			}
		}
	}

	return nil
}
