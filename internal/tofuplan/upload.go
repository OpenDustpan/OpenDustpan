package tofuplan

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"io"
	"reflect"
	"strconv"
	"strings"
)

// These are comparison budgets per document, independent of the transport
// limit. Count object names and delimiters too, even for empty containers.
// The tokens limit the memory: many small values cost far more than their text.
// A real display has about 8 bytes for each token, so an ordinary one of about
// 4 MiB passes.
const (
	maxDisplayBytes  = 8 << 20
	maxDisplayTokens = 500_000
	maxDisplayDepth  = 64
	maxNumberBytes   = 1024
	exponentBits     = 32
)

// EqualUploadDisplays compares the complete uploaded and independently
// rendered JSON documents. It neither authenticates the render nor proves
// saved plan mode. Even a match must never authorize an upload. False means that
// the displays differ, or that one of them is not valid, has another version of
// the tool or of the format, or is over a limit. So false is no proof of a forged
// display. A display after MarkTexts is not equal to a new render.
func EqualUploadDisplays(uploaded, rendered []byte) bool {
	want := readDisplay(rendered)
	if want == nil {
		return false
	}

	got := readDisplay(uploaded)

	return reflect.DeepEqual(got, want)
}

func readDisplay(raw []byte) map[string]any {
	if len(raw) > maxDisplayBytes {
		return nil
	}

	// jsontext rejects duplicate decoded names and invalid Unicode by default.
	reader := displayReader{dec: jsontext.NewDecoder(bytes.NewReader(raw)), remaining: maxDisplayTokens}
	value, ok := reader.value()
	if !ok {
		return nil
	}

	if _, err := reader.dec.ReadToken(); !errors.Is(err, io.EOF) {
		return nil
	}

	doc, ok := value.(map[string]any)
	if !ok || doc["format_version"] != "1.2" || doc["terraform_version"] != "1.12.12" {
		return nil
	}

	if _, ok := doc["planned_values"].(map[string]any); !ok {
		return nil
	}

	return doc
}

type displayReader struct {
	dec       *jsontext.Decoder
	remaining int
}

func (r *displayReader) token() (jsontext.Token, bool) {
	if r.remaining == 0 {
		return jsontext.Token{}, false
	}

	r.remaining--
	tok, err := r.dec.ReadToken()

	return tok, err == nil && r.dec.StackDepth() <= maxDisplayDepth
}

func (r *displayReader) value() (any, bool) {
	tok, ok := r.token()
	if !ok {
		return nil, false
	}

	switch tok.Kind() {
	case '{':
		return r.object()
	case '[':
		return r.array()
	case '0':
		return displayNumber(tok.String())
	case '"':
		return tok.String(), true
	case 't', 'f':
		return tok.Bool(), true
	case 'n':
		return nil, true
	case jsontext.KindInvalid, jsontext.KindEndObject, jsontext.KindEndArray:
		return nil, false
	}

	return nil, false
}

func (r *displayReader) object() (any, bool) {
	obj := make(map[string]any)

	for {
		key, ok := r.token()
		if !ok {
			return nil, false
		}

		if key.Kind() == '}' {
			return obj, true
		}

		name := key.String()
		value, valid := r.value()
		if !valid {
			return nil, false
		}

		obj[name] = value
	}
}

func (r *displayReader) array() (any, bool) {
	var values []any

	for r.dec.PeekKind() != ']' {
		value, ok := r.value()
		if !ok {
			return nil, false
		}

		values = append(values, value)
	}

	_, ok := r.token()

	return values, ok
}

type decimal struct {
	digits string
	power  int64
}

// displayNumber receives a validated JSON number. Keep the decimal power
// separate so even a short input like 1e999999999 cannot expand in memory.
func displayNumber(raw string) (decimal, bool) {
	if len(raw) > maxNumberBytes {
		return decimal{digits: "", power: 0}, false
	}

	var power int64

	if i := strings.IndexAny(raw, "eE"); i >= 0 {
		n, err := strconv.ParseInt(raw[i+1:], 10, exponentBits)
		if err != nil {
			return decimal{digits: "", power: 0}, false
		}

		power = n
		raw = raw[:i]
	}

	unsigned, negative := strings.CutPrefix(raw, "-")
	whole, fraction, _ := strings.Cut(unsigned, ".")
	digits := strings.TrimLeft(whole+fraction, "0")
	if digits == "" {
		return decimal{digits: "", power: 0}, true
	}

	significant := strings.TrimRight(digits, "0")
	power += int64(len(digits) - len(significant) - len(fraction))

	if negative {
		significant = "-" + significant
	}

	return decimal{digits: significant, power: power}, true
}
