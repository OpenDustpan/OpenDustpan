package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// RemovedMarker replaces one contiguous set of overlapping matches.
const RemovedMarker = "[removed: secret-like text]"

const maxFilterBytes = 4 << 20

// SecretFilter holds a snapshot of the connection values. Its zero value
// still applies all patterns. Concurrent calls share no scan state.
type SecretFilter struct{ values []exactValue }

type exactValue struct {
	text   string
	prefix []int
}

// NewSecretFilter copies values of at least eight bytes. Shorter values
// match too much ordinary text.
func NewSecretFilter(values [][]byte) SecretFilter {
	var f SecretFilter
	for _, v := range values {
		if len(v) < 8 || len(v) > maxFilterBytes {
			continue
		}
		x := exactValue{text: string(v), prefix: make([]int, len(v))}
		for i := 1; i < len(v); i++ {
			x.prefix[i] = x.advance(x.prefix[i-1], v[i])
		}
		f.values = append(f.values, x)
	}
	return f
}

// advance follows the longest matching prefix, including after a partial
// match. This keeps overlapping matches linear even for repeated bytes.
func (v exactValue) advance(n int, b byte) int {
	for n > 0 && v.text[n] != b {
		n = v.prefix[n-1]
	}
	if v.text[n] == b {
		n++
	}
	return n
}

// Scan forms separately. A short match must never hide the start of
// another form that extends past its end.
var (
	tokenPrefix = regexp.MustCompile(
		`(?:\bsk-|gh[pousr]_|github_pat_|glpat-|xox[baprs]-|AKIA|ASIA|AIza|sk_live_|rk_live_)[a-zA-Z0-9_+/=-]+`,
	)
	privateBlock = regexp.MustCompile(
		`(?s)-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY-----.*?(?:-----END (?:[A-Z0-9]+ )*PRIVATE KEY-----|\z)`,
	)
	jwtToken           = regexp.MustCompile(`eyJ[\w-]*\.[\w-]+\.[\w-]*`)
	authorizationValue = regexp.MustCompile(`(?i)authorization[ \t]*[:=][ \t]*(?:[\w-]+[ \t]+)?[^\s,;]+`)
	bearerValue        = regexp.MustCompile(`(?i)bearer[ \t]+[^\s,;]+`)
	secretPair         = regexp.MustCompile(
		`(?i)(?:password|secret|token)[ \t]*=[ \t]*(?:"(?:\\.|[^"\\])*(?:"|\z)|'(?:\\.|[^'\\])*(?:'|\z)|[^\s&;,]+)`,
	)
)

// Filter replaces matches in the original text. One pass over the end
// offsets merges overlaps without rescanning the marker or sorting hits.
// For a fixed connection each scan takes linear time in the input length.
func (f SecretFilter) Filter(text string) (string, int) {
	if len(text) > maxFilterBytes {
		return RemovedMarker, 1
	}
	var ends []int
	mark := func(start, end int) {
		if ends == nil {
			ends = make([]int, len(text))
		}
		ends[start] = max(ends[start], end)
	}
	for _, v := range f.values {
		v.scan(text, mark)
	}
	for _, re := range []*regexp.Regexp{tokenPrefix, privateBlock, jwtToken, authorizationValue, bearerValue, secretPair} {
		for pos := 0; pos < len(text); {
			hit := re.FindStringIndex(text[pos:])
			if hit == nil {
				break
			}
			mark(pos+hit[0], pos+hit[1])
			pos += hit[1]
		}
	}
	if ends == nil {
		return text, 0
	}
	return replaceMatches(text, ends)
}

func (v exactValue) scan(text string, mark func(int, int)) {
	n := 0
	for i := range len(text) {
		n = v.advance(n, text[i])
		if n == len(v.text) {
			mark(i+1-n, i+1)
			n = v.prefix[n-1]
		}
	}
}

func replaceMatches(text string, ends []int) (string, int) {
	var out strings.Builder
	count, last := 0, 0
	for start, end := range ends {
		if end == 0 {
			continue
		}
		if start >= last {
			out.WriteString(text[last:start])
			out.WriteString(RemovedMarker)
			count++
		}
		last = max(last, end)
	}
	out.WriteString(text[last:])
	return out.String(), count
}

// FilteredModel implements Model with a fixed filter for both directions.
type FilteredModel struct {
	model  Model
	filter SecretFilter
}

// FilterModel protects readable content in both directions.
// Defense in depth: the record writer and the log layer hold no value
// by rule. This filter stays so that a new caller cannot skip it.
func FilterModel(m Model, f SecretFilter) FilteredModel { return FilteredModel{model: m, filter: f} }

// Info returns the model identity without changing it.
func (m FilteredModel) Info() ModelInfo {
	if m.model == nil {
		var empty ModelInfo
		return empty
	}
	return m.model.Info()
}

// Complete filters the request and response of one model call.
// Defense in depth: validate before dispatch even when the adapter also
// checks the request. A rejected call must never reach the provider.
func (m FilteredModel) Complete(ctx context.Context, req ModelRequest) (ModelResponse, error) {
	if m.model == nil || len(req.Messages) == 0 || req.MaxOutputTokens <= 0 {
		return ModelResponse{}, ErrInvalid
	}
	req.System, _ = m.filter.Filter(req.System)
	req.Messages = slices.Clone(req.Messages)
	for i, msg := range req.Messages {
		clean, err := m.filter.message(msg)
		if err != nil {
			return ModelResponse{}, err
		}
		req.Messages[i] = clean
	}
	if err := ctx.Err(); err != nil {
		return ModelResponse{}, safeModelError(err)
	}
	resp, err := m.model.Complete(ctx, req)
	if err != nil {
		return ModelResponse{}, safeModelError(err)
	}
	resp.Message, err = m.filter.message(resp.Message)
	if err != nil {
		return ModelResponse{}, ErrModelUnavailable
	}
	// The provider sends the model name and the request ID. Both go to the
	// record, so they pass the filter like the message.
	resp.Model, _ = m.filter.Filter(resp.Model)
	resp.RequestID, _ = m.filter.Filter(resp.RequestID)
	return resp, nil
}

