package launcher

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// ErrRunVariable reports a run variable that the launcher does not use. The
// error holds no part of the value, because the value is secret.
var ErrRunVariable = errors.New("the run variable is not valid")

// Limits of the run variables of one job.
const (
	// MaxRunVariablesFile is the most bytes of the file with all variables.
	MaxRunVariablesFile = 64 << 10
	// MaxRunVariableTexts is the most texts that a log must not show. It is
	// lower than MaxMaskValues, because the credentials of a step need places in
	// the masker too: three tokens and MaxCredentialFiles files.
	MaxRunVariableTexts = 3840
	// MaxRunVariableName is the most bytes of a name.
	MaxRunVariableName = 256
)

// maxValueDepth is the most lists and objects that hold each other in a value.
const maxValueDepth = 64

// numberRe is the form of a number in a value.
var numberRe = regexp.MustCompile(`^-?\d+(\.\d+)?([eE][+-]?\d+)?`)

// RunVariable is one variable of a run. Value is the expression that the
// OpenTofu CLI sends, and it is secret.
type RunVariable struct {
	Name  string
	Value string
}

// RunVariables are the variables of one run after every check. Only
// NewRunVariables makes one.
type RunVariables struct {
	file  []byte
	texts []string
}

// NewRunVariables checks vars. It returns an error that wraps ErrRunVariable for
// a name that is not an identifier, a name that is there twice, a value that
// is not in the form of the OpenTofu CLI, and a limit. The error can name a
// variable and never holds a value.
func NewRunVariables(vars []RunVariable) (*RunVariables, error) {
	var file bytes.Buffer

	names := make(map[string]struct{}, len(vars))
	texts := []string{}

	for i, v := range vars {
		// The error does not hold the name: a long one would not fit in the
		// report of the phase.
		if n := identifier(v.Name); n == 0 || n != len(v.Name) || n > MaxRunVariableName {
			return nil, fmt.Errorf("%w: the name of variable %d is not an identifier of at most %d bytes",
				ErrRunVariable, i+1, MaxRunVariableName)
		}

		if _, dup := names[v.Name]; dup {
			return nil, fmt.Errorf("%w: %q is there twice", ErrRunVariable, v.Name)
		}

		names[v.Name] = struct{}{}

		hidden, err := secretTexts(v.Value)
		if err != nil {
			return nil, fmt.Errorf("variable %q: %w", v.Name, err)
		}

		texts = append(texts, hidden...)
		file.WriteString(v.Name + " = " + v.Value + "\n")
	}

	slices.Sort(texts)
	texts = slices.Compact(texts)

	if file.Len() > MaxRunVariablesFile {
		return nil, fmt.Errorf("%w: the variables need %d bytes, the limit is %d",
			ErrRunVariable, file.Len(), MaxRunVariablesFile)
	}

	if len(texts) > MaxRunVariableTexts {
		return nil, fmt.Errorf("%w: the variables have %d texts to mask in the log, the limit is %d",
			ErrRunVariable, len(texts), MaxRunVariableTexts)
	}

	if slices.ContainsFunc(texts, func(s string) bool { return len(s) > MaxMaskLen }) {
		return nil, fmt.Errorf("%w: a value has a text to mask of more than %d bytes", ErrRunVariable, MaxMaskLen)
	}

	return &RunVariables{file: file.Bytes(), texts: texts}, nil
}

// File returns a copy of the content of a .tfvars file with the variables.
func (v *RunVariables) File() []byte { return bytes.Clone(v.file) }

// Texts returns a copy of the texts that a log must not show: the expression of
// each value, and each string in it in the forms of maskForms. Numbers, booleans,
// null and texts below MinMaskLen give no text.
func (v *RunVariables) Texts() []string { return slices.Clone(v.texts) }

// badValue returns an error for a value. The reason holds no part of the value.
func badValue(reason string) error { return fmt.Errorf("%w: %s", ErrRunVariable, reason) }

