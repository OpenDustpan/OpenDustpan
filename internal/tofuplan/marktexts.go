package tofuplan

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"

	"opendustpan.org/opendustpan/internal/planread"
	"opendustpan.org/opendustpan/internal/plansummary"
	"opendustpan.org/opendustpan/pkg/launcher"
)

// largeValue is the size from which the search in one value looks at the context before
// each text.
const largeValue = 1 << 20

// MarkTexts reads the plan that `tofu show -json` writes, and returns it with the
// sensitive mark of OpenTofu on each value that contains one of texts. The summary then
// masks the value, still shows that it changes, and a reveal shows it.
//
// It marks the values of the resource changes, of the drift and of the output changes. A
// text in a key of a map marks the whole map, because a mark cannot hide a key. An
// address of a resource has no mark, so launcher.MaskText replaces the text there. Two
// resources can then have the same address, so a reader must not identify a resource by an
// address of the result. Decode refuses such an address. The
// other parts of the plan stay as they are: no reader shows a value of them.
//
// It refuses a plan that is above planread.MaxBytes with its marks, and an address above
// planread.MaxAddress, with plansummary.ErrPlanTooLarge. A plan can still be above another
// limit of the summary, for example the count of sensitive values. The summary then shows
// nothing of it.
//
// A text below launcher.MinMaskLen bytes marks nothing, as in the log of a job. An error
// holds no part of the plan.
func MarkTexts(ctx context.Context, display io.Reader, texts [][]byte) ([]byte, error) {
	// The reader of the summary, so that both read a plan in the same way.
	doc, err := openPlan(display)
	if err != nil {
		return nil, err
	}

	err = newTextMarker(texts, ctx.Err).plan(ctx, doc)
	if err != nil {
		return nil, err
	}

	out, err := encodeFields(doc)
	if err != nil {
		return nil, err
	}

	// The marks add bytes. The server cannot show a plan above the limit of its reader.
	if int64(len(out)) > planread.MaxBytes {
		return nil, fmt.Errorf("%w: with its marks it has more than %d bytes",
			plansummary.ErrPlanTooLarge, planread.MaxBytes)
	}

	return out, nil
}

// textMarker sets the marks of values that contain one of its texts.
type textMarker struct {
	texts []string
	// ended returns the error of the context of the call. A search in one large value can
	// take seconds, so mark asks for it too.
	ended func() error
}

func newTextMarker(texts [][]byte, ended func() error) *textMarker {
	var kept []string

	for _, text := range texts {
		if len(text) >= launcher.MinMaskLen {
			kept = append(kept, string(text))
		}
	}

	return &textMarker{texts: kept, ended: ended}
}

// maskAddress returns address with launcher.MaskText in place of each text. Texts that
// overlap get one mask together, so that no part of one stays.
func (m *textMarker) maskAddress(address string) (string, error) {
	// The summary refuses a longer address. The search below is only fast for a short one.
	if len(address) > planread.MaxAddress {
		return "", fmt.Errorf("%w: an address has more than %d bytes",
			plansummary.ErrPlanTooLarge, planread.MaxAddress)
	}

	hidden := m.hiddenBytes(address)

	var out strings.Builder

	for i := range len(address) {
		switch {
		case !hidden[i]:
			out.WriteByte(address[i])
		case i == 0 || !hidden[i-1]:
			out.WriteString(launcher.MaskText)
		default:
		}
	}

	if out.Len() > planread.MaxAddress {
		return "", fmt.Errorf("%w: an address with its masks has more than %d bytes",
			plansummary.ErrPlanTooLarge, planread.MaxAddress)
	}

	return out.String(), nil
}

// hiddenBytes reports for each byte of address whether it is in a text. It searches the
// address without its escapes. The characters that OpenTofu escapes depend on the Unicode
// tables of its build, so an escaped text cannot be made here.
func (m *textMarker) hiddenBytes(address string) []bool {
	hidden := make([]bool, len(address))
	plain, source := unescapeAddress(address)

	for _, text := range m.texts {
		for at := 0; ; at++ {
			next := strings.Index(plain[at:], text)
			if next < 0 {
				break
			}

			at += next
			for i := source[at]; i < source[at+len(text)]; i++ {
				hidden[i] = true
			}
		}
	}

	return hidden
}

// unescapeAddress returns address with no escapes, and for each byte of the result the
// position in address of the character or the escape that it comes from. One more
// position is the end of address.
func unescapeAddress(address string) (string, []int) {
	var (
		plain  []byte
		source []int
	)

	for at := 0; at < len(address); {
		text, size := unescape(address[at:])
		for range len(text) {
			source = append(source, at)
		}

		plain = append(plain, text...)
		at += size
	}

	return string(plain), append(source, len(address))
}

