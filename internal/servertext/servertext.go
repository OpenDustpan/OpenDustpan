// Package servertext makes the text of a server safe to print for a client
// command. A server, or a proxy before it, can send back what the client sent.
// The package removes each credential of the client from an answer and from an
// error text, then removes the hidden runes, then limits the length.
//
// It finds a credential as it is, in base64 (also inside the credential of a
// Basic header), with JSON or percent escapes, and split by white space or
// hidden runes. It does not find a part of a credential, or an encoding that a
// server selects to hide the credential.
package servertext

import (
	"encoding/base64"
	"strings"
	"unicode"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
)

const (
	// Removed takes the place of a credential.
	Removed = "[credential removed]"
	// Cut ends a text that was longer than MaxText.
	Cut = " [text cut]"
	// MaxText is the largest number of bytes of a cleaned text, without Cut.
	MaxText = 2048

	// minSecret is the shortest credential that the filter removes at each
	// place. A shorter one can be a part of a usual word, so the filter removes
	// it only directly after the name of its scheme.
	minSecret = 8
	// maxLevel is the number of escape layers that the filter reads through,
	// for example a JSON text inside a JSON text.
	maxLevel = 3

	schemeBearer = "Bearer"
	schemeBasic  = "Basic"
)

// form is one written form of a credential, with no white space and no hidden
// rune.
type form struct {
	runes []rune
	// encoded is true for a base64 form. The characters at its ends hold bits
	// of the credential too, so the filter removes the complete base64 word.
	encoded bool
	// word is true for a short credential after its scheme. It matches only
	// when no more word characters follow.
	word bool
}

// Filter removes a set of credentials from a text. The zero value removes
// nothing.
type Filter struct {
	// forms holds the forms by their first rune, so that the scan of a large
	// answer compares only the forms that can match.
	forms map[rune][]form
	// ascii holds each ASCII rune that is a key of forms.
	ascii [utf8.RuneSelf]bool
}

// New returns the filter of the access tokens in tokens. It ignores an empty
// token.
func New(tokens ...string) *Filter {
	f := &Filter{forms: map[rune][]form{}, ascii: [utf8.RuneSelf]bool{}}
	for _, token := range tokens {
		f.add(schemeBearer, token)
	}

	return f
}

// addHeader adds the credential of an Authorization or Proxy-Authorization
// header value. For Basic it adds the user and password pair, and the
// password alone.
func (f *Filter) addHeader(value string) {
	scheme, credential, ok := strings.Cut(strings.TrimSpace(value), " ")
	if !ok {
		f.add(schemeBearer, value)

		return
	}

	f.add(scheme, credential)

	if !strings.EqualFold(scheme, schemeBasic) {
		return
	}

	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(credential))
	if err != nil {
		return
	}

	if _, password, ok := strings.Cut(string(raw), ":"); ok {
		f.add(schemeBasic, password)
	}
}

// add adds the forms of one credential.
func (f *Filter) add(scheme, secret string) {
	plain := visible(secret)

	switch {
	case len(plain) == 0:
		return
	case len(plain) < minSecret:
		f.addForm(form{runes: append(visible(scheme), plain...), encoded: false, word: true})

		return
	}

	f.addForm(form{runes: plain, encoded: false, word: false})

	for _, encoding := range []*base64.Encoding{base64.RawStdEncoding, base64.RawURLEncoding} {
		for pad := range 3 {
			f.addForm(form{runes: encodedCore(encoding, pad, string(plain)), encoded: true, word: false})
		}
	}
}

func (f *Filter) addForm(add form) {
	first := add.runes[0]
	if first < utf8.RuneSelf {
		f.ascii[first] = true
	}

	f.forms[first] = append(f.forms[first], add)
}

// encodedCore returns the base64 characters that only secret decides, when pad
// bytes of another text, for example a user name, come before it.
func encodedCore(encoding *base64.Encoding, pad int, secret string) []rune {
	const (
		byteBits = 8
		charBits = 6
	)

	all := encoding.EncodeToString([]byte(strings.Repeat("\x00", pad) + secret))
	start := (pad*byteBits + charBits - 1) / charBits
	end := (pad + len(secret)) * byteBits / charBits

	return []rune(all[start:end])
}

// visible returns the runes of s that a match compares.
func visible(s string) []rune {
	var out []rune

	for _, r := range s {
		if !skipped(r) {
			out = append(out, r)
		}
	}

	return out
}