// secretTexts checks value and returns the texts of it that a log must not
// show. value is a string, a number, true, false, null, or a list or an object of
// values. Any other expression, for example a template or a function call, is
// refused, so a value can never add a second variable to the file.
func secretTexts(value string) ([]string, error) {
	if !utf8.ValidString(value) {
		return nil, badValue("the value is not UTF-8 text")
	}

	r := &valueReader{rest: value, texts: nil}
	if err := r.value(0); err != nil {
		return nil, err
	}

	if r.rest != "" {
		return nil, badValue("text follows the value")
	}

	if !strings.ContainsAny(value[:1], `"[{`) {
		return nil, nil
	}

	return slices.DeleteFunc(append(r.texts, value), func(s string) bool { return len(s) < MinMaskLen }), nil
}

// valueReader reads one value. rest is the text that it did not read.
type valueReader struct {
	rest  string
	texts []string
}

// space removes white space and reports whether it had a new line.
func (r *valueReader) space() bool {
	rest := strings.TrimLeft(r.rest, " \t\n")
	line := strings.Contains(r.rest[:len(r.rest)-len(rest)], "\n")
	r.rest = rest

	return line
}

// take removes the prefix p and reports whether it was there.
func (r *valueReader) take(p string) bool {
	rest, ok := strings.CutPrefix(r.rest, p)
	r.rest = rest

	return ok
}

func (r *valueReader) value(depth int) error {
	if depth > maxValueDepth {
		return badValue("too many lists and objects hold each other")
	}

	switch {
	case r.take("["):
		return r.list(depth)
	case r.take("{"):
		return r.object(depth)
	case strings.HasPrefix(r.rest, `"`):
		return r.text()
	default:
		return r.word()
	}
}

// word reads a number, true, false or null.
func (r *valueReader) word() error {
	if number := numberRe.FindString(r.rest); number != "" {
		r.rest = r.rest[len(number):]

		return nil
	}

	word := r.rest[:identifier(r.rest)]
	if word != "true" && word != "false" && word != "null" {
		return badValue("the value is not a string, a number, a boolean, null, a list or an object")
	}

	r.rest = r.rest[len(word):]

	return nil
}

// list reads a list after its "[".
func (r *valueReader) list(depth int) error {
	r.space()

	for !r.take("]") {
		if err := r.value(depth + 1); err != nil {
			return err
		}

		r.space()

		if !r.take(",") && !strings.HasPrefix(r.rest, "]") {
			return badValue("a list has no comma or end")
		}

		r.space()
	}

	return nil
}

// object reads an object after its "{".
func (r *valueReader) object(depth int) error {
	r.space()

	for !r.take("}") {
		if err := r.key(); err != nil {
			return err
		}

		r.space()

		if !r.take("=") {
			return badValue("a key of an object has no value")
		}

		r.space()

		if err := r.value(depth + 1); err != nil {
			return err
		}

		line := r.space()
		if !r.take(",") && !line && !strings.HasPrefix(r.rest, "}") {
			return badValue("an object has no comma, new line or end")
		}

		r.space()
	}

	return nil
}

// key reads the key of an object: an identifier or a string.
func (r *valueReader) key() error {
	if strings.HasPrefix(r.rest, `"`) {
		return r.text()
	}

	n := identifier(r.rest)
	if n == 0 {
		return badValue("a key of an object is not a name or a string")
	}

	r.rest = r.rest[n:]

	return nil
}

// text reads a string with its quotes, and adds its content to the texts.
func (r *valueReader) text() error {
	var plain strings.Builder

	rest := r.rest[1:]
	for {
		c, size := utf8.DecodeRuneInString(rest)

		switch {
		case c == '"':
			written := r.rest[1 : len(r.rest)-len(rest)]
			r.rest = rest[1:]

			return r.addText(written, plain.String())
		case size == 0 || !unicode.IsPrint(c):
			return badValue("a string has no end, or a character that needs an escape")
		case c == '\\':
			decoded, n, err := escape(rest)
			if err != nil {
				return err
			}

			plain.WriteRune(decoded)

			rest = rest[n:]
		case strings.HasPrefix(rest, "$${") || strings.HasPrefix(rest, "%%{"):
			plain.WriteString(rest[1:3])

			rest = rest[3:]
		case strings.HasPrefix(rest, "${") || strings.HasPrefix(rest, "%{"):
			return badValue("a string has a template")
		default:
			plain.WriteRune(c)

			rest = rest[size:]
		}
	}
}

