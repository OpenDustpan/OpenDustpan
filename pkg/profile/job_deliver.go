package profile

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"opendustpan.org/opendustpan/pkg/launcher"
)

const (
	// tokenMasks are the places in the masker of the launcher for its own tokens.
	tokenMasks = 8
	// MaxJobMasks is the most secret forms that one open for a job returns. The
	// masker of the launcher holds launcher.MaxMaskValues values. The rest is for the
	// tokens of the job and for the files.
	MaxJobMasks = launcher.MaxMaskValues - launcher.MaxCredentialFiles - tokenMasks
	// MaxJobMaskBytes is the most bytes of all forms. The launcher reads an answer of
	// at most 4 MiB, and the answer holds the forms and the exports in base64.
	MaxJobMaskBytes = 1 << 20
)

// JobValues is what the tool step of a job gets from its profiles. It holds
// secrets: do not log it.
type JobValues struct {
	Files []JobFile
	// Variables are the environment variables. None holds a secret.
	Variables map[string]string
	// Values are the values of the variables of OpenTofu, as one JSON object. It
	// is nil for another tool, and when the profiles export none.
	Values json.RawMessage
	// Secrets are the texts that a log of the step must hide: each secret that
	// feeds a file or a value, in each form that a tool prints.
	Secrets [][]byte
}

// JobFile is one file of a job. Its path goes into the variable Variable.
type JobFile struct {
	Name     string
	Variable string
	Content  []byte
}

func noJobValues() JobValues {
	return JobValues{Files: nil, Variables: nil, Values: nil, Secrets: nil}
}

// deliver returns the merged exports for a step of tool. checkJobExports passed
// them before.
func deliver(exports *jobNode, tool string) (JobValues, error) {
	out := noJobValues()
	masks := jobMasks{forms: nil, seen: map[string]bool{}, size: 0}
	size := 0

	files := childrenOf(exports, exportFiles)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		content := files[name].kids[fileKeyContent].only()

		text, isText := content.value.(string)
		variable, isName := files[name].kids[fileKeyVariable].only().value.(string)

		if !isText || !isName {
			return noJobValues(), fmt.Errorf("%w: %s must be text", ErrInvalid, exportPath(exportFiles, name))
		}

		if len(text) > launcher.MaxCredentialFileBytes {
			return noJobValues(), fmt.Errorf("%w: %s is over %d bytes",
				ErrLimit, exportPath(exportFiles, name), launcher.MaxCredentialFileBytes)
		}

		if err := masks.addLeaf(content); err != nil {
			return noJobValues(), err
		}

		size += len(text)
		out.Files = append(out.Files, JobFile{Name: name, Variable: variable, Content: []byte(text)})
	}

	for name, n := range childrenOf(exports, exportVariables) {
		text, err := variableText(n.leaf.value)
		if err != nil {
			return noJobValues(), fmt.Errorf("%s: %w", exportPath(exportVariables, name), err)
		}

		if out.Variables == nil {
			out.Variables = map[string]string{}
		}

		out.Variables[name] = text
	}

	// The JSON form can have six bytes for one byte of a value.
	encoded, err := json.Marshal(out.Variables)
	if err != nil {
		return noJobValues(), fmt.Errorf("%w: %s has no JSON form", ErrInvalid, exportPath(exportVariables))
	}

	size += len(encoded)

	if tool == string(launcher.ToolOpenTofu) {
		values, err := openTofuValues(exports, &masks)
		if err != nil {
			return noJobValues(), err
		}

		size += len(values)
		out.Values = values
	}

	if size > launcher.MaxCredentialBytes {
		return noJobValues(), fmt.Errorf(
			"%w: the exports of the job are over %d bytes",
			ErrLimit,
			launcher.MaxCredentialBytes,
		)
	}

	out.Secrets = masks.forms

	return out, nil
}

// childrenOf returns the exports of one group that a null did not remove.
func childrenOf(exports *jobNode, group string) map[string]*jobNode {
	out := map[string]*jobNode{}

	if n := exports.kids[group]; n != nil {
		for name, kid := range n.kids {
			if !kid.empty() {
				out[name] = kid
			}
		}
	}

	return out
}

