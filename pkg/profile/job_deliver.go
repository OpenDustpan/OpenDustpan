package profile

import (
	"context"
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
	// masker of the launcher holds launcher.MaxMaskValues values. The rest is for
	// the run variables, the tokens of the job and the files.
	MaxJobMasks = launcher.MaxMaskValues - launcher.MaxRunVariableTexts - launcher.MaxCredentialFiles - tokenMasks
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
	// Withheld names each export that is left out, because it needs a secret
	// that the phase of the job does not get.
	Withheld []string
}

// JobFile is one file of a job. Its path goes into the variable Variable.
type JobFile struct {
	Name     string
	Variable string
	Content  []byte
}

func noJobValues() JobValues {
	return JobValues{Files: nil, Variables: nil, Values: nil, Secrets: nil, Withheld: nil}
}

// deliver returns the merged exports for a step of tool. checkJobExports passed
// them before.
func (e *jobEval) deliver(ctx context.Context, exports *jobNode, tool string) (JobValues, error) {
	out := noJobValues()
	out.Withheld = withhold(exports, tool)
	masks := jobMasks{eval: e, forms: nil, seen: map[string]bool{}, added: map[*jobSecret]bool{}, size: 0}

	files, size, err := filesOf(ctx, exports, &masks)
	if err != nil {
		return noJobValues(), err
	}

	variables, encoded, err := variablesOf(exports)
	if err != nil {
		return noJobValues(), err
	}

	out.Files, out.Variables = files, variables
	size += encoded

	if tool == string(launcher.ToolOpenTofu) {
		if out.Values, err = openTofuValues(ctx, exports, &masks); err != nil {
			return noJobValues(), err
		}

		size += len(out.Values)
	}

	if size > launcher.MaxCredentialBytes {
		return noJobValues(), fmt.Errorf("%w: the exports of the job are over %d bytes",
			ErrLimit, launcher.MaxCredentialBytes)
	}

	out.Secrets = masks.forms

	return out, nil
}

// withhold removes each file, and for OpenTofu each variable, that needs a value the
// job does not get, and returns their names. It removes the whole export: a part
// of a value, or the value of a profile that it replaced, would be a silent
// change.
func withhold(exports *jobNode, tool string) []string {
	var out []string

	groups := []string{exportFiles}
	if tool == string(launcher.ToolOpenTofu) {
		groups = append(groups, exportOpenTofu)
	}

	for _, group := range groups {
		held := exports.kids[group]
		if held == nil {
			continue
		}

		// childrenOf returns a copy, so the removal is in held.
		kids := childrenOf(exports, group)

		for _, name := range slices.Sorted(maps.Keys(kids)) {
			if kids[name].needsUnknown() {
				delete(held.kids, name)
				out = append(out, exportPath(group, name))
			}
		}
	}

	return out
}

// filesOf returns exports.files and the number of bytes in them.
func filesOf(ctx context.Context, exports *jobNode, masks *jobMasks) ([]JobFile, int, error) {
	var out []JobFile

	size, files := 0, childrenOf(exports, exportFiles)

	for _, name := range slices.Sorted(maps.Keys(files)) {
		content, named := files[name].kid(fileKeyContent).only(), files[name].kid(fileKeyVariable).only()
		if content == nil || named == nil {
			return nil, 0, fmt.Errorf("%w: %s must hold a content and a variable",
				ErrInvalid, exportPath(exportFiles, name))
		}

		// Defense in depth: withhold removed each such file. This check stays so
		// that an unknown value is never an empty file.
		if content.unknown || named.unknown {
			return nil, 0, fmt.Errorf("%w: %s has no value", ErrInvalid, exportPath(exportFiles, name))
		}

		text, isText := content.value.(string)
		variable, isName := named.value.(string)

		if !isText || !isName {
			return nil, 0, fmt.Errorf("%w: %s must be text", ErrInvalid, exportPath(exportFiles, name))
		}

		if len(text) > launcher.MaxCredentialFileBytes {
			return nil, 0, fmt.Errorf("%w: %s is over %d bytes",
				ErrLimit, exportPath(exportFiles, name), launcher.MaxCredentialFileBytes)
		}

		if err := masks.addLeaf(ctx, content); err != nil {
			return nil, 0, err
		}

		size += len(text)
		out = append(out, JobFile{Name: name, Variable: variable, Content: []byte(text)})
	}

	return out, size, nil
}

