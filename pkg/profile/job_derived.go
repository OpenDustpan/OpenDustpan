package profile

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// maxDerivedTexts is the most texts that all expressions of one job may make from
// secrets. The open compares each one with the values that it delivers.
const maxDerivedTexts = 1024

var (
	// quotedLiteralRe and numberLiteralRe find the literals of an expression, and
	// wordRe finds its names. A document holds them in plain text, so none of them
	// is a secret.
	quotedLiteralRe = regexp.MustCompile("\"(?:[^\"\\\\]|\\\\.)*\"|'(?:[^'\\\\]|\\\\.)*'|`[^`]*`")
	numberLiteralRe = regexp.MustCompile(`\b\d[0-9.]*\b`)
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

	known := o.tree.knownTexts(reads)
	if err := o.eval.pay(textCost(texts) + textCost(known) + len(leaf.marks.secrets)); err != nil {
		return err
	}

	words := literalsOf(inner, known)

	known[""] = true
	for _, s := range leaf.marks.secrets {
		known[s.text] = true
	}

	for _, text := range slices.Sorted(maps.Keys(texts)) {
		if known[text] || texts[text] && words[text] {
			continue
		}

		o.eval.derived++
		if o.eval.derived > maxDerivedTexts {
			return fmt.Errorf(
				"%w: the expressions of the job make more than %d texts from secrets, the last in profile %q",
				ErrLimit,
				maxDerivedTexts,
				o.rev.at.Name,
			)
		}

		forms, err := formsOf(text)
		if err != nil {
			return err
		}

		leaf.marks.put(&jobSecret{
			path: marks.secrets[0].path, from: marks.secrets[0].from, access: marks.secrets[0].access,
			text: text, derived: true,
			exact: !slices.ContainsFunc(forms, func(form string) bool { return form != text }),
		})
	}

	return nil
}

// literalsOf puts the texts and the numbers that inner holds in known, and returns
// the names in inner.
func literalsOf(inner string, known map[string]bool) map[string]bool {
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

	return words
}

// textCost is the work to compare texts with a set.
func textCost(texts map[string]bool) int {
	size := 0
	for text := range texts {
		size += len(text)
	}

	return len(texts) + size/expressionWork
}

// knownTexts returns the texts and the keys at the reads.
func (n *jobNode) knownTexts(reads [][]string) map[string]bool {
	out := map[string]bool{}

	// Two reads can be below one leaf, so the leaves are a set.
	for leaf := range n.leavesAt(reads, out) {
		texts, err := textsOf(leaf.value)
		if err != nil {
			continue
		}

		for text := range texts {
			out[text] = true
		}
	}

	return out
}

// leavesAt returns the leaves at the reads, and puts the keys below each read in keys.
func (n *jobNode) leavesAt(reads [][]string, keys map[string]bool) map[*jobLeaf]bool {
	out := map[*jobLeaf]bool{}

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
				keys[key] = true
			}

			out[l] = true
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
		return addMapTexts(out, t)
	default:
		plain, err := jsonForm(v)
		if err != nil {
			return err
		}

		return addTexts(out, plain)
	}
}

func addMapTexts(out map[string]bool, m map[string]any) error {
	for key, item := range m {
		if _, found := out[key]; !found {
			out[key] = true
		}

		if err := addTexts(out, item); err != nil {
			return err
		}
	}

	return nil
}

// jsonForm returns a number or another type of Go as the tool gets it.
func jsonForm(v any) (any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		// The error of the encoder may quote the value, so it stays out.
		return nil, fmt.Errorf("%w: an expression gave a value with no JSON form", ErrInvalid)
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()

	var plain any
	if err := dec.Decode(&plain); err != nil {
		return nil, fmt.Errorf("%w: an expression gave a value with no JSON form", ErrInvalid)
	}

	return plain, nil
}

// formsOf returns text as a tool can print it: as it is, and in its two JSON forms.
// Some tools write <, > and & with an escape in JSON, and some do not. The encoder
// writes a byte that is not UTF-8 as the replacement character, as the tool gets it.
func formsOf(text string) ([]string, error) {
	var forms []string

	for _, spelling := range spellingsOf(text) {
		forms = append(forms, spelling)

		for _, html := range []bool{true, false} {
			form, err := quotedForm(spelling, html)
			if err != nil {
				return nil, err
			}

			forms = append(forms, form)
		}
	}

	return forms, nil
}

// spellingsOf returns text and, when it is another text, its Unicode form NFC. OpenTofu
// changes each string to NFC, for example a letter with a separate accent to one
// character.
func spellingsOf(text string) []string {
	return slices.Compact([]string{text, norm.NFC.String(text)})
}

// quotedForm returns text as a JSON encoder writes it, with no outer quotes.
func quotedForm(text string, html bool) (string, error) {
	var buf bytes.Buffer

	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(html)

	if err := enc.Encode(text); err != nil {
		// The error of the encoder may quote the value, so it stays out.
		return "", fmt.Errorf("%w: a secret has no JSON form", ErrInvalid)
	}

	quoted := strings.TrimSuffix(buf.String(), "\n")

	return quoted[1 : len(quoted)-1], nil
}

// mayHold reports whether a text of texts can hold the text of s. An exact text is the
// same after each JSON encoding, so a search finds it. It reports true for any other
// text: the value can hold it after two encodings or more.
func mayHold(texts map[string]bool, s *jobSecret) bool {
	if !s.exact {
		return true
	}

	for have := range texts {
		if strings.Contains(have, s.text) {
			return true
		}
	}

	return false
}