// unescape returns the first character of rest, which is not empty, and the bytes that it
// takes there. A sequence that is no escape of a key stays as it is.
func unescape(rest string) (string, int) {
	if strings.HasPrefix(rest, "$${") || strings.HasPrefix(rest, "%%{") {
		return rest[:1], len("$$")
	}

	if rest[0] != '\\' || len(rest) == 1 {
		return rest[:1], 1
	}

	switch rest[1] {
	case 'n':
		return "\n", len(`\n`)
	case 'r':
		return "\r", len(`\r`)
	case 't':
		return "\t", len(`\t`)
	case '"', '\\':
		return rest[1:2], len(`\\`)
	case 'u':
		return unescapeRune(rest, len(`\u0000`))
	case 'U':
		return unescapeRune(rest, len(`\U00000000`))
	default:
		return rest[:1], 1
	}
}

// unescapeRune returns the character of the numeric escape in the first size bytes of
// rest.
func unescapeRune(rest string, size int) (string, int) {
	if len(rest) < size {
		return rest[:1], 1
	}

	code, err := strconv.ParseUint(rest[len(`\u`):size], 16, 31)
	if err != nil {
		return rest[:1], 1
	}

	return string(rune(code)), size
}

// plan marks each part of doc whose values or addresses a person can see.
func (m *textMarker) plan(ctx context.Context, doc map[string]json.RawMessage) error {
	for _, part := range []string{"resource_changes", "resource_drift"} {
		if err := m.markResources(ctx, doc, part); err != nil {
			return err
		}
	}

	return m.markOutputs(ctx, doc)
}

// markResources marks the list of resource changes in the field part of doc.
func (m *textMarker) markResources(ctx context.Context, doc map[string]json.RawMessage, part string) error {
	if planread.Missing(doc[part]) {
		return nil
	}

	var out bytes.Buffer

	out.WriteByte('[')

	_, err := planread.Each(doc[part], plansummary.MaxSummaryChanges, "the list of changes",
		func(raw json.RawMessage) error {
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("mark the changes of the plan: %w", err)
			}

			marked, err := m.resource(raw)
			if err != nil {
				return err
			}

			separate(&out, len("["))
			out.Write(marked)

			return nil
		})
	if err != nil {
		return fmt.Errorf("mark the changes: %w", err)
	}

	out.WriteByte(']')

	doc[part] = out.Bytes()

	return nil
}

// resource marks one resource change.
func (m *textMarker) resource(raw json.RawMessage) (json.RawMessage, error) {
	fields, err := planread.Fields(raw, "a resource change")
	if err != nil {
		return nil, err
	}

	if fields == nil {
		return nil, fmt.Errorf("%w: a resource change is null", plansummary.ErrPlanFormat)
	}

	// The summary shows these two. The type is a word of the provider, and OpenTofu
	// makes the key of a deposed copy.
	for _, key := range []string{"address", "previous_address"} {
		text, readErr := planread.Text(fields[key], "a name of a resource")
		if readErr != nil {
			return nil, readErr
		}

		if text == "" {
			continue
		}

		if text, err = m.maskAddress(text); err != nil {
			return nil, err
		}

		if fields[key], err = encodeValue(text); err != nil {
			return nil, err
		}
	}

	// The keys of a resource are the names of its attributes.
	if fields["change"], err = m.change(fields["change"], 0); err != nil {
		return nil, err
	}

	return encodeFields(fields)
}

// markOutputs marks the output changes of doc.
func (m *textMarker) markOutputs(ctx context.Context, doc map[string]json.RawMessage) error {
	if planread.Missing(doc["output_changes"]) {
		return nil
	}

	outputs := map[string]json.RawMessage{}

	err := planread.EachField(doc["output_changes"], maxPlanItems, "the output changes",
		func(name string, raw json.RawMessage) error {
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("mark the outputs of the plan: %w", err)
			}

			// An output can be a map, so its first keys can hold a text too.
			marked, err := m.change(raw, 1)
			outputs[name] = marked

			return err
		})
	if err != nil {
		return fmt.Errorf("mark the outputs: %w", err)
	}

	doc["output_changes"], err = encodeFields(outputs)

	return err
}

