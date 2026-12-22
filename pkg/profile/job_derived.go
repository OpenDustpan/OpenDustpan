package profile

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// maxDerivedTexts is the most texts that one expression may make from secrets.
const maxDerivedTexts = 1024

var (
	// quotedLiteralRe and numberLiteralRe find the literals of an expression, and
	// wordRe finds its names. A document holds them in plain text, so none of them
	// is a secret.
	quotedLiteralRe = regexp.MustCompile("\"(?:[^\"\\\\]|\\\\.)*\"|'(?:[^'\\\\]|\\\\.)*'|`[^`]*`")
	numberLiteralRe = regexp.MustCompile(`\b[0-9][0-9.]*\b`)
	wordRe          = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)
)

// markDerived adds each text of value that inner made from a secret to the marks of
// leaf. marks are those of the reads of inner. Such a text can be another text than
// the secret, for example its upper case or a part of it, and a log must hide it too.
//
// It leaves out a literal of inner, which the document shows, and a value or a key at
// the reads: it is public, or the marks of the reads hold its secrets already.
func (o *ownValues) markDerived(leaf *jobLeaf, inner string, reads [][]string, marks jobMarks, value any) error {
	if len(marks.secrets) == 0 {
		return nil
	}

	texts, err := textsOf(value)
	if err != nil {
		return err
	}

	size := 0
	for text := range texts {
		size += len(text)
	}

	if err := o.eval.pay((len(texts) + size/256) * len(marks.secrets)); err != nil {
		return err
	}

	known := o.tree.knownTexts(reads)
	for _, quoted := range quotedLiteralRe.FindAllString(inner, -1) {
		known[quoted[1:len(quoted)-1]] = true
	}

	for _, number := range numberLiteralRe.FindAllString(inner, -1) {
		known[number] = true
	}

	words := map[string]bool{}
	for _, word := range wordRe.FindAllString(inner, -1) {
		words[word] = true
	}

	have := map[string]bool{"": true}
	for _, s := range leaf.marks.secrets {
		have[s.text] = true
	}

	added := 0

	for _, text := range slices.Sorted(maps.Keys(texts)) {
		if have[text] || known[text] || texts[text] && words[text] {
			continue
		}

		if added++; added > maxDerivedTexts {
			return fmt.Errorf("%w: profile %q has an expression that makes more than %d texts from a secret",
				ErrLimit, o.rev.at.Name, maxDerivedTexts)
		}

		leaf.marks.secrets = append(leaf.marks.secrets,
			&jobSecret{path: marks.secrets[0].path, from: marks.secrets[0].from, text: text, derived: true})
	}

	return nil
}

// knownTexts returns the texts and the keys at the reads.
func (n *jobNode) knownTexts(reads [][]string) map[string]bool {
	out := map[string]bool{}

	for _, ref := range reads {
		at := n

		for _, seg := range ref {
			if at == nil || at.leaf != nil {
				break
			}

			at = at.kids[seg]
		}

		if at == nil {
			continue
		}

		at.each(nil, func(path []string, l *jobLeaf) {
			for _, key := range path {
				out[key] = true
			}

			texts, err := textsOf(l.value)
			if err != nil {
				return
			}

			for text := range texts {
				out[text] = true
			}
		})
	}

	return out
}

// textsOf returns each text, number and key in v, as JSON shows it with no quotes.
// The value is true for a text that is only a key. A boolean and a null are no text.
func textsOf(v any) (map[string]bool, error) {
	out := map[string]bool{}

	return out, addTexts(out, v)
}

func addTexts(out map[string]bool, v any) error {
	switch t := v.(type) {
	case nil, bool:
		return nil
	case string:
		out[t] = false

		return nil
	case json.Number:
		out[t.String()] = false

		return nil
	case []any:
		for _, item := range t {
			if err := addTexts(out, item); err != nil {
				return err
			}
		}

		return nil
	case map[string]any:
		for key, item := range t {
			if _, found := out[key]; !found {
				out[key] = true
			}

			if err := addTexts(out, item); err != nil {
				return err
			}
		}

		return nil
	default:
	}

	// A number or another type of Go. The tool gets its JSON form.
	raw, err := json.Marshal(v)
	if err != nil {
		// The error of the encoder may quote the value, so it stays out.
		return fmt.Errorf("%w: an expression gave a value with no JSON form", ErrInvalid)
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()

	var plain any
	if err := dec.Decode(&plain); err != nil {
		return fmt.Errorf("%w: an expression gave a value with no JSON form", ErrInvalid)
	}

	return addTexts(out, plain)
}

// formsOf returns text as a tool can print it: as it is, and in its two JSON forms.
// Some tools write <, > and & with an escape in JSON, and some do not. JSON has no
// invalid UTF-8, so a tool gets such a byte as the replacement character.
func formsOf(text string) ([]string, error) {
	forms := []string{text}
	if !utf8.ValidString(text) {
		forms = append(forms, string([]rune(text)))
	}

	for _, html := range []bool{true, false} {
		var buf bytes.Buffer

		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(html)

		if err := enc.Encode(text); err != nil {
			// The error of the encoder may quote the value, so it stays out.
			return nil, fmt.Errorf("%w: a secret has no JSON form", ErrInvalid)
		}

		quoted := strings.TrimSuffix(buf.String(), "\n")
		forms = append(forms, quoted[1:len(quoted)-1])
	}

	return forms, nil
}

// holds reports whether a text of texts holds text in one of its forms.
func holds(texts map[string]bool, text string) (bool, error) {
	forms, err := formsOf(text)
	if err != nil {
		return false, err
	}

	for have := range texts {
		if slices.ContainsFunc(forms, func(form string) bool { return strings.Contains(have, form) }) {
			return true, nil
		}
	}

	return false, nil
}