// addText adds the forms of one string: written with its escapes, and plain
// without them. An error message can show the line of the file, and in JSON the
// escapes of written get escapes of their own.
func (r *valueReader) addText(written, plain string) error {
	// The OpenTofu CLI sends text in this form only. OpenTofu changes any other text
	// to it before it prints it, and then no mask would match.
	if !norm.NFC.IsNormalString(plain) {
		return badValue("a string is not in the Unicode form NFC")
	}

	r.texts = append(append(r.texts, written, quotedText(written)), maskForms(plain)...)

	return nil
}

// maskForms returns the forms in which a tool prints the string s:
//
//   - s itself, with the escapes of a quoted string, with those of JSON, and with
//     two layers: a message with a quoted value can be in JSON.
//   - Each line without the space around it: OpenTofu prints a string of more than
//     one line with its own indent.
//   - The forms of each string in s, when s is a JSON object or list: OpenTofu
//     prints it as jsonencode(...), one attribute at a time.
func maskForms(s string) []string {
	quoted := quotedText(s)
	// OpenTofu writes <, > and & as they are in the JSON of a message, so the second
	// layer is not the one of jsonText.
	forms := []string{s, quoted, jsonText(s), quotedText(quoted)}

	for line := range strings.Lines(s) {
		forms = append(forms, strings.TrimSpace(line))
	}

	if start := strings.TrimSpace(s); strings.HasPrefix(start, "{") || strings.HasPrefix(start, "[") {
		// OpenTofu reads the first JSON value, ignores the text after it, and takes
		// a number of any size. A stricter reader here would miss a string that it
		// prints.
		d := json.NewDecoder(strings.NewReader(s))
		d.UseNumber()

		for {
			var v any
			if d.Decode(&v) != nil {
				break
			}

			forms = append(forms, jsonForms(v)...)
		}
	}

	return forms
}

// quotedText returns s with the escapes of a quoted string, without the quotes.
func quotedText(s string) string {
	quoted := strconv.Quote(s)

	return quoted[1 : len(quoted)-1]
}

// jsonText returns s with the escapes of a JSON string, without the quotes.
func jsonText(s string) string {
	encoded, err := json.Marshal(s)
	if err != nil {
		// Marshal does not fail for a string. The plain text is a safe mask.
		return s
	}

	return string(encoded[1 : len(encoded)-1])
}

// jsonForms returns the forms of each string in v, and of each key that is not an
// identifier. The key of an object is masked by the same rule as in an expression.
func jsonForms(v any) []string {
	var forms []string

	switch v := v.(type) {
	case string:
		return maskForms(v)
	case []any:
		for _, item := range v {
			forms = append(forms, jsonForms(item)...)
		}
	case map[string]any:
		for key, item := range v {
			if identifier(key) != len(key) {
				forms = append(forms, maskForms(key)...)
			}

			forms = append(forms, jsonForms(item)...)
		}
	default:
		// A number, a boolean and null are not masked.
	}

	return forms
}

// escape reads the escape at the start of s, and returns its character and its
// length.
func escape(s string) (rune, int, error) {
	// The lengths of the escapes \n, \uXXXX and \UXXXXXXXX.
	const short, four, eight = 2, 6, 10

	if len(s) >= short {
		if i := strings.IndexByte(`nrt"\`, s[1]); i >= 0 {
			return rune("\n\r\t\"\\"[i]), short, nil
		}
	}

	size := four
	if strings.HasPrefix(s, `\U`) {
		size = eight
	} else if !strings.HasPrefix(s, `\u`) {
		return 0, 0, badValue("a string has an unknown escape")
	}

	if len(s) < size {
		return 0, 0, badValue("a string has an escape with no end")
	}

	code, err := strconv.ParseUint(s[short:size], 16, 32)
	if err != nil || code > unicode.MaxRune || !utf8.ValidRune(rune(code)) {
		return 0, 0, badValue("a string has an escape that is not a character")
	}

	return rune(code), size, nil
}

// identifier returns the length of the identifier at the start of s, or 0.
func identifier(s string) int {
	for i, c := range s {
		start := c == '_' || unicode.In(c, unicode.L, unicode.Nl, unicode.Other_ID_Start)
		if !start && (i == 0 || c != '-' &&
			!unicode.In(c, unicode.Nd, unicode.Mn, unicode.Mc, unicode.Pc, unicode.Other_ID_Continue)) {
			return i
		}
	}

	return len(s)
}