// Preserve retry information without exposing wrapped provider text.
func safeModelError(err error) error {
	if limit, ok := errors.AsType[RateLimitError](err); ok {
		return limit
	}
	for _, kind := range []error{context.Canceled, context.DeadlineExceeded, ErrInvalid, ErrModelUnavailable, ErrModelRateLimited, ErrModelAuth, ErrModelRequest, ErrContextTooLong, ErrModelQuota, ErrModelRefused} {
		if errors.Is(err, kind) {
			return kind
		}
	}
	return ErrModelUnavailable
}

func (f SecretFilter) message(msg Message) (Message, error) {
	msg.Parts = slices.Clone(msg.Parts)
	for i := range msg.Parts {
		p := &msg.Parts[i]
		var clean Part
		clean.Kind = p.Kind
		var err error
		switch p.Kind {
		case PartText:
			clean.Text, _ = f.Filter(p.Text)
		case PartToolCall:
			clean.Call = p.Call
			err = f.identifiers(p.Call.ID, string(p.Call.Name))
			if err == nil {
				clean.Call.Arguments, err = f.document(p.Call.Arguments)
			}
		case PartToolResult:
			clean.Result = p.Result
			err = f.identifiers(p.Result.CallID)
			if err == nil {
				clean.Result.Content, err = f.document(p.Result.Content)
			}
		case PartOpaque:
			clean.Opaque = OpaqueData{Format: p.Opaque.Format, Bytes: slices.Clone(p.Opaque.Bytes)}
		default:
			return Message{}, ErrInvalid
		}
		if err != nil {
			return Message{}, err
		}
		msg.Parts[i] = clean
	}
	return msg, nil
}

// identifiers refuses a call ID or a tool name that holds secret-like text.
// An ID links a call to its result, so the filter cannot replace a part of
// it. It fails closed instead.
func (f SecretFilter) identifiers(ids ...string) error {
	for _, id := range ids {
		if _, n := f.Filter(id); n != 0 {
			return ErrInvalid
		}
	}
	return nil
}

// Match complete JSON strings (including keys) and numbers only after
// validation. Keep whitespace, duplicate keys and number precision intact.
var jsonLiteral = regexp.MustCompile(`"(?:[^"\\]|\\.)*"|-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?`)

func (f SecretFilter) document(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) > maxFilterBytes {
		return json.RawMessage(`"` + RemovedMarker + `"`), nil
	}
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return nil, ErrInvalid
	}
	return jsonLiteral.ReplaceAllFunc(raw, func(token []byte) []byte {
		s := string(token)
		if token[0] == '"' {
			if err := json.Unmarshal(token, &s); err != nil {
				return []byte(`"` + RemovedMarker + `"`)
			}
		}
		clean, count := f.Filter(s)
		if count == 0 {
			return token
		}
		if token[0] != '"' {
			clean = RemovedMarker
		}
		encoded, err := json.Marshal(clean)
		if err != nil {
			return []byte(`"` + RemovedMarker + `"`)
		}
		return encoded
	}), nil
}

// CheckNoSecretValue checks the canonical fields of a parsed document.
// Report only a fixed field name. A map key can itself contain a secret.
// Unlike a transcript, the document must also exclude short values.
func CheckNoSecretValue(spec ConnectionSpec, values [][]byte) error {
	if spec.version != 1 {
		return ErrConnectionInvalid
	}
	var fields map[string]any
	dec := json.NewDecoder(bytes.NewReader(spec.Marshal()))
	dec.UseNumber()
	if err := dec.Decode(&fields); err != nil {
		return ErrConnectionInvalid
	}
	for _, field := range slices.Sorted(maps.Keys(fields)) {
		value := fields[field]
		check := fieldCheck{
			values:   values,
			entries:  field == "headers" || field == "query",
			provider: field == "providerFields",
		}
		if check.holdsSecret(value) {
			return fmt.Errorf("%w: %s: store the value as a secret item", ErrPlainSecret, field)
		}
	}
	return nil
}

type fieldCheck struct {
	entries, provider bool
	values            [][]byte
}

func (c fieldCheck) holdsSecret(value any) bool {
	switch x := value.(type) {
	case map[string]any:
		for k, v := range x {
			if c.checkKey(k, v) || c.holdsSecret(v) {
				return true
			}
		}
	case []any:
		return slices.ContainsFunc(x, c.holdsSecret)
	case json.Number:
		return c.matches(x.String())
	case string:
		return c.matches(x)
	default:
		return false
	}
	return false
}

// Only the operator's keys are data. The fixed keys "value" and
// "secret" in an entry are part of the document format.
func (c fieldCheck) checkKey(k string, v any) bool {
	_, entry := v.(map[string]any)
	return (c.provider || entry && c.entries) && c.matches(k)
}

func (c fieldCheck) matches(s string) bool {
	for _, v := range c.values {
		if len(v) > 0 && strings.Contains(s, string(v)) {
			return true
		}
	}
	if c.entries || c.provider {
		var patterns SecretFilter
		_, n := patterns.Filter(s)
		return n != 0
	}
	return false
}