// openTofuValues returns exports.opentofu as one JSON object, or nil for none.
func openTofuValues(exports *jobNode, masks *jobMasks) (json.RawMessage, error) {
	kids := childrenOf(exports, exportOpenTofu)
	if len(kids) == 0 {
		return nil, nil
	}

	values := map[string]any{}

	for _, name := range slices.Sorted(maps.Keys(kids)) {
		v, known := kids[name].plain()
		if !known {
			return nil, fmt.Errorf("%w: %s has no value", ErrInvalid, exportPath(exportOpenTofu, name))
		}

		values[name] = v

		var failed error

		kids[name].each(nil, func(_ []string, l *jobLeaf) {
			if failed == nil {
				failed = masks.addLeaf(l)
			}

		})

		if failed != nil {
			return nil, failed
		}
	}

	raw, err := json.Marshal(values)
	if err != nil {
		// The error of the encoder may quote a value, so it stays out.
		return nil, fmt.Errorf("%w: %s has no JSON form", ErrInvalid, exportPath(exportOpenTofu))
	}

	if len(raw) > launcher.MaxCredentialFileBytes {
		return nil, fmt.Errorf("%w: %s is over %d bytes as JSON",
			ErrLimit, exportPath(exportOpenTofu), launcher.MaxCredentialFileBytes)
	}

	return raw, nil
}

// jobMasks collects the texts that the log must hide, each once.
type jobMasks struct {
	forms [][]byte
	seen  map[string]bool
	// size is the number of bytes in forms.
	size int
}

// addLeaf adds each secret that feeds l, and each text in l that an expression made
// from one. A text that an expression made for another value and that l does not hold
// stays out: the tool never gets it.
func (m *jobMasks) addLeaf(l *jobLeaf) error {
	texts, err := textsOf(l.value)
	if err != nil {
		return err
	}

	for _, s := range l.marks.secrets {
		if s.derived {
			held, err := holds(texts, s.text)
			if err != nil {
				return err
			}

			if !held {
				continue
			}
		}

		if err := m.addSecret(s); err != nil {
			return err
		}
	}

	return nil
}

// addSecret adds each form of s: the text, its base64 form, each line, and the
// JSON form of the text and of each line.
func (m *jobMasks) addSecret(s *jobSecret) error {
	switch {
	case s.text == "":
		return nil
	case s.derived && len(s.text) < launcher.MinMaskLen:
		return fmt.Errorf("%w: an expression makes a text of fewer than %d bytes from the secret %s of profile %q, "+
			"so a log cannot hide it", ErrInvalid, launcher.MinMaskLen, s.path, s.from.Name)
	case len(s.text) < launcher.MinMaskLen:
		return fmt.Errorf("%w: the secret %s of profile %q has fewer than %d bytes, so a log cannot hide it",
			ErrInvalid, s.path, s.from.Name, launcher.MinMaskLen)
	default:
	}

	if err := m.add(s, s.text); err != nil {
		return err
	}

	if err := m.add(s, base64.StdEncoding.EncodeToString([]byte(s.text))); err != nil {
		return err
	}

	for _, line := range strings.FieldsFunc(s.text, func(r rune) bool { return r == '\n' || r == '\r' }) {
		if len(line) < launcher.MinMaskLen {
			continue
		}

		if err := m.add(s, line); err != nil {
			return err
		}
	}

	return nil
}

// add adds text in each form that a tool prints.
func (m *jobMasks) add(s *jobSecret, text string) error {
	forms, err := formsOf(text)
	if err != nil {
		return fmt.Errorf("the secret %s of profile %q: %w", s.path, s.from.Name, err)
	}

	for _, form := range forms {
		if m.seen[form] {
			continue
		}

		if len(form) > launcher.MaxMaskLen {
			return fmt.Errorf("%w: the secret %s of profile %q is too large for a log to hide",
				ErrLimit, s.path, s.from.Name)
		}

		if len(m.forms) >= MaxJobMasks {
			return fmt.Errorf("%w: the secrets of the job have more than %d lines and forms that a log must hide, "+
				"the last at %s of profile %q", ErrLimit, MaxJobMasks, s.path, s.from.Name)
		}

		if m.size += len(form); m.size > MaxJobMaskBytes {
			return fmt.Errorf("%w: the forms of the secrets of the job that a log must hide have more than %d bytes, "+
				"the last at %s of profile %q", ErrLimit, MaxJobMaskBytes, s.path, s.from.Name)
		}

		m.seen[form] = true
		m.forms = append(m.forms, []byte(form))
	}

	return nil
}