// variablesOf returns exports.variables and the number of bytes in their JSON form,
// which can have six bytes for one byte of a value.
func variablesOf(exports *jobNode) (map[string]string, int, error) {
	var out map[string]string

	for name, n := range childrenOf(exports, exportVariables) {
		// Defense in depth: checkJobExports refuses a variable that reads a
		// secret. This check stays so that an unknown value is never an empty one.
		if n.needsUnknown() {
			return nil, 0, fmt.Errorf("%w: %s", ErrSecretVariable, exportPath(exportVariables, name))
		}

		text, err := variableText(n.leaf.value)
		if err != nil {
			return nil, 0, fmt.Errorf("%s: %w", exportPath(exportVariables, name), err)
		}

		if out == nil {
			out = map[string]string{}
		}

		out[name] = text
	}

	encoded, err := json.Marshal(out)
	if err != nil {
		return nil, 0, fmt.Errorf("%w: %s has no JSON form", ErrInvalid, exportPath(exportVariables))
	}

	return out, len(encoded), nil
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
func openTofuValues(ctx context.Context, exports *jobNode, masks *jobMasks) (json.RawMessage, error) {
	kids := childrenOf(exports, exportOpenTofu)
	if len(kids) == 0 {
		return nil, nil
	}

	values := map[string]any{}

	for _, name := range slices.Sorted(maps.Keys(kids)) {
		// Defense in depth: withhold removed each such variable. This check stays so
		// that no variable loses a part of its value in silence.
		v, known := kids[name].plain()
		if !known || kids[name].needsUnknown() {
			return nil, fmt.Errorf("%w: %s has no value", ErrInvalid, exportPath(exportOpenTofu, name))
		}

		values[name] = v

		var failed error

		kids[name].each(nil, func(_ []string, l *jobLeaf) {
			if failed == nil {
				failed = masks.addLeaf(ctx, l)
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
	eval  *jobEval
	forms [][]byte
	seen  map[string]bool
	// added holds each secret whose forms are in forms.
	added map[*jobSecret]bool
	// size is the number of bytes in forms.
	size int
}

// addLeaf adds each secret that feeds l, and each text in l that an expression made
// from one. A text that an expression made for another value and that l cannot hold
// stays out: the tool never gets it.
func (m *jobMasks) addLeaf(ctx context.Context, l *jobLeaf) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("deliver the profiles of a job: %w", err)
	}

	texts, err := textsOf(l.value)
	if err != nil {
		return err
	}

	search := textCost(texts)
	if err := m.eval.pay(search + len(l.marks.secrets)); err != nil {
		return err
	}

	for _, s := range l.marks.secrets {
		if m.added[s] {
			continue
		}

		held, err := m.holds(texts, s, search)
		if err != nil {
			return err
		}

		if !held {
			continue
		}

		if err := m.addSecret(s); err != nil {
			return err
		}

		m.added[s] = true
	}

	return nil
}

// holds reports whether the log must hide s for a value with the texts. The job pays
// search for each text that it looks for.
func (m *jobMasks) holds(texts map[string]bool, s *jobSecret, search int) (bool, error) {
	if !s.derived {
		return true, nil
	}

	if err := m.eval.pay(search); err != nil {
		return false, err
	}

	return mayHold(texts, s), nil
}

// addSecret adds each form of s in each spelling: the text, its base64 form, each line,
// and the JSON form of the text and of each line.
func (m *jobMasks) addSecret(s *jobSecret) error {
	if s.text == "" {
		return nil
	}

	for _, text := range spellingsOf(s.text) {
		if err := m.addSpelling(s, text); err != nil {
			return err
		}
	}

	return nil
}

// addSpelling adds the forms of text, one spelling of s. Each spelling must be long
// enough: the NFC text can be shorter than the text of the profile.
func (m *jobMasks) addSpelling(s *jobSecret, text string) error {
	switch {
	case s.derived && len(text) < launcher.MinMaskLen:
		return fmt.Errorf("%w: an expression makes a text of fewer than %d bytes from the secret %s of profile %q, "+
			"so a log cannot hide it", ErrInvalid, launcher.MinMaskLen, s.path, s.from.Name)
	case len(text) < launcher.MinMaskLen:
		return fmt.Errorf("%w: the secret %s of profile %q has fewer than %d bytes, so a log cannot hide it",
			ErrInvalid, s.path, s.from.Name, launcher.MinMaskLen)
	default:
	}

	if err := m.add(s, text); err != nil {
		return err
	}

	if err := m.add(s, base64.StdEncoding.EncodeToString([]byte(text))); err != nil {
		return err
	}

	for _, line := range strings.FieldsFunc(text, func(r rune) bool { return r == '\n' || r == '\r' }) {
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