func skipped(r rune) bool {
	return unicode.IsSpace(r) || ident.IsHiddenRune(r)
}

// Redact returns text with Removed in place of each credential. A text with no
// credential comes back without a change.
func (f *Filter) Redact(text string) string {
	var out strings.Builder

	// A text with no escape character reads the same at each level.
	levels := 0
	if strings.ContainsAny(text, `\%`) {
		levels = maxLevel
	}

	kept := 0

	for i := 0; i < len(text); {
		start, end := f.match(text, i, levels)
		if end < 0 {
			i++

			continue
		}

		out.WriteString(text[kept:max(start, kept)])
		out.WriteString(Removed)

		kept, i = end, end
	}

	if kept == 0 {
		return text
	}

	out.WriteString(text[kept:])

	return out.String()
}

// match returns the bounds of the longest credential that starts at i, or an
// end of -1. It reads the text through at most levels layers of escapes.
func (f *Filter) match(text string, i, levels int) (int, int) {
	start, end := i, -1

	if c := text[i]; c < utf8.RuneSelf && c != '\\' && c != '%' && !f.ascii[c] {
		return start, end
	}

	for level := range levels + 1 {
		first, _ := read(text, i, level)

		for _, candidate := range f.forms[first] {
			if from, to := candidate.match(text, i, level); to > end {
				start, end = from, to
			}
		}
	}

	return start, end
}

func (m *form) match(text string, i, level int) (int, int) {
	end := i

	for n, want := range m.runes {
		got, next := read(text, end, level)
		// A match starts with a rune of the credential, never with a skipped one.
		for n > 0 && next > end && skipped(got) {
			end = next
			got, next = read(text, end, level)
		}

		if next == end || got != want {
			return i, -1
		}

		end = next
	}

	if m.word && end < len(text) && wordByte(text[end]) {
		return i, -1
	}

	if !m.encoded {
		return i, end
	}

	for i > 0 && wordByte(text[i-1]) {
		i--
	}

	for end < len(text) && wordByte(text[end]) {
		end++
	}

	return i, end
}

// wordByte reports whether c can be a part of a base64 word or of a token.
func wordByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("+/-_=", c) >= 0
}

// read returns the rune at i after level layers of escapes, and the index after
// it. At the end of text it returns i.
func read(text string, i, level int) (rune, int) {
	if level == 0 {
		r, size := utf8.DecodeRuneInString(text[i:])

		return r, i + size
	}

	first, next := read(text, i, level-1)
	if next == i {
		return first, i
	}

	switch first {
	case '%':
		if r, end, ok := readHex(text, next, level-1, 2); ok {
			return r, end
		}
	case '\\':
		return readEscape(text, next, level-1)
	}

	return first, next
}

// readEscape reads the part of a JSON escape after its backslash.
func readEscape(text string, i, level int) (rune, int) {
	const unicodeDigits = 4

	r, next := read(text, i, level)

	switch {
	case next == i:
		return '\\', i
	case r == 'u':
		if got, end, ok := readHex(text, next, level, unicodeDigits); ok {
			return got, end
		}
	case r == '"' || r == '\\' || r == '/':
		return r, next
	case strings.ContainsRune("bfnrt", r):
		// Each of these stands for a control character, and a match skips them all.
		return '\n', next
	}

	return '\\', i
}

func readHex(text string, i, level, digits int) (rune, int, bool) {
	const (
		hexBits = 4
		letters = 10
	)

	var value rune

	for range digits {
		r, next := read(text, i, level)

		switch {
		case next == i:
			return 0, i, false
		case r >= '0' && r <= '9':
			r -= '0'
		case r >= 'a' && r <= 'f':
			r += letters - 'a'
		case r >= 'A' && r <= 'F':
			r += letters - 'A'
		default:
			return 0, i, false
		}

		value = value<<hexBits | r
		i = next
	}

	return value, i, true
}

// Text returns text ready to print: with no credential, no hidden rune, and at
// most MaxText bytes before Cut. The order is important. A cut before the
// removal could keep the first part of a credential, and that part would not
// match.
func (f *Filter) Text(text string) string {
	clean := strings.Map(func(r rune) rune {
		if ident.IsHiddenRune(r) {
			return -1
		}

		return r
	}, f.Redact(text))

	if len(clean) <= MaxText {
		return clean
	}

	end := MaxText
	for end > 0 && !utf8.RuneStart(clean[end]) {
		end--
	}

	return clean[:end] + Cut
}