// change marks the two sides of one change. depth is 0 for a resource.
func (m *textMarker) change(raw json.RawMessage, depth int) (json.RawMessage, error) {
	fields, err := planread.Fields(raw, "a change")
	if err != nil {
		return nil, err
	}

	if fields == nil {
		return nil, fmt.Errorf("%w: a change is null", plansummary.ErrPlanFormat)
	}

	side, err := readChange(nil, fields)
	if err != nil {
		return nil, err
	}

	unknown, err := planread.Value(fields["after_unknown"], "the unknown values of a change")
	if err != nil {
		return nil, err
	}

	for _, s := range []struct {
		key                   string
		value, marks, unknown any
	}{
		{"before_sensitive", side.before, side.beforeMarks, nil},
		{"after_sensitive", side.after, side.afterMarks, unknown},
	} {
		marks, changed := m.mark(depth, s.value, s.marks, s.unknown)
		if err = m.ended(); err != nil {
			return nil, fmt.Errorf("mark a change of the plan: %w", err)
		}

		if !changed {
			continue
		}

		if fields[s.key], err = encodeValue(marks); err != nil {
			return nil, err
		}
	}

	return encodeFields(fields)
}

// mark returns the marks of value with the new ones, and whether one is new. unknown
// flags the parts that the plan leaves open. A key of an open part can hold a text, and
// the summary shows it when the plan has the object around it.
//
// After the end of the context it searches no more. change then drops the result.
func (m *textMarker) mark(depth int, value, marks, unknown any) (any, bool) {
	if isTrue(marks) || m.ended() != nil {
		return marks, false
	}

	switch v := value.(type) {
	case map[string]any:
		return m.object(depth, v, marks, unknown)
	case []any:
		return m.list(depth, v, marks, unknown)
	default:
		if slices.ContainsFunc(copyTexts(v), m.holds) {
			return true, true
		}

		return marks, false
	}
}

// object marks the fields of an object.
func (m *textMarker) object(depth int, value map[string]any, marks, unknown any) (any, bool) {
	open, isMap := unknown.(map[string]any)
	if depth > 0 && (m.keyHolds(value) || isMap && m.keyHolds(open)) {
		return true, true
	}

	markOf, fit := marks.(map[string]any)
	out, changed := maps.Clone(markOf), false

	for key, item := range value {
		mark, isNew := m.mark(depth+1, item, markAt(markOf, key), open[key])
		changed = changed || isNew

		if isNew && fit {
			out[key] = mark
		}
	}

	return m.result(marks, out, changed, fit)
}

// list marks the items of a list.
func (m *textMarker) list(depth int, value []any, marks, unknown any) (any, bool) {
	markOf, fit := marks.([]any)
	fit = fit && len(markOf) == len(value)
	out, changed := slices.Clone(markOf), false

	open, isList := unknown.([]any)
	isList = isList && len(open) == len(value)

	for i, item := range value {
		var before, flag any

		if fit {
			before = markOf[i]
		}

		if isList {
			flag = open[i]
		}

		mark, isNew := m.mark(depth+1, item, before, flag)
		changed = changed || isNew

		if isNew && fit {
			out[i] = mark
		}
	}

	return m.result(marks, out, changed, fit)
}

// result returns out when a mark is new. Marks that do not have the shape of the value
// cannot take a mark of a part, so the whole value gets one.
func (*textMarker) result(marks, out any, changed, fit bool) (any, bool) {
	switch {
	case !changed:
		return marks, false
	case !fit:
		return true, true
	default:
		return out, true
	}
}

// holds reports whether text contains one of the texts.
func (m *textMarker) holds(text string) bool {
	return slices.ContainsFunc(m.texts, func(t string) bool {
		// One search in a large value is short, and a search for each text is not.
		if len(text) > largeValue && m.ended() != nil {
			return false
		}

		return strings.Contains(text, t)
	})
}

func (m *textMarker) keyHolds(value map[string]any) bool {
	for key := range value {
		// A map can hold most of the plan in its keys.
		if m.ended() != nil {
			return false
		}

		if m.holds(key) {
			return true
		}
	}

	return false
}

// encodeFields returns the JSON object with fields. The values are JSON already.
func encodeFields(fields map[string]json.RawMessage) (json.RawMessage, error) {
	var out bytes.Buffer

	out.WriteByte('{')

	for _, key := range slices.Sorted(maps.Keys(fields)) {
		name, err := encodeValue(key)
		if err != nil {
			return nil, err
		}

		separate(&out, len("{"))
		out.Write(name)
		out.WriteByte(':')
		out.Write(fields[key])
	}

	out.WriteByte('}')

	return out.Bytes(), nil
}

// separate writes a comma, but not after the start of a list or an object, which has
// start bytes.
func separate(out *bytes.Buffer, start int) {
	if out.Len() > start {
		out.WriteByte(',')
	}
}

// encodeValue returns value as JSON. Its error holds no part of the value.
func encodeValue(value any) (json.RawMessage, error) {
	out, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("%w: a part of it does not encode", plansummary.ErrPlanFormat)
	}

	return out, nil
}
